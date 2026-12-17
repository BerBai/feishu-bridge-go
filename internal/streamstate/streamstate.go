package streamstate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/filelock"
)

type Stream struct {
	ID               string          `json:"id"`
	ChatID           string          `json:"chat_id"`
	InboxMessageID   string          `json:"inbox_message_id,omitempty"`
	CurrentMessageID string          `json:"current_message_id"`
	Title            string          `json:"title,omitempty"`
	Seq              int             `json:"seq"`
	Updates          int             `json:"updates"`
	LastContentHash  string          `json:"last_content_hash,omitempty"`
	LastCard         json.RawMessage `json:"last_card,omitempty"`
	LastUpdateAt     float64         `json:"last_update_at,omitempty"`
	Closed           bool            `json:"closed,omitempty"`
	CreatedAt        float64         `json:"created_at"`

	// Progress / stuck detection (only additive fields; old readers ignore them).
	Round               int     `json:"round,omitempty"`
	Phase               string  `json:"phase,omitempty"`
	Detail              string  `json:"detail,omitempty"`
	ProgressText        string  `json:"progress_text,omitempty"`
	LastProgressAt      float64 `json:"last_progress_at,omitempty"`
	LastHeartbeatAt     float64 `json:"last_heartbeat_at,omitempty"`
	QuietUntil          float64 `json:"quiet_until,omitempty"`
	StuckLevel          int     `json:"stuck_level,omitempty"` // 0 normal, 1 warn, 2 stuck
	Slow                bool    `json:"slow,omitempty"`
	StuckSince          float64 `json:"stuck_since,omitempty"`
	LastStuckAlertAt    float64 `json:"last_stuck_alert_at,omitempty"`
	RecoveredAt         float64 `json:"recovered_at,omitempty"`
	RecoveredGapSeconds float64 `json:"recovered_gap_seconds,omitempty"`
	RecoveryNotifiedAt  float64 `json:"recovery_notified_at,omitempty"`
	RetryRequestedAt    float64 `json:"retry_requested_at,omitempty"`
	AbandonRequestedAt  float64 `json:"abandon_requested_at,omitempty"`
}

type fileData struct {
	Streams map[string]*Stream `json:"streams"`
}

type Store struct {
	path string
	mu   sync.Mutex
	d    fileData
	// Now supplies the current unix time in seconds; tests override it.
	Now func() float64
}

func (s *Store) now() float64 {
	if s.Now != nil {
		return s.Now()
	}
	return nowFloat()
}

func Open(path string) (*Store, error) {
	s := &Store{path: path, d: fileData{Streams: map[string]*Stream{}}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	s.loadLocked()
	return s, nil
}

func nowFloat() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (s *Store) loadLocked() {
	s.d = fileData{Streams: map[string]*Stream{}}
	if raw, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(raw, &s.d)
	}
	if s.d.Streams == nil {
		s.d.Streams = map[string]*Stream{}
	}
}

func (s *Store) withLock(exclusive bool, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, err := filelock.Acquire(s.path, exclusive, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	s.loadLocked()
	if err := fn(); err != nil {
		return err
	}
	if exclusive {
		return s.writeLocked(lock.File())
	}
	return nil
}

func (s *Store) Create(chatID, inboxMessageID, currentMessageID, title string, card json.RawMessage, hash string) (*Stream, error) {
	var out *Stream
	err := s.withLock(true, func() error {
		now := s.now()
		st := &Stream{
			ID: currentMessageID, ChatID: chatID, InboxMessageID: inboxMessageID,
			CurrentMessageID: currentMessageID, Title: title, CreatedAt: now,
			LastContentHash: hash, LastCard: append(json.RawMessage(nil), card...), LastUpdateAt: now,
			LastProgressAt: now, LastHeartbeatAt: now,
		}
		s.d.Streams[st.ID] = st
		cp := *st
		out = &cp
		return nil
	})
	return out, err
}

func (s *Store) Get(id string) (*Stream, bool) {
	var out *Stream
	ok := false
	_ = s.withLock(false, func() error {
		if st, found := s.findLocked(id); found {
			cp := *st
			out = &cp
			ok = true
		}
		return nil
	})
	return out, ok
}

func (s *Store) NextSeq(id string) (int, error) {
	seq := 0
	err := s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		st.Seq++
		seq = st.Seq
		return nil
	})
	return seq, err
}

