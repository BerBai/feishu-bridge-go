package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/filelock"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
)

type ParentResolver func(parentID string) (authorOpenID string, resolved bool)

type Decision struct {
	Accept   bool
	Source   string
	PeerName string
	Features inbox.Features
	Reason   string
}

// Dual-floor circuit breaker (Jason approved option A on 2026-12-27,
// adapted from Alma/Cumora multi-bot rooms; replaces the fixed 10 from
// 2026-12-23, which broke as the bot count grew):
//
//   - Owned task (owner-assigned work or a coordinator running it): hard
//     cap CircuitBreakerThreshold bot messages since the owner's last
//     attention. The cap does not scale with bot count.
//   - Unowned discussion: the "loop" floor trips as soon as bot messages
//     since the owner's last attention exceed the distinct participating
//     bots (套圈) — two bots ping-ponging trip at 3, six bots get 6.
//
// Owner attention is speaking OR reacting; both reset the counters, and
// attention within OwnerAttentionWindow marks the owner as present.
// Both flags are advisory signals; the worker decides which floor applies
// (it knows whether a task is owned) and pure-ack loops should close well
// before either floor.
const CircuitBreakerThreshold = 20

// OwnerAttentionWindow is how long after the owner last spoke or reacted
// in a chat they still count as present.
const OwnerAttentionWindow = 10 * time.Minute

type Evaluator struct {
	cfg           *config.Config
	parentResolve ParentResolver
	streaks       *StreakStore
}

func New(cfg *config.Config, resolver ParentResolver, streaks *StreakStore) *Evaluator {
	return &Evaluator{cfg: cfg, parentResolve: resolver, streaks: streaks}
}

func IsBotSender(senderType string) bool {
	switch strings.ToLower(strings.TrimSpace(senderType)) {
	case "app", "bot", "application":
		return true
	default:
		return false
	}
}

func mentionMatchesSelf(cfg *config.Config, m inbox.Mention) bool {
	if cfg.Bridge.SelfOpenID != "" {
		if m.OpenID != "" {
			return m.OpenID == cfg.Bridge.SelfOpenID
		}
		return cfg.Bridge.SelfName != "" && m.Name == cfg.Bridge.SelfName
	}
	// Without a known bot open_id, the display name is the only available
	// signal; peer sender/chat constraints still gate peer_bot acceptance.
	return cfg.Bridge.SelfName != "" && m.Name == cfg.Bridge.SelfName
}

func PeerRuleMatch(cfg *config.Config, rec *inbox.Record) *config.PeerRule {
	if cfg.Policy.AllowBots != "mentions" {
		return nil
	}
	for i := range cfg.Bridge.PeerRules {
		rule := &cfg.Bridge.PeerRules[i]
		// Backfill normalization maps a peer's app_id to its open_id, but
		// accept the raw app_id too so records built by any other path
		// still match the same rule.
		if (rec.OpenID != rule.OpenID && (rule.AppID == "" || rec.OpenID != rule.AppID)) || rec.ChatID != rule.ChatID {
			continue
		}
		for _, m := range rec.Mentions {
			if rule.MentionOpenID != "" && m.OpenID != "" && m.OpenID == rule.MentionOpenID {
				return rule
			}
			if rule.MentionName != "" && m.Name == rule.MentionName && (rule.MentionOpenID == "" || m.OpenID == "") {
				return rule
			}
		}
	}
	return nil
}

