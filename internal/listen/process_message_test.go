package listen

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/dedup"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/policy"
)

// Regression (2026-12-28, 小二/阿澈): ignored messages were not recorded
// in dedup, so every history-backfill pass re-evaluated them and
// re-counted the circuit-breaker streak (bot_streak 276/361). An
// ignored message must be marked seen so replays skip evaluation.
func TestProcessMessageIgnoredRecordedInDedup(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Bridge.AllowOpenIDs = []string{"ou_owner"}
	cfg.Bridge.SelfOpenID = "ou_self"
	cfg.Bridge.SelfName = "小满"
	cfg.Policy.AllowBots = "mentions"

	dedupIndex, err := dedup.Open(filepath.Join(dir, "dedup.log"), filepath.Join(dir, "inbox.jsonl"), 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	streaks, err := policy.OpenStreakStore(filepath.Join(dir, "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	r := &Runner{
		cfg:    cfg,
		inbox:  inbox.New(filepath.Join(dir, "inbox.jsonl"), dedupIndex),
		dedup:  dedupIndex,
		policy: policy.New(cfg, nil, streaks),
		Logf:   func(format string, args ...any) { logs = append(logs, format) },
	}
	// Non-peer bot message that does not mention self: ignored, but
	// still counts once toward the streak.
	rec := &inbox.Record{
		MessageID: "om_ignored_bot", ChatID: "oc_group", ChatType: "group",
		OpenID: "ou_other_bot", SenderType: "app", MsgType: "text", Text: "hi",
	}
	if r.processMessage(context.Background(), rec) {
		t.Fatal("ignored bot message should not be accepted")
	}
	if !dedupIndex.Seen(rec.MessageID) {
		t.Fatal("ignored message must be recorded in dedup")
	}
	ignoreLogs := 0
	for _, l := range logs {
		if strings.Contains(l, "忽略消息") {
			ignoreLogs++
		}
	}
	// Backfill replay of the same message: skipped before evaluation,
	// so no second ignore log and no second streak count.
	replay := *rec
	if r.processMessage(context.Background(), &replay) {
		t.Fatal("replay should not be accepted")
	}
	for _, l := range logs {
		if strings.Contains(l, "忽略消息") {
			ignoreLogs--
		}
	}
	if ignoreLogs != 0 {
		t.Errorf("replay re-evaluated the ignored message (ignore log count drift %d)", ignoreLogs)
	}
	if snap := streaks.Observe("oc_group", "om_probe", "ou_other_bot", true, false, time.Time{}, time.Now()); snap.Streak != 2 {
		t.Errorf("streak after one ignored + probe = %d, want 2 (ignored counted exactly once)", snap.Streak)
	}
}
