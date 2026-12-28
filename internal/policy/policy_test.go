package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
)

const (
	ownerID = "ou_owner_fake"
	selfID  = "ou_self_fake"
	peerID  = "ou_peer_fake"
	otherID = "ou_other_fake"
	groupID = "oc_group_fake"
)

func testCfg() *config.Config {
	return &config.Config{
		Bridge: config.Bridge{
			AllowOpenIDs: []string{ownerID},
			SelfOpenID:   selfID,
			SelfName:     "小满",
			PeerRules: []config.PeerRule{{
				OpenID: peerID, ChatID: groupID,
				MentionOpenID: selfID, MentionName: "小满", Name: "阿恬",
			}},
		},
		Policy: config.Policy{
			GroupPolicy:     "allowlist",
			AllowBots:       "mentions",
			CollectiveNames: []string{"你们几个", "大家"},
		},
	}
}

var groupRecSeq int

// groupRec gives each record a unique message_id, like real traffic:
// streak counting is idempotent per message_id, so reusing one ID
// across Evaluate calls would (correctly) count only once.
func groupRec(openID string) *inbox.Record {
	groupRecSeq++
	return &inbox.Record{
		MessageID: fmt.Sprintf("om_test_%d", groupRecSeq), ChatID: groupID, ChatType: "group",
		OpenID: openID, SenderType: "user", MsgType: "text", Text: "hello",
	}
}

func mentionSelf() inbox.Mention { return inbox.Mention{OpenID: selfID, Name: "小满"} }
func mentionOther() inbox.Mention {
	return inbox.Mention{OpenID: otherID, Name: "路人"}
}

func TestPrivateChatOwnerAccepted(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.ChatType = "p2p"
	rec.ChatID = "oc_p2p_fake"
	dec := ev.Evaluate(rec)
	if !dec.Accept || dec.Source != "owner" {
		t.Fatalf("dec = %+v", dec)
	}
	if !dec.Features.DesignatedAuto || !dec.Features.AutoGet {
		t.Errorf("private owner should auto-get: %+v", dec.Features)
	}
	if dec.Features.DesignatedReason != "private chat" {
		t.Errorf("reason = %q", dec.Features.DesignatedReason)
	}
}

func TestPrivateChatNonOwnerAllowlistRejected(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(otherID)
	rec.ChatType = "p2p"
	dec := ev.Evaluate(rec)
	if dec.Accept || dec.Reason != "not allowlisted" {
		t.Errorf("dec = %+v", dec)
	}
}

func TestPrivateChatUnrestrictedWhenAllowlistEmpty(t *testing.T) {
	cfg := testCfg()
	cfg.Bridge.AllowOpenIDs = nil
	ev := New(cfg, nil, nil)
	rec := groupRec(otherID)
	rec.ChatType = "p2p"
	dec := ev.Evaluate(rec)
	if !dec.Accept || dec.Source != "unrestricted" || !dec.Features.AutoGet {
		t.Errorf("dec = %+v", dec)
	}
}

func TestGroupOwnerMentionSelf(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec := ev.Evaluate(rec)
	if !dec.Accept || dec.Source != "owner" {
		t.Fatalf("dec = %+v", dec)
	}
	if !dec.Features.MentionsSelf || !dec.Features.AutoGet || !dec.Features.DesignatedAuto {
		t.Errorf("features = %+v", dec.Features)
	}
	if dec.Features.DesignatedReason != "mentioned self" {
		t.Errorf("reason = %q", dec.Features.DesignatedReason)
	}
}

func TestGroupOwnerMentionOthersOnly(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Mentions = []inbox.Mention{mentionOther()}
	rec.Text = "@路人 你看看"
	dec := ev.Evaluate(rec)
	if !dec.Accept {
		t.Fatalf("owner message should be accepted as context: %+v", dec)
	}
	if dec.Features.MentionsSelf || dec.Features.AutoGet || dec.Features.DesignatedAuto {
		t.Errorf("features = %+v, want no auto-get", dec.Features)
	}
	if len(dec.Features.MentionsOthers) != 1 || dec.Features.MentionsOthers[0] != otherID {
		t.Errorf("MentionsOthers = %v", dec.Features.MentionsOthers)
	}
	if dec.Features.DesignatedReason != "mentioned others only" {
		t.Errorf("reason = %q", dec.Features.DesignatedReason)
	}
}