func (e *Evaluator) Evaluate(rec *inbox.Record) Decision {
	features := inbox.Features{}
	for _, m := range rec.Mentions {
		if mentionMatchesSelf(e.cfg, m) {
			features.MentionsSelf = true
		} else {
			if m.OpenID != "" {
				features.MentionsOthers = append(features.MentionsOthers, m.OpenID)
			}
			if m.Name != "" {
				features.MentionOtherNames = append(features.MentionOtherNames, m.Name)
			}
		}
	}
	features.NameCalled = e.cfg.Bridge.SelfName != "" && strings.Contains(rec.Text, e.cfg.Bridge.SelfName) && len(features.MentionsOthers) == 0 && len(features.MentionOtherNames) == 0
	for _, name := range e.cfg.Policy.CollectiveNames {
		if name != "" && strings.Contains(rec.Text, name) {
			features.Collective = true
			break
		}
	}
	if rec.ParentID != "" {
		if e.parentResolve != nil {
			author, resolved := e.parentResolve(rec.ParentID)
			if resolved {
				features.ReplyToSelf = author != "" && author == e.cfg.Bridge.SelfOpenID
			} else {
				features.ParentUnresolved = true
			}
		} else {
			features.ParentUnresolved = true
		}
	}

	dec := Decision{Features: features}
	if rec.OpenID == "" {
		dec.Reason = "missing sender"
		return dec
	}
	if rec.OpenID == e.cfg.Bridge.SelfOpenID && e.cfg.Bridge.SelfOpenID != "" {
		dec.Reason = "self message"
		return dec
	}

	if rule := PeerRuleMatch(e.cfg, rec); rule != nil {
		dec.Accept = true
		dec.Source = "peer_bot"
		dec.PeerName = rule.Name
		dec.Features.DesignatedAuto = true
		dec.Features.AutoGet = true
		dec.Features.DesignatedReason = "peer_bot mentioned self"
		e.applyStreak(rec, &dec)
		return dec
	}
	if IsBotSender(rec.SenderType) {
		e.applyStreak(rec, &dec)
		dec.Reason = "non-peer bot"
		return dec
	}
	if e.cfg.IsOwner(rec.OpenID) {
		dec.Accept = true
		dec.Source = "owner"
	} else if len(e.cfg.Bridge.AllowOpenIDs) == 0 {
		dec.Accept = true
		dec.Source = "unrestricted"
	} else if rec.ChatType == "group" && e.cfg.Policy.GroupPolicy == "open" {
		dec.Accept = true
		dec.Source = "group_member"
		dec.Features.DesignatedAuto = false
		dec.Features.AutoGet = false
		dec.Features.DesignatedReason = "group_policy open context only"
		e.applyStreak(rec, &dec)
		return dec
	} else {
		dec.Reason = "not allowlisted"
		return dec
	}

	collectiveOnly := dec.Features.Collective && !dec.Features.MentionsSelf && !dec.Features.ReplyToSelf && !dec.Features.NameCalled
	switch {
	case rec.ChatType != "group":
		dec.Features.DesignatedAuto = true
		dec.Features.AutoGet = true
		dec.Features.DesignatedReason = "private chat"
	case dec.Features.MentionsSelf:
		dec.Features.DesignatedAuto = true
		dec.Features.AutoGet = true
		dec.Features.DesignatedReason = "mentioned self"
	case dec.Features.ReplyToSelf:
		dec.Features.DesignatedAuto = true
		dec.Features.AutoGet = true
		dec.Features.DesignatedReason = "reply to self"
	case dec.Features.NameCalled:
		dec.Features.DesignatedAuto = true
		dec.Features.AutoGet = true
		dec.Features.DesignatedReason = "name called"
	case dec.Features.Collective:
		dec.Features.DesignatedAuto = true
		dec.Features.AutoGet = !collectiveOnly
		dec.Features.DesignatedReason = "collective mention; worker confirms before Get"
	case len(dec.Features.MentionsOthers) > 0 || len(dec.Features.MentionOtherNames) > 0:
		dec.Features.DesignatedReason = "mentioned others only"
	default:
		dec.Features.DesignatedReason = "worker decides from context"
	}
	e.applyStreak(rec, &dec)
	return dec
}

func (e *Evaluator) applyStreak(rec *inbox.Record, dec *Decision) {
	if e.streaks == nil {
		return
	}
	snap := e.streaks.Observe(rec.ChatID, rec.OpenID, IsBotSender(rec.SenderType), dec.Source == "owner", time.Now())
	dec.Features.BotStreak = snap.Streak
	dec.Features.BotParticipants = snap.Participants
	dec.Features.CircuitBreaker = snap.Streak >= CircuitBreakerThreshold
	dec.Features.CircuitLoop = snap.Participants > 0 && snap.Streak > snap.Participants
	dec.Features.OwnerAttention = snap.OwnerAttention
}

