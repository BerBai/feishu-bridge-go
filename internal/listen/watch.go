package listen

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
)

// stuckRepeatAlertSeconds is the minimum gap between repeat stuck alerts.
const stuckRepeatAlertSeconds = 600.0

type streamWatcher struct {
	cfg     *config.Config
	streams *streamstate.Store
	outbox  *outbox.Store
	inbox   *inbox.Store
	logf    func(format string, args ...any)
	now     func() float64
}

func (r *Runner) streamWatchLoop(ctx context.Context) {
	interval := time.Duration(r.cfg.Stream.WatchIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 15 * time.Second
	}
	w := &streamWatcher{cfg: r.cfg, streams: r.streams, outbox: r.outbox, inbox: r.inbox, logf: r.logf, now: nowFloat}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.tick()
		}
	}
}

func (w *streamWatcher) thresholds() streamstate.Thresholds {
	return streamstate.Thresholds{
		WarnAfter:      time.Duration(w.cfg.Stream.WarnAfterSeconds) * time.Second,
		StuckAfter:     time.Duration(w.cfg.Stream.StuckAfterSeconds) * time.Second,
		HeartbeatStale: time.Duration(w.cfg.Stream.HeartbeatStaleSeconds) * time.Second,
		StuckHeartbeat: time.Duration(w.cfg.Stream.StuckHeartbeatSeconds) * time.Second,
	}
}

func (w *streamWatcher) tick() {
	if w.streams == nil || w.outbox == nil {
		return
	}
	now := w.now()
	for _, st := range w.streams.ListOpen() {
		w.check(st, now)
	}
}

func (w *streamWatcher) check(st *streamstate.Stream, now float64) {
	th := w.thresholds()
	ev := streamstate.Evaluate(st, th, now)

	// The inbox record is the source of truth for completion: once it is
	// done (worker replied, possibly via a normal reply instead of
	// stream-close), the task is finished and stuck judging must stop.
	if st.InboxMessageID != "" && w.inbox != nil {
		if rec, ok := w.inbox.Get(st.InboxMessageID); ok && rec.Status == "done" {
			_ = w.streams.Close(st.ID)
			w.logf("流 %s 对应收件 %s 已收尾，停止卡死判定并关闭流", st.ID, st.InboxMessageID)
			return
		}
	}

	// Recovery: progress arrived after a warn/stuck period. Render the
	// recovery state and notify once, then resume normal watching.
	if st.RecoveredAt > 0 && st.RecoveredAt > st.RecoveryNotifiedAt && (st.StuckLevel >= 1 || st.StuckSince > 0) {
		// Stale-recovery guard: a RecoveredAt recorded before this stuck
		// episode (or with progress already old again) is not a fresh
		// recovery. Consume it silently and fall through to normal
		// evaluation instead of flapping warn -> recovered -> warn.
		fresh := ev.ProgressAge <= th.WarnAfter && (st.StuckSince == 0 || st.RecoveredAt >= st.StuckSince)
		if !fresh {
			_ = w.streams.MarkRecoveryNotified(st.ID)
			w.logf("流 %s 丢弃过期恢复记录（recovered_at 早于本轮卡死起点或进展已再次过期）", st.ID)
		} else {
			card, fallback := RenderStreamCard(st, streamstate.Eval{ProgressAge: ev.ProgressAge, HeartbeatAge: ev.HeartbeatAge}, now, st.RecoveredGapSeconds)
			w.enqueueRender(st, card, fallback)
			w.sendAlert(fmt.Sprintf("✅ 任务已恢复：%s 中断约 %d 分钟后收到新进展（第 %d 轮）。", streamLabel(st), gapMinutes(st.RecoveredGapSeconds), maxInt(st.Round, 1)))
			_ = w.streams.MarkRecoveryNotified(st.ID)
			_ = w.streams.SetWatchState(st.ID, 0, false)
			w.logf("流 %s 已恢复（中断约 %d 分钟）", st.ID, gapMinutes(st.RecoveredGapSeconds))
			return
		}
	}

	changed := ev.Level != st.StuckLevel || ev.Slow != st.Slow
	if changed {
		card, fallback := RenderStreamCard(st, ev, now, 0)
		w.enqueueRender(st, card, fallback)
		_ = w.streams.SetWatchState(st.ID, ev.Level, ev.Slow)
		switch ev.Level {
		case 1:
			w.logf("流 %s 进入预警（%d 分钟无进展）", st.ID, int(ev.ProgressAge.Minutes()))
		case 2:
			w.logf("流 %s 判定卡死（%d 分钟无进展）", st.ID, int(ev.ProgressAge.Minutes()))
			w.alertStuck(st, ev)
			_ = w.streams.MarkStuckAlerted(st.ID)
		}
		return
	}

	// Repeat stuck alert at most every 10 minutes, unless the owner already
	// pressed retry/abandon for this stuck episode.
	if ev.Level == 2 && now-st.LastStuckAlertAt >= stuckRepeatAlertSeconds && !actionRequested(st) {
		w.alertStuck(st, ev)
		_ = w.streams.MarkStuckAlerted(st.ID)
	}
}