func (s *Store) MarkUpdated(id, currentMessageID, hash string, continuation bool, card json.RawMessage) error {
	return s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		if currentMessageID != "" {
			st.CurrentMessageID = currentMessageID
		}
		st.LastContentHash = hash
		if len(card) > 0 {
			st.LastCard = append(json.RawMessage(nil), card...)
		}
		st.LastUpdateAt = s.now()
		if continuation {
			st.Updates = 0
		} else {
			st.Updates++
		}
		return nil
	})
}

func (s *Store) Close(id string) error {
	return s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		st.Closed = true
		st.LastUpdateAt = s.now()
		return nil
	})
}

// CloseByInbox closes every open stream bound to the given inbox record and
// returns how many were closed. A worker that finishes with a normal reply
// (instead of stream-close) marks the inbox done; the stream must stop being
// judged for stuckness at the same moment, not linger as an orphan.
func (s *Store) CloseByInbox(inboxMessageID string) int {
	if inboxMessageID == "" {
		return 0
	}
	n := 0
	_ = s.withLock(true, func() error {
		for _, st := range s.d.Streams {
			if !st.Closed && st.InboxMessageID == inboxMessageID {
				st.Closed = true
				st.LastUpdateAt = s.now()
				n++
			}
		}
		return nil
	})
	return n
}

// ProgressUpdate carries one worker progress report.
type ProgressUpdate struct {
	Round        int
	Phase        string
	Detail       string
	Text         string
	QuietSeconds float64 // >0: no progress expected for this many seconds
}

// MarkProgress records a worker progress report. When the stream had been
// without progress for longer than warnAfter, the recovery gap is recorded so
// the watcher can render the recovery state and notify once.
func (s *Store) MarkProgress(id string, up ProgressUpdate, warnAfter time.Duration) (*Stream, error) {
	return s.markProgressAt(id, up, warnAfter, s.now())
}

func (s *Store) markProgressAt(id string, up ProgressUpdate, warnAfter time.Duration, now float64) (*Stream, error) {
	var out *Stream
	err := s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		if st.Closed {
			return fmt.Errorf("stream closed: %s", id)
		}
		prevProgress := st.LastProgressAt
		if prevProgress == 0 {
			prevProgress = st.CreatedAt
		}
		// Only record a recovery when the stream actually entered warn/stuck.
		// Progress arriving after a long-but-unwarned gap (Slow, quiet, or the
		// watcher had not ticked yet) must not leave a pending RecoveredAt:
		// the watcher would consume that stale timestamp as a fresh recovery
		// on a later warn entry, flapping warn -> recovered -> warn with no
		// new progress (2026-12-17 incident).
		if gap := now - prevProgress; warnAfter > 0 && gap > warnAfter.Seconds() && (st.StuckLevel >= 1 || st.StuckSince > 0) {
			st.RecoveredAt = now
			st.RecoveredGapSeconds = gap
		}
		if up.Round > 0 {
			st.Round = up.Round
		}
		if up.Phase != "" {
			st.Phase = up.Phase
		}
		if up.Detail != "" {
			st.Detail = up.Detail
		}
		if up.Text != "" {
			st.ProgressText = up.Text
		}
		st.LastProgressAt = now
		st.LastHeartbeatAt = now
		if up.QuietSeconds > 0 {
			st.QuietUntil = now + up.QuietSeconds
		}
		cp := *st
		out = &cp
		return nil
	})
	return out, err
}