// NoteOwnerReaction records owner attention from a reaction (the owner
// reacting counts as present and resets the bot counters, same as
// speaking). Called by listen for owner reactions; no-op without a store.
func (e *Evaluator) NoteOwnerReaction(chatID string) {
	if e == nil || e.streaks == nil {
		return
	}
	e.streaks.Reset(chatID, time.Now())
}

// DesignatedForStoredRecord re-evaluates the automatic Get gate for records
// already in the inbox (used by react-batch and hook-poll). Stored features
// win when present because parent resolution may no longer be available.
func DesignatedForStoredRecord(cfg *config.Config, rec *inbox.Record) bool {
	if rec.Features != nil {
		return rec.Features.AutoGet
	}
	ev := New(cfg, nil, nil)
	return ev.Evaluate(rec).Features.AutoGet
}

// StreakSnapshot is the per-chat bot-activity state after an observation.
type StreakSnapshot struct {
	Streak         int
	Participants   int
	OwnerAttention bool
}

type chatStreak struct {
	Streak       int      `json:"streak"`
	Participants []string `json:"participants,omitempty"`
	LastOwnerAt  float64  `json:"last_owner_at,omitempty"`
}

type StreakStore struct {
	path string
	mu   sync.Mutex
	data map[string]*chatStreak
}

func OpenStreakStore(path string) (*StreakStore, error) {
	s := &StreakStore{path: path, data: map[string]*chatStreak{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(raw, &s.data) != nil || s.data == nil {
			// Legacy format (pre-2026-12-27): map[chatID]streakCount.
			legacy := map[string]int{}
			s.data = map[string]*chatStreak{}
			if json.Unmarshal(raw, &legacy) == nil {
				for chatID, n := range legacy {
					s.data[chatID] = &chatStreak{Streak: n}
				}
			}
		}
		for chatID, cs := range s.data {
			if cs == nil {
				s.data[chatID] = &chatStreak{}
			}
		}
	}
	return s, nil
}

func (s *StreakStore) stateLocked(chatID string) *chatStreak {
	cs := s.data[chatID]
	if cs == nil {
		cs = &chatStreak{}
		s.data[chatID] = cs
	}
	return cs
}

func snapshotOf(cs *chatStreak, now time.Time) StreakSnapshot {
	snap := StreakSnapshot{Streak: cs.Streak, Participants: len(cs.Participants)}
	if cs.LastOwnerAt > 0 {
		age := now.Unix() - int64(cs.LastOwnerAt)
		snap.OwnerAttention = age >= 0 && age <= int64(OwnerAttentionWindow/time.Second)
	}
	return snap
}

// Observe records one message: bot messages increment the streak and join
// the participant set; an owner message resets both and stamps attention.
func (s *StreakStore) Observe(chatID, senderID string, isBot, isOwner bool, now time.Time) StreakSnapshot {
	if chatID == "" {
		return StreakSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.stateLocked(chatID)
	switch {
	case isBot:
		cs.Streak++
		if senderID != "" {
			found := false
			for _, id := range cs.Participants {
				if id == senderID {
					found = true
					break
				}
			}
			if !found {
				cs.Participants = append(cs.Participants, senderID)
				sort.Strings(cs.Participants)
			}
		}
	case isOwner:
		cs.Streak = 0
		cs.Participants = nil
		cs.LastOwnerAt = float64(now.Unix())
	}
	snap := snapshotOf(cs, now)
	_ = s.saveLocked()
	return snap
}

// Reset stamps owner attention without a message (owner reaction) and
// clears the bot counters, same as an owner message.
func (s *StreakStore) Reset(chatID string, now time.Time) StreakSnapshot {
	if chatID == "" {
		return StreakSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.stateLocked(chatID)
	cs.Streak = 0
	cs.Participants = nil
	cs.LastOwnerAt = float64(now.Unix())
	snap := snapshotOf(cs, now)
	_ = s.saveLocked()
	return snap
}

func (s *StreakStore) saveLocked() error {
	lock, err := filelock.Acquire(s.path, true, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	b, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	f := lock.File()
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		return err
	}
	return f.Sync()
}
