package inbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/dedup"
	"github.com/BerBai/feishu-bridge-go/internal/jsonl"
)

type Mention struct {
	Key    string `json:"key,omitempty"`
	OpenID string `json:"open_id,omitempty"`
	Name   string `json:"name,omitempty"`
}

type Attachment struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Path string `json:"path"`
}

type Features struct {
	MentionsSelf      bool     `json:"mentions_self"`
	MentionsOthers    []string `json:"mentions_others,omitempty"`
	MentionOtherNames []string `json:"mention_other_names,omitempty"`
	NameCalled        bool     `json:"name_called"`
	Collective        bool     `json:"collective"`
	ReplyToSelf       bool     `json:"reply_to_self"`
	ParentUnresolved  bool     `json:"parent_unresolved,omitempty"`
	DesignatedAuto    bool     `json:"designated_auto"`
	AutoGet           bool     `json:"auto_get"`
	DesignatedReason  string   `json:"designated_reason,omitempty"`
	BotStreak         int      `json:"bot_streak,omitempty"`
	// BotParticipants is the number of distinct bot senders since the
	// owner's last attention (message or reaction) in this chat.
	BotParticipants int `json:"bot_participants,omitempty"`
	// CircuitBreaker is the owned-task hard floor: bot messages since the
	// owner's last attention reached the cap (20, see policy).
	CircuitBreaker bool `json:"circuit_breaker,omitempty"`
	// CircuitLoop is the unowned-discussion floor ("套圈"): bot messages
	// since the owner's last attention exceed the distinct participating
	// bots, i.e. bots are already talking to each other in a circle.
	CircuitLoop bool `json:"circuit_loop,omitempty"`
	// OwnerAttention is true when the owner spoke or reacted in this chat
	// within the attention window (10 minutes, see policy).
	OwnerAttention bool `json:"owner_attention,omitempty"`
}

type CardAction struct {
	ActionValue    map[string]any `json:"action_value,omitempty"`
	ActionName     string         `json:"action_name,omitempty"`
	ActionTag      string         `json:"action_tag,omitempty"`
	OperatorOpenID string         `json:"operator_open_id,omitempty"`
	OpenMessageID  string         `json:"open_message_id,omitempty"`
	Token          string         `json:"token,omitempty"`
	// StreamAction is set for stuck-card buttons: retry|abandon.
	StreamAction  string `json:"stream_action,omitempty"`
	StreamID      string `json:"stream_id,omitempty"`
	StreamInboxID string `json:"stream_inbox_id,omitempty"`
	StreamChatID  string `json:"stream_chat_id,omitempty"`
}

type Reaction struct {
	EmojiType       string `json:"emoji_type,omitempty"`
	OperatorOpenID  string `json:"operator_open_id,omitempty"`
	TargetMessageID string `json:"target_message_id,omitempty"`
	Action          string `json:"action,omitempty"`
	Command         string `json:"command,omitempty"`
}

type Record struct {
	MessageID   string       `json:"message_id"`
	ChatID      string       `json:"chat_id"`
	ChatType    string       `json:"chat_type"`
	OpenID      string       `json:"open_id"`
	MsgType     string       `json:"msg_type"`
	Text        string       `json:"text"`
	ImageKey    string       `json:"image_key"`
	FileKey     string       `json:"file_key"`
	FileName    string       `json:"file_name"`
	Attachments []Attachment `json:"attachments"`
	ReceivedAt  float64      `json:"received_at"`
	Status      string       `json:"status"`
	Reply       string       `json:"reply"`
	ReactionID  string       `json:"reaction_id,omitempty"`
	ParentID    string       `json:"parent_id,omitempty"`
	RawContent  string       `json:"raw_content,omitempty"`
	Mentions    []Mention    `json:"mentions,omitempty"`
	Source      string       `json:"source,omitempty"`
	PeerName    string       `json:"peer_name,omitempty"`
	SenderType  string       `json:"sender_type,omitempty"`
	// SenderAppID is the sending bot's app_id (cli_...) when known from
	// the history/get-message API. Realtime events only carry an open_id
	// whose perspective may not match peer_rules (mention perspective),
	// so app_id is the stable cross-check for peer identity.
	SenderAppID string `json:"sender_app_id,omitempty"`
	// CreateTime is the Feishu-side message creation time (ms epoch
	// string) when the history API provides it; realtime events omit it.
	CreateTime string   `json:"create_time,omitempty"`
	ImageKeys  []string `json:"image_keys,omitempty"`

	Kind          string      `json:"kind,omitempty"`
	Features      *Features   `json:"features,omitempty"`
	CardAction    *CardAction `json:"card_action,omitempty"`
	Reaction      *Reaction   `json:"reaction,omitempty"`
	BatchID       string      `json:"batch_id,omitempty"`
	IgnoredReason string      `json:"ignored_reason,omitempty"`

	Extra map[string]json.RawMessage `json:"-"`
}