// TouchProgress marks worker activity without round metadata (legacy
// edit --stream path). Watcher-initiated card updates must NOT call this.
func (s *Store) TouchProgress(id string, warnAfter time.Duration) error {
	_, err := s.markProgressAt(id, ProgressUpdate{}, warnAfter, s.now())
	return err
}

// MarkHeartbeat refreshes liveness only; it never counts as progress.
func (s *Store) MarkHeartbeat(id string, quietSeconds float64) (*Stream, error) {
	return s.markHeartbeatAt(id, quietSeconds, s.now())
}

func (s *Store) markHeartbeatAt(id string, quietSeconds, now float64) (*Stream, error) {
	var out *Stream
	err := s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		if st.Closed {
			return fmt.Errorf("stream closed: %s", id)
		}
		st.LastHeartbeatAt = now
		if quietSeconds > 0 {
			st.QuietUntil = now + quietSeconds
		}
		cp := *st
		out = &cp
		return nil
	})
	return out, err
}

// SetWatchState persists the watcher's level/slow verdict. Entering level>=1
// stamps StuckSince (kept across warn->stuck escalation); returning to
// level 0 with slow=false clears it.
func (s *Store) SetWatchState(id string, level int, slow bool) error {
	return s.setWatchStateAt(id, level, slow, s.now())
}

func (s *Store) setWatchStateAt(id string, level int, slow bool, now float64) error {
	return s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		if level >= 1 && st.StuckLevel < 1 {
			st.StuckSince = now
		}
		if level == 0 && !slow {
			st.StuckSince = 0
		}
		st.StuckLevel = level
		st.Slow = slow
		return nil
	})
}

// MarkStuckAlerted records that the stuck alert was sent (repeat throttle).
func (s *Store) MarkStuckAlerted(id string) error {
	return s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		st.LastStuckAlertAt = s.now()
		return nil
	})
}

// MarkRecoveryNotified records that the recovery notice was sent.
func (s *Store) MarkRecoveryNotified(id string) error {
	return s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		st.RecoveryNotifiedAt = st.RecoveredAt
		return nil
	})
}

// MarkStreamAction records an owner card-button decision (retry/abandon).
// The bridge never closes the task itself; the main session acts on the
// inbox record. The timestamps only suppress repeat stuck alerts.
func (s *Store) MarkStreamAction(id, action string) error {
	return s.withLock(true, func() error {
		st, ok := s.findLocked(id)
		if !ok {
			return fmt.Errorf("stream not found: %s", id)
		}
		switch action {
		case "retry":
			st.RetryRequestedAt = s.now()
		case "abandon":
			st.AbandonRequestedAt = s.now()
		default:
			return fmt.Errorf("unknown stream action: %s", action)
		}
		return nil
	})
}

// ListOpen returns copies of all non-closed streams.
func (s *Store) ListOpen() []*Stream {
	var out []*Stream
	_ = s.withLock(false, func() error {
		for _, st := range s.d.Streams {
			if !st.Closed {
				cp := *st
				out = append(out, &cp)
			}
		}
		return nil
	})
	return out
}

// Thresholds for stuck evaluation.
type Thresholds struct {
	WarnAfter      time.Duration // no progress beyond this -> warn candidate
	StuckAfter     time.Duration // no progress beyond this -> stuck candidate
	HeartbeatStale time.Duration // heartbeat older than this -> unresponsive
	StuckHeartbeat time.Duration // heartbeat older than this (with StuckAfter) -> stuck
}

// Eval is the watcher's verdict for one stream at one instant.
type Eval struct {
	Level        int // 0 normal, 1 warn, 2 stuck
	Slow         bool
	Quiet        bool
	ProgressAge  time.Duration // raw silence since last progress (display)
	HeartbeatAge time.Duration
	// EffectiveAge is the silence used for judging: after a declared
	// quiet window expires, the warn->stuck ramp restarts from the
	// quiet deadline instead of jumping straight to stuck.
	EffectiveAge time.Duration
	// HeartbeatIndependent is true only when a heartbeat arrived after
	// the last progress. Workers blocked in a long tool call cannot
	// emit heartbeats, so heartbeat==progress must not be reported as
	// "heartbeat stopped" (2026-12-17 false-alarm lesson).
	HeartbeatIndependent bool
	// WaitingUser marks phase=waiting_user: the task waits on the
	// owner, so silence is never judged warn/stuck.
	WaitingUser bool
	// RestartGrace is set by the watcher (not Evaluate) while a
	// freshly restarted listener gives pre-restart streams a grace
	// window before judging them again.
	RestartGrace bool
}