func TestGroupOwnerPlainMessageWorkerDecides(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	dec := ev.Evaluate(groupRec(ownerID))
	if !dec.Accept || dec.Features.AutoGet || dec.Features.DesignatedAuto {
		t.Errorf("dec = %+v", dec)
	}
	if dec.Features.DesignatedReason != "worker decides from context" {
		t.Errorf("reason = %q", dec.Features.DesignatedReason)
	}
}

func TestGroupOwnerNameCalled(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Text = "小满看一下这个"
	dec := ev.Evaluate(rec)
	if !dec.Features.NameCalled || !dec.Features.AutoGet {
		t.Errorf("features = %+v", dec.Features)
	}
	if dec.Features.DesignatedReason != "name called" {
		t.Errorf("reason = %q", dec.Features.DesignatedReason)
	}
}

func TestNameCalledSuppressedByMentionOthers(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Text = "小满说让路人看看"
	rec.Mentions = []inbox.Mention{mentionOther()}
	dec := ev.Evaluate(rec)
	if dec.Features.NameCalled {
		t.Errorf("NameCalled should be suppressed when others are mentioned: %+v", dec.Features)
	}
	if dec.Features.AutoGet {
		t.Errorf("AutoGet should be false: %+v", dec.Features)
	}
}

// Core rule: a collective call ("大家…") wakes the worker for confirmation
// (DesignatedAuto) but must NOT auto-Get.
func TestCollectiveOnlyWakesButNoAutoGet(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Text = "大家看一下这个方案"
	dec := ev.Evaluate(rec)
	if !dec.Accept {
		t.Fatalf("dec = %+v", dec)
	}
	if !dec.Features.Collective {
		t.Errorf("Collective should be true: %+v", dec.Features)
	}
	if !dec.Features.DesignatedAuto {
		t.Errorf("collective call should wake worker: %+v", dec.Features)
	}
	if dec.Features.AutoGet {
		t.Errorf("collective-only must NOT auto-get: %+v", dec.Features)
	}
}

func TestCollectiveWithMentionSelfAutoGets(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Text = "大家都看看"
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec := ev.Evaluate(rec)
	if !dec.Features.AutoGet || dec.Features.DesignatedReason != "mentioned self" {
		t.Errorf("features = %+v", dec.Features)
	}
}

func TestCollectiveWithNameCalledAutoGets(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Text = "小满，大家都等你"
	dec := ev.Evaluate(rec)
	if !dec.Features.NameCalled || !dec.Features.AutoGet {
		t.Errorf("features = %+v", dec.Features)
	}
}

func TestCollectiveWithMentionOthersStillNoAutoGet(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(ownerID)
	rec.Text = "大家让路人先说"
	rec.Mentions = []inbox.Mention{mentionOther()}
	dec := ev.Evaluate(rec)
	if !dec.Features.Collective || dec.Features.AutoGet {
		t.Errorf("features = %+v", dec.Features)
	}
	if !dec.Features.DesignatedAuto {
		t.Errorf("collective branch should still wake worker: %+v", dec.Features)
	}
}

func TestReplyToSelf(t *testing.T) {
	resolver := func(parentID string) (string, bool) {
		if parentID == "om_self_msg" {
			return selfID, true
		}
		return otherID, true
	}
	ev := New(testCfg(), resolver, nil)

	rec := groupRec(ownerID)
	rec.ParentID = "om_self_msg"
	dec := ev.Evaluate(rec)
	if !dec.Features.ReplyToSelf || !dec.Features.AutoGet {
		t.Errorf("reply to self: %+v", dec.Features)
	}
	if dec.Features.DesignatedReason != "reply to self" {
		t.Errorf("reason = %q", dec.Features.DesignatedReason)
	}

	rec2 := groupRec(ownerID)
	rec2.ParentID = "om_other_msg"
	dec2 := ev.Evaluate(rec2)
	if dec2.Features.ReplyToSelf || dec2.Features.AutoGet || dec2.Features.ParentUnresolved {
		t.Errorf("reply to other: %+v", dec2.Features)
	}
}