var knownFields = map[string]bool{
	"message_id": true, "chat_id": true, "chat_type": true, "open_id": true,
	"msg_type": true, "text": true, "image_key": true, "file_key": true,
	"file_name": true, "attachments": true, "received_at": true, "status": true,
	"reply": true, "reaction_id": true, "parent_id": true, "raw_content": true,
	"mentions": true, "source": true, "peer_name": true, "sender_type": true,
	"image_keys": true, "sender_app_id": true, "create_time": true,
	"kind": true, "features": true, "card_action": true,
	"reaction": true, "batch_id": true, "ignored_reason": true,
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
	if r.Attachments == nil {
		r.Attachments = []Attachment{}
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
	dedup *dedup.Index
}

func New(path string, dedupIndex *dedup.Index) *Store {
	return &Store{Path: path, store: jsonl.New(path), dedup: dedupIndex}
}

func nowFloat() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func parseLine(line string) (*Record, bool) {
	var r Record
	if !jsonl.DecodeLine(line, &r) {
		return nil, false
	}
	return &r, true
}

// patchLine updates selected top-level fields while preserving every other
// raw JSON value byte-for-byte at the value level, including unknown nested
// fields written by a newer bridge version.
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

// BadPath 是坏行隔离文件路径（与 inbox 同目录，inbox.bad.jsonl）。
func (s *Store) BadPath() string {
	ext := filepath.Ext(s.Path)
	return strings.TrimSuffix(s.Path, ext) + ".bad" + ext
}

// BadLineCount 统计当前 inbox 中无法解析的行数 + 已隔离坏行数（doctor 暴露）。
func (s *Store) BadLineCount() int {
	n := 0
	if lines, err := s.store.ReadLines(); err == nil {
		for _, line := range lines {
			if _, ok := parseLine(line); !ok {
				n++
			}
		}
	}
	if lines, err := jsonl.New(s.BadPath()).ReadLines(); err == nil {
		n += len(lines)
	}
	return n
}

// isolateBadLines 把坏行原样追加到 .bad 隔离文件（保留证据、不进归档）。
func (s *Store) isolateBadLines(bad []string) error {
	if len(bad) == 0 {
		return nil
	}
	f, err := os.OpenFile(s.BadPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, line := range bad {
		if _, err := f.WriteString(line + "\n"); err != nil {
			return err
		}
	}
	return f.Sync()
}

func (s *Store) rotateIfNeeded(lines []string) ([]string, bool, error) {
	var first, last float64
	var good, bad []string
	for _, line := range lines {
		r, ok := parseLine(line)
		if !ok {
			// 坏行不再阻止轮转：轮转时隔离到 .bad 文件并计数。
			bad = append(bad, line)
			continue
		}
		if r.Status == "new" {
			// Do not rotate away unprocessed messages; the hook only reads the
			// current inbox file.
			return lines, false, nil
		}
		good = append(good, line)
		if first == 0 {
			first = r.ReceivedAt
		}
		last = r.ReceivedAt
	}
	if last <= 0 {
		return lines, false, nil
	}
	now := time.Now()
	if time.Unix(int64(last), 0).Format("200601") == now.Format("200601") {
		return lines, false, nil
	}
	tag := time.Unix(int64(first), 0).Format("200601")
	if first <= 0 {
		tag = now.Format("200601")
	}
	ext := filepath.Ext(s.Path)
	base := strings.TrimSuffix(s.Path, ext)
	archive := fmt.Sprintf("%s-%s%s", base, tag, ext)
	for n := 2; ; n++ {
		if _, err := os.Stat(archive); os.IsNotExist(err) {
			break
		}
		archive = fmt.Sprintf("%s-%s-%d%s", base, tag, n, ext)
	}
	var buf bytes.Buffer
	for _, line := range good {
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		return lines, false, err
	}
	if err := s.isolateBadLines(bad); err != nil {
		return lines, false, err
	}
	return []string{}, true, nil
}

// Append writes a new record. It returns false for a duplicate message_id.
func (s *Store) Append(rec *Record) (bool, error) {
	if rec == nil || rec.MessageID == "" {
		return false, fmt.Errorf("inbox record missing message_id")
	}
	if s.dedup != nil && s.dedup.Seen(rec.MessageID) {
		return false, nil
	}
	if rec.ReceivedAt == 0 {
		rec.ReceivedAt = nowFloat()
	}
	if rec.Status == "" {
		rec.Status = "new"
	}
	if rec.Attachments == nil {
		rec.Attachments = []Attachment{}
	}
	if rec.Kind == "" {
		rec.Kind = "message"
	}
	added := false
	_, err := s.store.Rewrite(func(lines []string) ([]string, bool, error) {
		lines, rotated, err := s.rotateIfNeeded(lines)
		if err != nil {
			return lines, false, err
		}
		for _, line := range lines {
			if old, ok := parseLine(line); ok && old.MessageID == rec.MessageID {
				return lines, rotated, nil
			}
		}
		b, err := jsonl.Marshal(rec)
		if err != nil {
			return lines, false, err
		}
		added = true
		return append(lines, string(b)), true, nil
	})
	if err != nil || !added {
		return added, err
	}
	if s.dedup != nil {
		if err := s.dedup.Add(rec.MessageID); err != nil {
			return true, err
		}
	}
	return true, nil
}

func (s *Store) Exists(messageID string) bool {
	if s.dedup != nil && s.dedup.Seen(messageID) {
		return true
	}
	_, ok := s.Get(messageID)
	return ok
}

func (s *Store) Get(messageID string) (*Record, bool) {
	lines, err := s.store.ReadLines()
	if err != nil {
		return nil, false
	}
	for _, line := range lines {
		if r, ok := parseLine(line); ok && r.MessageID == messageID {
			return r, true
		}
	}
	return nil, false
}

func (s *Store) ListNew() ([]*Record, error) {
	lines, err := s.store.ReadLines()
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, line := range lines {
		if r, ok := parseLine(line); ok && r.Status == "new" {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) allLinesIncludingArchives() []string {
	var out []string
	ext := filepath.Ext(s.Path)
	base := strings.TrimSuffix(filepath.Base(s.Path), ext)
	pattern := filepath.Join(filepath.Dir(s.Path), base+"-*"+ext)
	archives, _ := filepath.Glob(pattern)
	// Archives first so current-file records win for chat_type.
	for _, path := range archives {
		lines, _ := jsonl.New(path).ReadLines()
		out = append(out, lines...)
	}
	lines, _ := s.store.ReadLines()
	out = append(out, lines...)
	return out
}

// LatestP2PChatForOpenID returns the most recent non-group chat_id seen for
// an open_id (used to route stuck alerts to the owner's private chat).
func (s *Store) LatestP2PChatForOpenID(openID string) (string, bool) {
	best := ""
	bestAt := -1.0
	for _, line := range s.allLinesIncludingArchives() {
		r, ok := parseLine(line)
		if !ok || r.OpenID != openID || r.ChatID == "" || r.ChatType == "group" {
			continue
		}
		if r.ReceivedAt >= bestAt {
			bestAt = r.ReceivedAt
			best = r.ChatID
		}
	}
	return best, best != ""
}

func (s *Store) KnownChats() map[string]bool {
	out := map[string]bool{}
	for _, line := range s.allLinesIncludingArchives() {
		if r, ok := parseLine(line); ok && r.ChatID != "" {
			out[r.ChatID] = true
		}
	}
	return out
}

func (s *Store) KnownChatTypes() map[string]string {
	out := map[string]string{}
	for _, line := range s.allLinesIncludingArchives() {
		if r, ok := parseLine(line); ok && r.ChatID != "" && r.ChatType != "" {
			out[r.ChatID] = r.ChatType
		}
	}
	return out
}

func (s *Store) SetReactionID(messageID, reactionID string) (string, bool, error) {
	effective := ""
	found := false
	_, err := s.store.Rewrite(func(lines []string) ([]string, bool, error) {
		changed := false
		out := make([]string, 0, len(lines))
		for _, line := range lines {
			r, ok := parseLine(line)
			if !ok || r.MessageID != messageID {
				out = append(out, line)
				continue
			}
			found = true
			if r.Status != "new" {
				out = append(out, line)
				continue
			}
			if r.ReactionID != "" {
				effective = r.ReactionID
				out = append(out, line)
				continue
			}
			effective = reactionID
			patched, ok := patchLine(line, map[string]any{"reaction_id": reactionID})
			if !ok {
				return lines, false, fmt.Errorf("patch inbox line failed")
			}
			out = append(out, patched)
			changed = true
		}
		return out, changed, nil
	})
	return effective, found, err
}

func (s *Store) MarkDone(messageID, reply string) (bool, error) {
	changed := false
	_, err := s.store.Rewrite(func(lines []string) ([]string, bool, error) {
		out := make([]string, 0, len(lines))
		changedAny := false
		for _, line := range lines {
			r, ok := parseLine(line)
			if !ok || r.MessageID != messageID || r.Status != "new" {
				out = append(out, line)
				continue
			}
			updates := map[string]any{"status": "done"}
			if reply != "" {
				updates["reply"] = reply
			}
			patched, ok := patchLine(line, updates)
			if !ok {
				return lines, false, fmt.Errorf("patch inbox line failed")
			}
			out = append(out, patched)
			changedAny = true
			changed = true
		}
		return out, changedAny, nil
	})
	return changed, err
}

func (s *Store) ParentAuthor(parentID string) (string, bool) {
	if parentID == "" {
		return "", false
	}
	r, ok := s.Get(parentID)
	if !ok {
		return "", false
	}
	return r.OpenID, true
}