// phaseThresholds scales the base thresholds by phase. Long waits
// (subagent/browser) legitimately stay silent far longer than a tool
// round; waiting_user is exempt because the ball is in the owner's
// court, not the worker's.
func phaseThresholds(phase string, th Thresholds) (warn, stuck, hbStale, hbStuck time.Duration, exempt bool) {
	switch phase {
	case "waiting_user":
		return 0, 0, 0, 0, true
	case "waiting_subagent", "browser":
		return th.WarnAfter * 2, th.StuckAfter * 2, th.HeartbeatStale * 2, th.StuckHeartbeat * 2, false
	default:
		return th.WarnAfter, th.StuckAfter, th.HeartbeatStale, th.StuckHeartbeat, false
	}
}

// Evaluate judges progress/heartbeat ages only. Card PATCH success is
// deliberately not an input: Feishu-side jitter must not read as stuck.
func Evaluate(st *Stream, th Thresholds, now float64) Eval {
	lastProgress := st.LastProgressAt
	if lastProgress == 0 {
		lastProgress = st.CreatedAt
	}
	lastHeartbeat := st.LastHeartbeatAt
	if lastHeartbeat == 0 {
		lastHeartbeat = lastProgress
	}
	progressAge := time.Duration((now - lastProgress) * float64(time.Second))
	heartbeatAge := time.Duration((now - lastHeartbeat) * float64(time.Second))
	if progressAge < 0 {
		progressAge = 0
	}
	if heartbeatAge < 0 {
		heartbeatAge = 0
	}
	ev := Eval{
		ProgressAge: progressAge, HeartbeatAge: heartbeatAge,
		Quiet: st.QuietUntil > now, EffectiveAge: progressAge,
		HeartbeatIndependent: lastHeartbeat > lastProgress+1,
	}
	warn, stuck, hbStale, hbStuck, exempt := phaseThresholds(st.Phase, th)
	if exempt {
		ev.WaitingUser = true
		ev.Slow = true
		return ev
	}
	// Quiet ramp: silence until QuietUntil was declared normal, so the
	// judging clock restarts there — warn at QuietUntil, stuck one
	// (stuck-warn) later — instead of expiring straight into stuck.
	if st.QuietUntil > lastProgress && warn > 0 {
		if rampStart := st.QuietUntil - warn.Seconds(); rampStart > lastProgress {
			eff := time.Duration((now - rampStart) * float64(time.Second))
			if eff < 0 {
				eff = 0
			}
			ev.EffectiveAge = eff
		}
	}
	if ev.EffectiveAge <= warn {
		// Inside a declared quiet window the raw silence may already
		// exceed warn; surface that as Slow (card note), not warn.
		if ev.Quiet && progressAge > warn {
			ev.Slow = true
		}
		return ev
	}
	if ev.Quiet || heartbeatAge <= hbStale {
		ev.Slow = true
		return ev
	}
	if ev.EffectiveAge > stuck && heartbeatAge > hbStuck {
		ev.Level = 2
		return ev
	}
	ev.Level = 1
	return ev
}

func (s *Store) findLocked(id string) (*Stream, bool) {
	if st, ok := s.d.Streams[id]; ok {
		return st, true
	}
	for _, st := range s.d.Streams {
		if st.CurrentMessageID == id {
			return st, true
		}
	}
	return nil, false
}

func (s *Store) writeLocked(f *os.File) error {
	b, err := json.Marshal(s.d)
	if err != nil {
		return err
	}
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