func TestParentUnresolved(t *testing.T) {
	ev := New(testCfg(), func(string) (string, bool) { return "", false }, nil)
	rec := groupRec(ownerID)
	rec.ParentID = "om_unknown"
	dec := ev.Evaluate(rec)
	if !dec.Features.ParentUnresolved || dec.Features.ReplyToSelf || dec.Features.AutoGet {
		t.Errorf("features = %+v", dec.Features)
	}
	// Nil resolver behaves the same.
	ev2 := New(testCfg(), nil, nil)
	dec2 := ev2.Evaluate(rec)
	if !dec2.Features.ParentUnresolved {
		t.Errorf("nil resolver: %+v", dec2.Features)
	}
	// Collective + unresolved parent: still no auto-get.
	rec3 := groupRec(ownerID)
	rec3.ParentID = "om_unknown"
	rec3.Text = "大家看看"
	dec3 := ev.Evaluate(rec3)
	if dec3.Features.AutoGet {
		t.Errorf("collective+unresolved should not auto-get: %+v", dec3.Features)
	}
}

func TestGroupNonOwnerAllowlistRejectedEvenWhenMentioningSelf(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(otherID)
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec := ev.Evaluate(rec)
	if dec.Accept || dec.Reason != "not allowlisted" {
		t.Errorf("dec = %+v", dec)
	}
	if !dec.Features.MentionsSelf {
		t.Errorf("features should still be computed: %+v", dec.Features)
	}
}

// group_policy=open: non-owner group members are accepted as context only.
// KNOWN DESIGN QUESTION (pinned): even an explicit @self from a non-owner
// group member does not auto-get under open policy.
func TestGroupPolicyOpenMemberContextOnly_KnownDesignQuestion(t *testing.T) {
	cfg := testCfg()
	cfg.Policy.GroupPolicy = "open"
	ev := New(cfg, nil, nil)

	dec := ev.Evaluate(groupRec(otherID))
	if !dec.Accept || dec.Source != "group_member" {
		t.Fatalf("dec = %+v", dec)
	}
	if dec.Features.AutoGet || dec.Features.DesignatedAuto {
		t.Errorf("group_member must be context only: %+v", dec.Features)
	}

	rec := groupRec(otherID)
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec2 := ev.Evaluate(rec)
	if !dec2.Accept || dec2.Features.AutoGet {
		t.Errorf("@self from group member under open: %+v (current: no auto-get)", dec2)
	}

	// Open policy does not extend to private chats.
	rec3 := groupRec(otherID)
	rec3.ChatType = "p2p"
	dec3 := ev.Evaluate(rec3)
	if dec3.Accept {
		t.Errorf("open policy must not accept non-owner p2p: %+v", dec3)
	}
}

func TestPeerBotMentioningSelfAccepted(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(peerID)
	rec.SenderType = "app"
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec := ev.Evaluate(rec)
	if !dec.Accept || dec.Source != "peer_bot" {
		t.Fatalf("dec = %+v", dec)
	}
	if dec.PeerName != "阿恬" {
		t.Errorf("PeerName = %q", dec.PeerName)
	}
	if !dec.Features.AutoGet || !dec.Features.DesignatedAuto {
		t.Errorf("peer features = %+v", dec.Features)
	}
}

func TestPeerBotMentionByNameOnly(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec(peerID)
	rec.SenderType = "app"
	rec.Mentions = []inbox.Mention{{Name: "小满"}} // no open_id on the mention
	dec := ev.Evaluate(rec)
	if !dec.Accept || dec.Source != "peer_bot" {
		t.Errorf("dec = %+v", dec)
	}
}

func TestPeerBotRejectedCases(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(cfg *config.Config, rec *inbox.Record)
	}{
		{"wrong chat", func(_ *config.Config, r *inbox.Record) { r.ChatID = "oc_other_group" }},
		{"no mention", func(_ *config.Config, r *inbox.Record) { r.Mentions = nil }},
		{"mentions other", func(_ *config.Config, r *inbox.Record) { r.Mentions = []inbox.Mention{mentionOther()} }},
		{"allow_bots none", func(c *config.Config, _ *inbox.Record) { c.Policy.AllowBots = "none" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			rec := groupRec(peerID)
			rec.SenderType = "app"
			rec.Mentions = []inbox.Mention{mentionSelf()}
			tc.mutate(cfg, rec)
			dec := New(cfg, nil, nil).Evaluate(rec)
			if dec.Accept || !strings.HasPrefix(dec.Reason, "non-peer bot") {
				t.Errorf("dec = %+v, want non-peer bot rejection", dec)
			}
		})
	}
}