func actionRequested(st *streamstate.Stream) bool {
	return st.RetryRequestedAt >= st.StuckSince && st.RetryRequestedAt > 0 ||
		st.AbandonRequestedAt >= st.StuckSince && st.AbandonRequestedAt > 0
}

func (w *streamWatcher) enqueueRender(st *streamstate.Stream, card map[string]any, fallback string) {
	raw, err := json.Marshal(card)
	if err != nil {
		w.logf("流 %s 卡片渲染失败: %v", st.ID, err)
		return
	}
	seq, err := w.streams.NextSeq(st.ID)
	if err != nil {
		w.logf("流 %s seq 失败: %v", st.ID, err)
		return
	}
	if _, _, err := w.outbox.Enqueue(&outbox.Record{
		ChatID: st.ChatID, InboxMessageID: st.InboxMessageID, Kind: "stream_update",
		PayloadType: "card", Card: raw, Text: fallback,
		StreamID: st.ID, StreamMessageID: st.CurrentMessageID, StreamSeq: seq,
	}); err != nil {
		w.logf("流 %s 卡片更新入队失败: %v", st.ID, err)
	}
}

func (w *streamWatcher) alertChatID() string {
	if w.cfg.Stream.StuckAlertChat != "" {
		return w.cfg.Stream.StuckAlertChat
	}
	if w.inbox != nil && len(w.cfg.Bridge.AllowOpenIDs) > 0 {
		if chatID, ok := w.inbox.LatestP2PChatForOpenID(w.cfg.Bridge.AllowOpenIDs[0]); ok {
			return chatID
		}
	}
	return ""
}

func (w *streamWatcher) sendAlert(text string) {
	chatID := w.alertChatID()
	if chatID == "" {
		w.logf("卡死告警无目标私聊（stuck_alert_chat 未配置且收件箱无 owner 私聊记录），仅卡片变态: %s", text)
		return
	}
	if _, _, err := w.outbox.Enqueue(&outbox.Record{ChatID: chatID, Kind: "progress", PayloadType: "text", Text: text}); err != nil {
		w.logf("卡死告警入队失败: %v", err)
	}
}

func (w *streamWatcher) alertStuck(st *streamstate.Stream, ev streamstate.Eval) {
	w.sendAlert(fmt.Sprintf("🛑 任务已判定卡死：%s 第 %d 轮 · 已 %d 分钟无进展、心跳已停止。任务未自动关闭，流式卡上有「重试/放弃」按钮，也可直接回复我处理。stream_id=%s", streamLabel(st), maxInt(st.Round, 1), int(ev.ProgressAge.Minutes()), st.ID))
}

func streamLabel(st *streamstate.Stream) string {
	if strings.TrimSpace(st.Title) != "" {
		return st.Title
	}
	return "处理中"
}

