package listen

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
)

type rateLimiter struct {
	mu   sync.Mutex
	next map[string]time.Time
}

func newRateLimiter() *rateLimiter { return &rateLimiter{next: map[string]time.Time{}} }

func (r *rateLimiter) Wait(ctx context.Context, chatID string) error {
	r.mu.Lock()
	now := time.Now()
	at := r.next[chatID]
	if at.Before(now) {
		at = now
	}
	r.next[chatID] = at.Add(200 * time.Millisecond) // 5 QPS per chat
	r.mu.Unlock()
	delay := time.Until(at)
	if delay <= 0 {
		return nil
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type Sender struct {
	cfg     *config.Config
	client  *feishu.Client
	inbox   *inbox.Store
	outbox  *outbox.Store
	streams *streamstate.Store
	limiter *rateLimiter
	Logf    func(format string, args ...any)
}

func NewSender(cfg *config.Config, client *feishu.Client, inboxStore *inbox.Store, outboxStore *outbox.Store, streams *streamstate.Store) *Sender {
	return &Sender{cfg: cfg, client: client, inbox: inboxStore, outbox: outboxStore, streams: streams, limiter: newRateLimiter(), Logf: func(string, ...any) {}}
}

func (s *Sender) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Sender) Loop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if _, _, err := s.Pass(ctx); err != nil && ctx.Err() == nil {
			s.logf("发送循环异常，已跳过本轮: %s", feishu.Sanitize(err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Sender) Pass(ctx context.Context) (int, int, error) {
	owner := fmt.Sprintf("sender-%d", os.Getpid())
	sentOK, sentFail := 0, 0
	for {
		entries, err := s.outbox.ClaimDue(owner, 50)
		if err != nil {
			return sentOK, sentFail, err
		}
		if len(entries) == 0 {
			return sentOK, sentFail, nil
		}
		for _, entry := range entries {
			mid, err := s.sendOne(ctx, entry)
			if err != nil {
				delay := feishu.RetryAfter(err).Seconds()
				if feishu.ErrorCode(err) == 99991403 {
					delay = 3600
					s.logf("outbox %s 飞书月配额可能耗尽，暂停重试 1 小时: %s", entry.QueueID, feishu.Sanitize(err.Error()))
				}
				_, _ = s.outbox.MarkRetryWithDelay(entry.QueueID, err.Error(), owner, delay)
				sentFail++
				s.logf("outbox 发送失败 %s（%d+1 次），已推迟重试: %s", entry.QueueID, entry.Attempts, feishu.Sanitize(err.Error()))
				continue
			}
			ok, err := s.outbox.MarkSent(entry.QueueID, mid, owner)
			if err != nil {
				return sentOK, sentFail, err
			}
			if ok {
				sentOK++
				s.logf("outbox 已发送 %s → 飞书 message_id=%s", entry.QueueID, mid)
				// 发送确认后收尾收件箱（标 done + 移除 Get）：异步/回收路径同样生效，
				// 否则 listen 重启回收的条目会让 inbox 永久停在 new。
				if entry.Kind == "reply" || entry.Kind == "stream_close" {
					CloseInboxDone(ctx, s.client, s.inbox, entry.InboxMessageID, mid, entry.Text)
					// A finished reply also ends stuck judging for any stream
					// bound to the same inbox record (stream_close already
					// closed its own stream; this covers plain replies).
					if s.streams != nil {
						if n := s.streams.CloseByInbox(entry.InboxMessageID); n > 0 {
							s.logf("收件 %s 已回复，关闭 %d 条关联流的卡死判定", entry.InboxMessageID, n)
						}
					}
				}
			} else {
				sentFail++
				s.logf("outbox %s 已发出（飞书 message_id=%s）但认领已失效，回填失败，请人工核查是否重复发送", entry.QueueID, mid)
			}
		}
	}
}

func isFeishuMessageID(id string) bool {
	return strings.HasPrefix(id, "om_")
}

func (s *Sender) replyTarget(entry *outbox.Record) string {
	target := entry.ReplyTo
	if target == "" && (entry.Kind == "reply" || entry.Kind == "stream_open") {
		target = entry.InboxMessageID
	}
	if isFeishuMessageID(target) {
		return target
	}
	// Synthetic inbox ids (card:<hash> for button clicks, reaction:... for
	// emoji commands) are not real Feishu messages; quoting them fails with
	// 99992354 and only downgrades after a wasted API call. Quote the real
	// message behind the synthetic record instead: the clicked card for
	// card_action, the reacted-to message for reactions.
	if s.inbox != nil && entry.InboxMessageID != "" {
		if rec, ok := s.inbox.Get(entry.InboxMessageID); ok && rec != nil {
			if rec.CardAction != nil && isFeishuMessageID(rec.CardAction.OpenMessageID) {
				return rec.CardAction.OpenMessageID
			}
			if rec.Reaction != nil && isFeishuMessageID(rec.Reaction.TargetMessageID) {
				return rec.Reaction.TargetMessageID
			}
		}
	}
	return ""
}

func (s *Sender) sendOne(ctx context.Context, entry *outbox.Record) (string, error) {
	if err := s.limiter.Wait(ctx, entry.ChatID); err != nil {
		return "", err
	}
	switch entry.Kind {
	case "stream_update":
		return s.streamUpdate(ctx, entry, false)
	case "stream_close":
		return s.streamUpdate(ctx, entry, true)
	}
	switch entry.PayloadType {
	case "card":
		card, err := decodeCard(entry.Card)
		if err != nil {
			return "", err
		}
		var mid string
		if target := s.replyTarget(entry); target != "" {
			mid, err = s.client.ReplyCard(ctx, target, card)
			if err != nil {
				s.logf("outbox 引用回复卡片失败 %s，降级普通发送: %s", entry.QueueID, feishu.Sanitize(err.Error()))
				mid, err = s.client.SendCard(ctx, entry.ChatID, card)
			}
		} else {
			mid, err = s.client.SendCard(ctx, entry.ChatID, card)
		}
		if err != nil {
			return "", err
		}
		if entry.Kind == "stream_open" && s.streams != nil {
			if _, err := s.streams.Create(entry.ChatID, entry.InboxMessageID, mid, entry.StreamTitle, entry.Card, hashCard(entry.Card)); err != nil {
				s.logf("stream state 写入失败 %s: %s", mid, err)
			}
		}
		return mid, nil
	case "post":
		post, err := decodeCard(entry.Post)
		if err != nil {
			return "", err
		}
		if target := s.replyTarget(entry); target != "" {
			mid, err := s.client.ReplyPost(ctx, target, post)
			if err == nil {
				return mid, nil
			}
			s.logf("outbox 引用回复 post 失败 %s，降级普通发送: %s", entry.QueueID, feishu.Sanitize(err.Error()))
		}
		return s.client.SendPost(ctx, entry.ChatID, post)
	case "image":
		if target := s.replyTarget(entry); target != "" {
			mid, err := s.client.ReplyImage(ctx, target, entry.ImagePath)
			if err == nil {
				return mid, nil
			}
			s.logf("outbox 引用回复图片失败 %s，降级普通发送: %s", entry.QueueID, feishu.Sanitize(err.Error()))
		}
		return s.client.SendImage(ctx, entry.ChatID, entry.ImagePath)
	default:
		if target := s.replyTarget(entry); target != "" {
			mid, err := s.client.ReplyText(ctx, target, entry.Text)
			if err == nil {
				return mid, nil
			}
			s.logf("outbox 引用回复失败 %s，降级普通发送: %s", entry.QueueID, feishu.Sanitize(err.Error()))
		}
		return s.client.SendText(ctx, entry.ChatID, entry.Text)
	}
}

func decodeCard(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("card payload 为空")
	}
	var card map[string]any
	if err := json.Unmarshal(raw, &card); err != nil {
		return nil, fmt.Errorf("card payload 解析失败: %w", err)
	}
	return card, nil
}

func hashCard(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func adaptiveInterval(cfg *config.Config, updates int) time.Duration {
	base := time.Duration(cfg.Stream.MinIntervalMS) * time.Millisecond
	if updates >= 100 && base < 5*time.Second {
		return 5 * time.Second
	}
	if updates >= 30 && base < 3*time.Second {
		return 3 * time.Second
	}
	return base
}

func appendContinuation(card map[string]any) map[string]any {
	body, _ := card["body"].(map[string]any)
	if body == nil {
		return card
	}
	elements, _ := body["elements"].([]any)
	elements = append(elements, map[string]any{"tag": "markdown", "content": "（续下条）"})
	body["elements"] = elements
	card["body"] = body
	return card
}

func (s *Sender) streamUpdate(ctx context.Context, entry *outbox.Record, closeStream bool) (string, error) {
	if s.streams == nil {
		return "", fmt.Errorf("stream state 未初始化")
	}
	st, ok := s.streams.Get(entry.StreamID)
	if !ok {
		return "", fmt.Errorf("stream not found: %s", entry.StreamID)
	}
	if st.Closed {
		return st.CurrentMessageID, nil
	}
	card, err := decodeCard(entry.Card)
	if err != nil {
		return "", err
	}
	hash := hashCard(entry.Card)
	if hash == st.LastContentHash && !closeStream {
		return st.CurrentMessageID, nil
	}
	interval := adaptiveInterval(s.cfg, st.Updates)
	if st.LastUpdateAt > 0 {
		wait := time.Until(time.Unix(0, int64(st.LastUpdateAt*1e9)).Add(interval))
		if wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return "", ctx.Err()
			case <-t.C:
			}
		}
	}
	continuation := st.Updates >= s.cfg.Stream.MaxUpdates
	var mid string
	if continuation {
		// Best-effort marker on the old card, then continue on a fresh card.
		oldCard := cloneCard(card)
		if len(st.LastCard) > 0 {
			if decoded, err := decodeCard(st.LastCard); err == nil {
				oldCard = decoded
			}
		}
		_, _ = s.client.EditCard(ctx, st.CurrentMessageID, appendContinuation(oldCard))
		mid, err = s.client.SendCard(ctx, entry.ChatID, card)
		if err != nil {
			return "", err
		}
	} else {
		mid, err = s.client.EditCard(ctx, st.CurrentMessageID, card)
		if err != nil {
			switch feishu.ErrorCode(err) {
			case 230031, 230011, 230110:
				mid, err = s.client.SendCard(ctx, entry.ChatID, card)
				if err != nil {
					return "", err
				}
				continuation = true
			default:
				return "", err
			}
		} else {
			mid = st.CurrentMessageID
		}
	}
	if err := s.streams.MarkUpdated(entry.StreamID, mid, hash, continuation, entry.Card); err != nil {
		return "", err
	}
	if closeStream {
		if err := s.streams.Close(entry.StreamID); err != nil {
			return "", err
		}
	}
	return mid, nil
}

func cloneCard(card map[string]any) map[string]any {
	b, _ := json.Marshal(card)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func CloseInboxDone(ctx context.Context, client *feishu.Client, inboxStore *inbox.Store, inboxMessageID, sentMID, summary string) {
	if inboxMessageID == "" {
		return
	}
	if rec, ok := inboxStore.Get(inboxMessageID); ok && rec.ReactionID != "" {
		_ = client.RemoveReaction(ctx, inboxMessageID, rec.ReactionID)
	}
	summary = strings.ReplaceAll(summary, "\n", " ")
	if len([]rune(summary)) > 40 {
		summary = string([]rune(summary)[:40])
	}
	_, _ = inboxStore.MarkDone(inboxMessageID, fmt.Sprintf("已发送 %s：%s", sentMID, summary))
}