func TestNonPeerBotRejected(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	for _, senderType := range []string{"app", "bot", "application", "APP"} {
		rec := groupRec("ou_random_bot")
		rec.SenderType = senderType
		rec.Mentions = []inbox.Mention{mentionSelf()}
		dec := ev.Evaluate(rec)
		if dec.Accept || !strings.HasPrefix(dec.Reason, "non-peer bot") {
			t.Errorf("sender_type %q: dec = %+v", senderType, dec)
		}
	}
}

func TestIsBotSender(t *testing.T) {
	for in, want := range map[string]bool{
		"app": true, "bot": true, "application": true,
		"APP": true, " Bot ": true, "Application": true,
		"user": false, "": false, "human": false,
	} {
		if got := IsBotSender(in); got != want {
			t.Errorf("IsBotSender(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestSelfMessageAndMissingSenderRejected(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	dec := ev.Evaluate(groupRec(selfID))
	if dec.Accept || dec.Reason != "self message" {
		t.Errorf("self: %+v", dec)
	}
	dec2 := ev.Evaluate(groupRec(""))
	if dec2.Accept || dec2.Reason != "missing sender" {
		t.Errorf("missing: %+v", dec2)
	}
}

func TestMentionMatchingRules(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	// Name-only mention of self counts as MentionsSelf.
	rec := groupRec(ownerID)
	rec.Mentions = []inbox.Mention{{Name: "小满"}}
	if dec := ev.Evaluate(rec); !dec.Features.MentionsSelf {
		t.Errorf("name-only self mention: %+v", dec.Features)
	}
	// A mention carrying a different open_id is "other" even if the display
	// name equals SelfName (open_id wins over name).
	rec2 := groupRec(ownerID)
	rec2.Mentions = []inbox.Mention{{OpenID: otherID, Name: "小满"}}
	dec2 := ev.Evaluate(rec2)
	if dec2.Features.MentionsSelf {
		t.Errorf("open_id mismatch must not match self by name: %+v", dec2.Features)
	}
	if len(dec2.Features.MentionsOthers) != 1 {
		t.Errorf("MentionsOthers = %v", dec2.Features.MentionsOthers)
	}
}

// KNOWN LIMITATION (pinned): with SelfOpenID unset, a mention that carries
// the self open_id does not match by name. config.normalize normally derives
// SelfOpenID from peer rules, but a config with neither self_open_id nor
// peer_rules silently loses @self detection.
func TestMentionSelfByNameWithoutSelfOpenID(t *testing.T) {
	cfg := testCfg()
	cfg.Bridge.SelfOpenID = ""
	cfg.Bridge.PeerRules = nil
	ev := New(cfg, nil, nil)
	rec := groupRec(ownerID)
	rec.Mentions = []inbox.Mention{{OpenID: selfID, Name: "小满"}}
	dec := ev.Evaluate(rec)
	if !dec.Features.MentionsSelf || !dec.Features.AutoGet {
		t.Errorf("MentionsSelf by name = %+v, want true with AutoGet", dec.Features)
	}
}

func TestUnrestrictedGroupDesignation(t *testing.T) {
	cfg := testCfg()
	cfg.Bridge.AllowOpenIDs = nil
	ev := New(cfg, nil, nil)

	rec := groupRec(otherID)
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec := ev.Evaluate(rec)
	if dec.Source != "unrestricted" || !dec.Features.AutoGet {
		t.Errorf("@self unrestricted: %+v", dec)
	}

	rec2 := groupRec(otherID)
	rec2.Text = "大家看看"
	dec2 := ev.Evaluate(rec2)
	if !dec2.Accept || dec2.Features.AutoGet || !dec2.Features.DesignatedAuto {
		t.Errorf("collective unrestricted: %+v", dec2)
	}

	dec3 := ev.Evaluate(groupRec(otherID))
	if !dec3.Accept || dec3.Features.AutoGet {
		t.Errorf("plain unrestricted: %+v", dec3)
	}
}

func TestBotStreakCircuitBreaker(t *testing.T) {
	dir := t.TempDir()
	streaks, err := OpenStreakStore(filepath.Join(dir, "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev := New(testCfg(), nil, streaks)
	bot := func() *inbox.Record {
		r := groupRec("ou_random_bot")
		r.SenderType = "app"
		return r
	}
	for i := 1; i < CircuitBreakerThreshold; i++ {
		d := ev.Evaluate(bot())
		if d.Features.BotStreak != i || d.Features.CircuitBreaker {
			t.Errorf("streak%d = %+v, want no breaker below threshold", i, d.Features)
		}
	}
	dTrip := ev.Evaluate(bot())
	if dTrip.Features.BotStreak != CircuitBreakerThreshold || !dTrip.Features.CircuitBreaker {
		t.Errorf("streak at threshold should trip circuit breaker: %+v", dTrip.Features)
	}
	// Owner message resets the streak.
	d4 := ev.Evaluate(groupRec(ownerID))
	if d4.Features.BotStreak != 0 || d4.Features.CircuitBreaker {
		t.Errorf("owner should reset streak: %+v", d4.Features)
	}
	d5 := ev.Evaluate(bot())
	if d5.Features.BotStreak != 1 {
		t.Errorf("streak after reset = %+v", d5.Features)
	}
	// Other chats are independent.
	other := bot()
	other.ChatID = "oc_other_group"
	if d := ev.Evaluate(other); d.Features.BotStreak != 1 {
		t.Errorf("other chat streak = %+v", d.Features)
	}
}

// Pinned semantics: the streak counts bot messages since the last OWNER
// message; a non-owner human message does not reset it.
func TestBotStreakNotResetByNonOwnerHuman(t *testing.T) {
	cfg := testCfg()
	cfg.Policy.GroupPolicy = "open"
	streaks, err := OpenStreakStore(filepath.Join(t.TempDir(), "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev := New(cfg, nil, streaks)
	bot := func() *inbox.Record {
		r := groupRec("ou_random_bot")
		r.SenderType = "app"
		return r
	}
	for i := 1; i < CircuitBreakerThreshold; i++ {
		ev.Evaluate(bot())
	}
	ev.Evaluate(groupRec(otherID)) // group_member, not owner
	d := ev.Evaluate(bot())
	if d.Features.BotStreak != CircuitBreakerThreshold || !d.Features.CircuitBreaker {
		t.Errorf("streak = %+v, want threshold with breaker (non-owner human does not reset)", d.Features)
	}
}

func TestPeerBotsCountTowardStreak(t *testing.T) {
	streaks, err := OpenStreakStore(filepath.Join(t.TempDir(), "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev := New(testCfg(), nil, streaks)
	peer := func() *inbox.Record {
		r := groupRec(peerID)
		r.SenderType = "app"
		r.Mentions = []inbox.Mention{mentionSelf()}
		return r
	}
	for i := 1; i < CircuitBreakerThreshold; i++ {
		ev.Evaluate(peer())
	}
	d := ev.Evaluate(peer())
	if !d.Accept {
		t.Fatalf("peer should still be accepted: %+v", d)
	}
	if d.Features.BotStreak != CircuitBreakerThreshold || !d.Features.CircuitBreaker {
		t.Errorf("peer streak = %+v, want breaker flagged (worker decides)", d.Features)
	}
}

func TestStreakStorePersistenceAndCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy_state.json")
	s1, err := OpenStreakStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s1.Observe(groupID, "om_a", "ou_bot_a", true, false, time.Time{}, time.Now()).Streak; got != 1 {
		t.Errorf("Observe = %d", got)
	}
	if got := s1.Observe("", "om_a", "ou_bot_a", true, false, time.Time{}, time.Now()).Streak; got != 0 {
		t.Errorf("Observe empty chat = %d", got)
	}
	s2, err := OpenStreakStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.Observe(groupID, "om_b", "ou_bot_a", true, false, time.Time{}, time.Now()).Streak; got != 2 {
		t.Errorf("reopened Observe = %d, want 2 (persisted)", got)
	}
	if got := s2.Observe(groupID, "om_c", ownerID, false, true, time.Time{}, time.Now()).Streak; got != 0 {
		t.Errorf("owner Observe = %d, want reset", got)
	}
	// Corrupt state file: Open tolerates it and starts fresh.
	if err := os.WriteFile(path, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	s3, err := OpenStreakStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s3.Observe(groupID, "om_d", "ou_bot_a", true, false, time.Time{}, time.Now()).Streak; got != 1 {
		t.Errorf("corrupt-state Observe = %d, want 1", got)
	}
}

func TestEvaluatorWithoutStreakStore(t *testing.T) {
	ev := New(testCfg(), nil, nil)
	rec := groupRec("ou_random_bot")
	rec.SenderType = "app"
	dec := ev.Evaluate(rec)
	if dec.Features.BotStreak != 0 || dec.Features.CircuitBreaker {
		t.Errorf("nil streak store should leave streak zero: %+v", dec.Features)
	}
}

// Dual floor: the loop signal trips when bot messages exceed distinct
// participating bots, long before the owned-task hard cap.
func TestCircuitLoopParticipants(t *testing.T) {
	streaks, err := OpenStreakStore(filepath.Join(t.TempDir(), "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev := New(testCfg(), nil, streaks)
	bot := func(id string) *inbox.Record {
		r := groupRec(id)
		r.SenderType = "app"
		return r
	}
	// Two bots, one message each: streak 2, participants 2, no loop yet.
	ev.Evaluate(bot("ou_bot_a"))
	d := ev.Evaluate(bot("ou_bot_b"))
	if d.Features.BotStreak != 2 || d.Features.BotParticipants != 2 || d.Features.CircuitLoop || d.Features.CircuitBreaker {
		t.Errorf("two bots once each = %+v, want streak2 participants2 no flags", d.Features)
	}
	// Third bot message (a repeat sender): streak 3 > participants 2 -> loop.
	d = ev.Evaluate(bot("ou_bot_a"))
	if d.Features.BotStreak != 3 || d.Features.BotParticipants != 2 || !d.Features.CircuitLoop || d.Features.CircuitBreaker {
		t.Errorf("ping-pong third = %+v, want loop only", d.Features)
	}
	// Owner speaking resets streak and participants and stamps attention.
	d = ev.Evaluate(groupRec(ownerID))
	if d.Features.BotStreak != 0 || d.Features.BotParticipants != 0 || d.Features.CircuitLoop || !d.Features.OwnerAttention {
		t.Errorf("owner reset = %+v", d.Features)
	}
	// Owner reaction resets the same way.
	ev.Evaluate(bot("ou_bot_a"))
	ev.Evaluate(bot("ou_bot_a"))
	ev.NoteOwnerReaction(groupID)
	d = ev.Evaluate(bot("ou_bot_a"))
	if d.Features.BotStreak != 1 || d.Features.BotParticipants != 1 || d.Features.CircuitLoop || !d.Features.OwnerAttention {
		t.Errorf("after reaction reset = %+v, want streak1 participants1 attention", d.Features)
	}
}

func TestStreakStoreLegacyMigrationAndAttentionWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy_state.json")
	if err := os.WriteFile(path, []byte(`{"oc_group_fake":7}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStreakStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if snap := s.Observe(groupID, "om_e", "ou_bot_a", true, false, time.Time{}, now); snap.Streak != 8 || snap.Participants != 1 {
		t.Errorf("legacy migrated snap = %+v, want streak8 participants1", snap)
	}
	// Attention expires after the window.
	s.Reset(groupID, now.Add(-OwnerAttentionWindow-time.Minute))
	if snap := s.Observe(groupID, "om_f", "ou_bot_a", true, false, time.Time{}, now); snap.OwnerAttention {
		t.Errorf("stale attention = %+v, want expired", snap)
	}
	s.Reset(groupID, now.Add(-time.Minute))
	if snap := s.Observe(groupID, "om_g", "ou_bot_a", true, false, time.Time{}, now); !snap.OwnerAttention {
		t.Errorf("fresh attention = %+v, want present", snap)
	}
}

func TestDesignatedForStoredRecord(t *testing.T) {
	cfg := testCfg()
	// Stored features win, even when re-evaluation would reject.
	stored := groupRec(otherID)
	stored.Features = &inbox.Features{AutoGet: true, DesignatedAuto: true}
	if !DesignatedForStoredRecord(cfg, stored) {
		t.Error("stored AutoGet=true should win")
	}
	stored2 := groupRec(ownerID)
	stored2.Features = &inbox.Features{AutoGet: false, DesignatedAuto: true, Collective: true}
	if DesignatedForStoredRecord(cfg, stored2) {
		t.Error("stored AutoGet=false (collective) should win")
	}
	// Without stored features, re-evaluate.
	rec := groupRec(ownerID)
	rec.Mentions = []inbox.Mention{mentionSelf()}
	if !DesignatedForStoredRecord(cfg, rec) {
		t.Error("@self should re-evaluate to auto-get")
	}
	rec2 := groupRec(ownerID)
	rec2.Text = "大家看看"
	if DesignatedForStoredRecord(cfg, rec2) {
		t.Error("collective-only should re-evaluate to no auto-get")
	}
	if DesignatedForStoredRecord(cfg, groupRec(otherID)) {
		t.Error("non-owner should not auto-get")
	}
}

func TestPeerRuleMatchDirect(t *testing.T) {
	cfg := testCfg()
	rec := groupRec(peerID)
	rec.Mentions = []inbox.Mention{mentionSelf()}
	rule := PeerRuleMatch(cfg, rec)
	if rule == nil || rule.Name != "阿恬" {
		t.Errorf("rule = %+v", rule)
	}
	cfg.Policy.AllowBots = "none"
	if rule := PeerRuleMatch(cfg, rec); rule != nil {
		t.Errorf("AllowBots=none should disable peer rules: %+v", rule)
	}
	cfg2 := testCfg()
	cfg2.Bridge.PeerRules = nil
	if rule := PeerRuleMatch(cfg2, rec); rule != nil {
		t.Errorf("no rules should not match: %+v", rule)
	}
}

// 2026-12-27 回归：新 Bot 按 mention 视角 open_id 登记后，realtime
// sender open_id 对不上、真 @ 被丢。sender_app_id（history/get-message
// 回查得到）必须能独立匹配 peer_rules 的 app_id。
func TestPeerBotMatchedBySenderAppID(t *testing.T) {
	cfg := testCfg()
	cfg.Bridge.PeerRules[0].AppID = "cli_peer_fake"
	rec := groupRec("ou_sender_perspective_differs")
	rec.SenderType = "app"
	rec.SenderAppID = "cli_peer_fake"
	rec.Mentions = []inbox.Mention{mentionSelf()}
	dec := New(cfg, nil, nil).Evaluate(rec)
	if !dec.Accept || dec.Source != "peer_bot" {
		t.Fatalf("sender_app_id 应匹配 peer: %+v", dec)
	}
	if !HasPeerRulesForChat(cfg, groupID) {
		t.Fatal("HasPeerRulesForChat 应为 true（有 app_id 的规则）")
	}
	cfg.Bridge.PeerRules[0].AppID = ""
	if HasPeerRulesForChat(cfg, groupID) {
		t.Fatal("无 app_id 的规则不应触发救援回查")
	}
}

func TestNonPeerBotReasonDistinguishesCases(t *testing.T) {
	cfg := testCfg()
	stranger := groupRec("ou_stranger_bot")
	stranger.SenderType = "app"
	stranger.Mentions = []inbox.Mention{mentionSelf()}
	if got := NonPeerBotReason(cfg, stranger); got != "non-peer bot: sender not in peer_rules" {
		t.Errorf("stranger reason = %q", got)
	}
	noMention := groupRec(peerID)
	noMention.SenderType = "app"
	if got := NonPeerBotReason(cfg, noMention); !strings.Contains(got, "did not mention self") {
		t.Errorf("no-mention reason = %q", got)
	}
	wrongChat := groupRec(peerID)
	wrongChat.SenderType = "app"
	wrongChat.ChatID = "oc_other_group"
	wrongChat.Mentions = []inbox.Mention{mentionSelf()}
	if got := NonPeerBotReason(cfg, wrongChat); !strings.Contains(got, "unregistered chat") {
		t.Errorf("wrong-chat reason = %q", got)
	}
}

// Regression (2026-12-28, 小二/阿澈): history backfill replayed ignored
// bot messages every minute and each replay re-counted the streak,
// inflating bot_streak to 276/361 and tripping the breaker on owned
// work. Observing the same message_id again must not count twice,
// including after an owner reset (pre-reset replays stay counted-once).
func TestStreakObserveIdempotentByMessageID(t *testing.T) {
	streaks, err := OpenStreakStore(filepath.Join(t.TempDir(), "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev := New(testCfg(), nil, streaks)
	bot := groupRec("ou_random_bot")
	bot.SenderType = "app"
	for i := 0; i < 5; i++ {
		d := ev.Evaluate(bot)
		if d.Features.BotStreak != 1 {
			t.Fatalf("replay %d streak = %d, want 1", i, d.Features.BotStreak)
		}
	}
	// Owner resets; replaying the pre-reset bot message must not
	// re-inflate the streak.
	ev.Evaluate(groupRec(ownerID))
	if d := ev.Evaluate(bot); d.Features.BotStreak != 0 {
		t.Errorf("pre-reset replay after owner reset streak = %d, want 0", d.Features.BotStreak)
	}
	// A genuinely new bot message still counts.
	fresh := groupRec("ou_random_bot")
	fresh.SenderType = "app"
	if d := ev.Evaluate(fresh); d.Features.BotStreak != 1 {
		t.Errorf("fresh bot message streak = %d, want 1", d.Features.BotStreak)
	}
}

// Pre-v0.2.4 state may carry a backfill-inflated streak (observed
// 276/361, and 29 after v0.2.3 capped then replays re-added). The
// count is untrusted, so loading clears it instead of keeping the
// breaker tripped on owned work; counting restarts from zero.
func TestStreakStoreClearsInflatedLegacyStreak(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy_state.json")
	if err := os.WriteFile(path, []byte(`{"oc_group_fake":{"streak":361,"participants":["ou_bot_a"],"seen_ids":["om_x"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStreakStore(path)
	if err != nil {
		t.Fatal(err)
	}
	snap := s.Observe(groupID, "om_new", "ou_bot_a", true, false, time.Time{}, time.Now())
	if snap.Streak != 1 || snap.Participants != 1 {
		t.Errorf("cleared legacy streak+1 = %+v, want streak 1 participants 1", snap)
	}
	// State stamped by replay-safe counting keeps a legitimately
	// tripped streak across restarts.
	if err := os.WriteFile(path, []byte(`{"oc_group_fake":{"streak":25,"participants":["ou_bot_a"],"counting_version":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStreakStore(path)
	if err != nil {
		t.Fatal(err)
	}
	snap = s.Observe(groupID, "om_new2", "ou_bot_a", true, false, time.Time{}, time.Now())
	if snap.Streak != 26 {
		t.Errorf("stamped tripped streak+1 = %d, want 26", snap.Streak)
	}
}

// A first-seen backfill replay of a bot message created before the
// owner's last attention must not count toward the post-reset streak
// (2026-12-28: owner had just spoken, replays still pushed streak to
// 29). CreateTime carries the Feishu-side creation time.
func TestPreOwnerAttentionReplayDoesNotCount(t *testing.T) {
	streaks, err := OpenStreakStore(filepath.Join(t.TempDir(), "policy_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ev := New(testCfg(), nil, streaks)
	ev.Evaluate(groupRec(ownerID)) // owner attention = now
	old := groupRec("ou_random_bot")
	old.SenderType = "app"
	old.CreateTime = fmt.Sprintf("%d", time.Now().Add(-time.Hour).UnixMilli())
	if d := ev.Evaluate(old); d.Features.BotStreak != 0 || d.Features.CircuitBreaker {
		t.Errorf("pre-owner replay streak = %d, want 0", d.Features.BotStreak)
	}
	fresh := groupRec("ou_random_bot")
	fresh.SenderType = "app"
	fresh.CreateTime = fmt.Sprintf("%d", time.Now().Add(time.Minute).UnixMilli())
	if d := ev.Evaluate(fresh); d.Features.BotStreak != 1 {
		t.Errorf("fresh bot message streak = %d, want 1", d.Features.BotStreak)
	}
}