func gapMinutes(seconds float64) int {
	m := int(seconds / 60)
	if m < 1 {
		m = 1
	}
	return m
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func phaseLabel(phase string) string {
	switch phase {
	case "thinking":
		return "思考中"
	case "tool":
		return "调用工具"
	case "waiting_subagent":
		return "等待子代理"
	case "waiting_user":
		return "等待确认"
	case "browser":
		return "浏览器操作中"
	case "":
		return "处理中"
	default:
		return phase
	}
}

func formatElapsed(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	total := int(seconds)
	h, m, s := total/3600, (total%3600)/60, total%60
	if h > 0 {
		return fmt.Sprintf("%dh%dm", h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// RenderStreamCard builds the streaming card for the given watch verdict.
// recoveredGapSeconds > 0 renders the recovery note instead of a state note.
func RenderStreamCard(st *streamstate.Stream, ev streamstate.Eval, now, recoveredGapSeconds float64) (map[string]any, string) {
	title := streamLabel(st)
	template := "blue"
	switch ev.Level {
	case 1:
		title = "⚠️ 可能卡住"
		template = "orange"
	case 2:
		title = "🛑 已判定卡死"
		template = "red"
	}
	status := fmt.Sprintf("第 %d 轮 · %s · 已用时 %s", maxInt(st.Round, 1), phaseLabel(st.Phase), formatElapsed(now-st.CreatedAt))
	var body strings.Builder
	body.WriteString(status)
	text := strings.TrimSpace(st.ProgressText)
	if text == "" {
		text = strings.TrimSpace(st.Detail)
	}
	if text != "" {
		body.WriteString("\n\n")
		body.WriteString(text)
	}
	progressMinutes := int(ev.ProgressAge.Minutes())
	switch {
	case recoveredGapSeconds > 0:
		body.WriteString(fmt.Sprintf("\n\n已恢复（中断约 %d 分钟）。", gapMinutes(recoveredGapSeconds)))
	case ev.Level == 2:
		body.WriteString(fmt.Sprintf("\n\n已 %d 分钟无进展、心跳已停止。任务未自动关闭，等你决定：重试 / 放弃 / 我接管。", progressMinutes))
	case ev.Level == 1:
		body.WriteString(fmt.Sprintf("\n\n已 %d 分钟无新进展（上轮：第 %d 轮 · %s）。心跳已停止，继续观察中。", progressMinutes, maxInt(st.Round, 1), phaseLabel(st.Phase)))
	case ev.Slow:
		reason := "心跳正常"
		if ev.Quiet {
			reason = "已声明等待"
		}
		body.WriteString(fmt.Sprintf("\n\n仍在运行 · 上轮已 %d 分钟（%s）。", progressMinutes, reason))
	}
	opts := feishu.CardOptions{Title: title, Template: template, Markdown: body.String()}
	if ev.Level == 2 && recoveredGapSeconds <= 0 {
		opts.Buttons = []feishu.Button{
			{Label: "重试", Value: "stream_retry:" + st.ID, Type: "primary"},
			{Label: "放弃", Value: "stream_abandon:" + st.ID, Type: "danger"},
		}
	}
	card, err := feishu.BuildCard(opts)
	if err != nil {
		card, _ = feishu.BuildCard(feishu.CardOptions{Title: title, Template: template, Markdown: status})
	}
	fallback, _ := feishu.CardToText(card)
	if strings.TrimSpace(fallback) == "" {
		fallback = status
	}
	return card, fallback
}

// classifyStreamAction parses stuck-card button values.
func classifyStreamAction(value string) (action, streamID string, ok bool) {
	for _, prefix := range []struct{ p, a string }{{"stream_retry:", "retry"}, {"stream_abandon:", "abandon"}} {
		if strings.HasPrefix(value, prefix.p) {
			id := strings.TrimSpace(strings.TrimPrefix(value, prefix.p))
			if id != "" {
				return prefix.a, id, true
			}
			return "", "", false
		}
	}
	return "", "", false
}
