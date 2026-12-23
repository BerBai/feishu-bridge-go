package outbox

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/jsonl"
)

const ClaimStaleAfter = 600.0

type Record struct {
	QueueID        string  `json:"queue_id"`
	ChatID         string  `json:"chat_id"`
	InboxMessageID string  `json:"inbox_message_id"`
	Kind           string  `json:"kind"`
	Text           string  `json:"text"`
	Status         string  `json:"status"`
	Attempts       int     `json:"attempts"`
	NextRetryAt    float64 `json:"next_retry_at"`
	CreatedAt      float64 `json:"created_at"`
	LastError      string  `json:"last_error"`
	SentMessageID  string  `json:"sent_message_id"`
	ClaimedBy      string  `json:"claimed_by"`
	ClaimedAt      float64 `json:"claimed_at"`

	PayloadType     string          `json:"payload_type,omitempty"`
	Card            json.RawMessage `json:"card,omitempty"`
	Post            json.RawMessage `json:"post,omitempty"`
	ImagePath       string          `json:"image_path,omitempty"`
	ReplyTo         string          `json:"reply_to,omitempty"`
	StreamID        string          `json:"stream_id,omitempty"`
	StreamMessageID string          `json:"stream_message_id,omitempty"`
	StreamSeq       int             `json:"stream_seq,omitempty"`
	StreamTitle     string          `json:"stream_title,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

var knownFields = map[string]bool{
	"queue_id": true, "chat_id": true, "inbox_message_id": true, "kind": true,
	"text": true, "status": true, "attempts": true, "next_retry_at": true,
	"created_at": true, "last_error": true, "sent_message_id": true,
	"claimed_by": true, "claimed_at": true, "payload_type": true, "card": true, "post": true,
	"image_path": true, "reply_to": true, "stream_id": true,
	"stream_message_id": true, "stream_seq": true, "stream_title": true,
}

func (r *Record) UnmarshalJSON(data []byte) error {
	type alias Record
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = Record(a)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.Extra = map[string]json.RawMessage{}
	for k, v := range raw {
		if !knownFields[k] {
			r.Extra[k] = v
		}
	}
	return nil
}

func (r Record) MarshalJSON() ([]byte, error) {
	type alias Record
	b, err := json.Marshal(alias(r))
	if err != nil {
		return nil, err
	}
	if len(r.Extra) == 0 {
		return b, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range r.Extra {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

type Store struct {
	Path  string
	store *jsonl.Store
}

func New(path string) *Store { return &Store{Path: path, store: jsonl.New(path)} }

func nowFloat() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func newQueueID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("q_%d", time.Now().UnixNano())
	}
	return "q_" + hex.EncodeToString(b[:])
}

func parseLine(line string) (*Record, bool) {
	var r Record
	if !jsonl.DecodeLine(line, &r) {
		return nil, false
	}
	return &r, true
}

func patchLine(line string, updates map[string]any) (string, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return line, false
	}
	for k, v := range updates {
		b, err := json.Marshal(v)
		if err != nil {
			return line, false
		}
		raw[k] = b
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(raw); err != nil {
		return line, false
	}
	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), true
}

func (s *Store) Enqueue(rec *Record) (string, bool, error) {
	if rec == nil {
		return "", false, fmt.Errorf("outbox record is nil")
	}
	if rec.Kind == "" {
		rec.Kind = "progress"
	}
	switch rec.Kind {
	case "reply", "progress", "stream_open", "stream_update", "stream_close":
	default:
		return "", false, fmt.Errorf("kind 只能是 reply/progress/stream_open/stream_update/stream_close，收到 %q", rec.Kind)
	}
	if rec.PayloadType == "" {
		rec.PayloadType = "text"
	}
	switch rec.PayloadType {
	case "text", "card", "image", "post":
	default:
		return "", false, fmt.Errorf("payload_type 只能是 text/card/image/post")
	}
	if rec.CreatedAt == 0 {
		rec.CreatedAt = nowFloat()
	}
	rec.Status = "queued"
	rec.Attempts = 0
	rec.NextRetryAt = 0
	rec.LastError = ""
	rec.SentMessageID = ""
	rec.ClaimedBy = ""
	rec.ClaimedAt = 0

	queueID := ""
	isNew := false
	_, err := s.store.Rewrite(func(lines []string) ([]string, bool, error) {
		for _, line := range lines {
			old, ok := parseLine(line)
			if !ok {
				continue
			}
			if old.Status != "queued" && old.Status != "sending" && old.Status != "sent" {
				continue
			}
			if (rec.Kind == "reply" || rec.Kind == "stream_open") && rec.InboxMessageID != "" &&
				old.Kind == rec.Kind && old.InboxMessageID == rec.InboxMessageID {
				queueID = old.QueueID
				return lines, false, nil
			}
			if (rec.Kind == "stream_update" || rec.Kind == "stream_close") && rec.StreamID != "" &&
				old.Kind == rec.Kind && old.StreamID == rec.StreamID && old.StreamSeq == rec.StreamSeq {
				queueID = old.QueueID
				return lines, false, nil
			}
		}
		existing := map[string]bool{}
		for _, line := range lines {
			if old, ok := parseLine(line); ok {
				existing[old.QueueID] = true
			}
		}
		for {
			rec.QueueID = newQueueID()
			if !existing[rec.QueueID] {
				break
			}
		}
		queueID = rec.QueueID
		b, err := jsonl.Marshal(rec)
		if err != nil {
			return lines, false, err
		}
		isNew = true
		return append(lines, string(b)), true, nil
	})
	return queueID, isNew, err
}

func (s *Store) Get(queueID string) (*Record, bool) {
	lines, err := s.store.ReadLines()
	if err != nil {
		return nil, false
	}
	for _, line := range lines {
		if r, ok := parseLine(line); ok && r.QueueID == queueID {
			return r, true
		}
	}
	return nil, false
}

func (s *Store) List() ([]*Record, error) {
	lines, err := s.store.ReadLines()
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, line := range lines {
		if r, ok := parseLine(line); ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) GetByInbox(inboxMessageID, kind string) (*Record, bool) {
	lines, err := s.store.ReadLines()
	if err != nil {
		return nil, false
	}
	var found *Record
	for _, line := range lines {
		if r, ok := parseLine(line); ok && r.InboxMessageID == inboxMessageID && r.Kind == kind {
			found = r
		}
	}
	return found, found != nil
}

func (s *Store) ClaimDue(owner string, limit int) ([]*Record, error) {
	if limit <= 0 {
		limit = 50
	}
	now := nowFloat()
	var claimed []*Record
	_, err := s.store.Rewrite(func(lines []string) ([]string, bool, error) {
		type item struct {
			idx int
			rec *Record
		}
		var valid []item
		for i, line := range lines {
			if r, ok := parseLine(line); ok {
				valid = append(valid, item{i, r})
			}
		}
		sort.SliceStable(valid, func(i, j int) bool { return valid[i].rec.CreatedAt < valid[j].rec.CreatedAt })
		out := append([]string(nil), lines...)
		changed := false
		for _, it := range valid {
			if len(claimed) >= limit {
				break
			}
			r := it.rec
			// 单实例锁保证同一时刻只有一个 listen：别人名下的 sending 必是已死进程的残留，立即回收；
			// 自己名下的 sending 只在超过 ClaimStaleAfter 后回收（防本进程内卡死）。
			claimable := (r.Status == "queued" && r.NextRetryAt <= now) ||
				(r.Status == "sending" && (r.ClaimedBy != owner || now-r.ClaimedAt > ClaimStaleAfter))
			if !claimable {
				continue
			}
			r.Status = "sending"
			r.ClaimedBy = owner
			r.ClaimedAt = now
			patched, ok := patchLine(lines[it.idx], map[string]any{"status": r.Status, "claimed_by": r.ClaimedBy, "claimed_at": r.ClaimedAt})
			if !ok {
				return lines, false, fmt.Errorf("patch outbox line failed")
			}
			out[it.idx] = patched
			cp := *r
			claimed = append(claimed, &cp)
			changed = true
		}
		return out, changed, nil
	})
	return claimed, err
}

func (s *Store) rewriteRecord(queueID, owner string, mutate func(*Record) bool) (bool, error) {
	changed := false
	_, err := s.store.Rewrite(func(lines []string) ([]string, bool, error) {
		out := make([]string, 0, len(lines))
		changedAny := false
		for _, line := range lines {
			r, ok := parseLine(line)
			if !ok || r.QueueID != queueID || r.Status != "sending" || r.ClaimedBy != owner {
				out = append(out, line)
				continue
			}
			if mutate(r) {
				patched, ok := patchLine(line, map[string]any{
					"status": r.Status, "attempts": r.Attempts, "next_retry_at": r.NextRetryAt,
					"last_error": r.LastError, "sent_message_id": r.SentMessageID,
					"claimed_by": r.ClaimedBy, "claimed_at": r.ClaimedAt,
				})
				if !ok {
					return lines, false, fmt.Errorf("patch outbox line failed")
				}
				out = append(out, patched)
				changedAny = true
				changed = true
			} else {
				out = append(out, line)
			}
		}
		return out, changedAny, nil
	})
	return changed, err
}

func (s *Store) MarkSent(queueID, sentMessageID, owner string) (bool, error) {
	return s.rewriteRecord(queueID, owner, func(r *Record) bool {
		r.Status = "sent"
		r.SentMessageID = sentMessageID
		r.LastError = ""
		r.ClaimedBy = ""
		r.ClaimedAt = 0
		return true
	})
}

func RetryDelay(attempts int) float64 {
	if attempts < 1 {
		attempts = 1
	}
	d := 60.0
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= 1800 {
			return 1800
		}
	}
	return d
}

func (s *Store) MarkRetry(queueID, errText, owner string) (bool, error) {
	return s.MarkRetryWithDelay(queueID, errText, owner, 0)
}

func (s *Store) MarkRetryWithDelay(queueID, errText, owner string, delaySeconds float64) (bool, error) {
	return s.rewriteRecord(queueID, owner, func(r *Record) bool {
		r.Attempts++
		delay := delaySeconds
		if delay <= 0 {
			delay = RetryDelay(r.Attempts)
		}
		r.NextRetryAt = nowFloat() + delay
		if runes := []rune(errText); len(runes) > 500 {
			errText = string(runes[:500])
		}
		r.LastError = strings.TrimSpace(errText)
		r.Status = "queued"
		r.ClaimedBy = ""
		r.ClaimedAt = 0
		return true
	})
}
