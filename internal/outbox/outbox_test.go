package outbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "outbox.jsonl")
	return New(path), path
}

func writeRaw(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readRaw(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func lineCount(t *testing.T, path string) int {
	t.Helper()
	raw := strings.TrimSpace(readRaw(t, path))
	if raw == "" {
		return 0
	}
	return strings.Count(raw, "\n") + 1
}

// forceDue rewrites next_retry_at into the past so ClaimDue picks the record.
func forceDue(t *testing.T, path, queueID string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(readRaw(t, path)), "\n")
	for i, line := range lines {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["queue_id"] == queueID {
			m["next_retry_at"] = float64(1)
			b, _ := json.Marshal(m)
			lines[i] = string(b)
		}
	}
	writeRaw(t, path, lines)
}

func TestEnqueueDefaultsAndGet(t *testing.T) {
	s, _ := newStore(t)
	qid, isNew, err := s.Enqueue(&Record{ChatID: "oc_group_fake", InboxMessageID: "om_1", Kind: "reply", Text: "hi"})
	if err != nil || !isNew {
		t.Fatalf("isNew=%v err=%v", isNew, err)
	}
	if !strings.HasPrefix(qid, "q_") {
		t.Errorf("queueID = %q", qid)
	}
	got, ok := s.Get(qid)
	if !ok {
		t.Fatal("Get failed")
	}
	if got.Status != "queued" || got.PayloadType != "text" || got.Attempts != 0 || got.CreatedAt <= 0 {
		t.Errorf("record = %+v", got)
	}
	// Empty kind defaults to progress.
	qid2, _, err := s.Enqueue(&Record{ChatID: "oc_group_fake", Text: "working"})
	if err != nil {
		t.Fatal(err)
	}
	got2, _ := s.Get(qid2)
	if got2.Kind != "progress" {
		t.Errorf("Kind = %q, want progress default", got2.Kind)
	}
}

func TestEnqueueValidation(t *testing.T) {
	s, _ := newStore(t)
	if _, _, err := s.Enqueue(nil); err == nil {
		t.Error("nil record should error")
	}
	if _, _, err := s.Enqueue(&Record{Kind: "bogus"}); err == nil {
		t.Error("bogus kind should error")
	}
	if _, _, err := s.Enqueue(&Record{Kind: "reply", PayloadType: "video"}); err == nil {
		t.Error("bogus payload_type should error")
	}
	for _, pt := range []string{"text", "card", "image"} {
		if _, _, err := s.Enqueue(&Record{Kind: "progress", PayloadType: pt}); err != nil {
			t.Errorf("payload_type %s: %v", pt, err)
		}
	}
}

func TestEnqueueIdempotentReplyAndStreamOpen(t *testing.T) {
	s, path := newStore(t)
	q1, new1, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply", Text: "first"})
	q2, new2, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply", Text: "second (different text)"})
	if q1 != q2 || !new1 || new2 {
		t.Fatalf("q1=%q q2=%q new1=%v new2=%v", q1, q2, new1, new2)
	}
	if lineCount(t, path) != 1 {
		t.Errorf("duplicate reply created a second line")
	}
	got, _ := s.Get(q1)
	if got.Text != "first" {
		t.Errorf("Text = %q, want original kept", got.Text)
	}
	// Different kind for the same inbox message is a different record.
	if _, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "progress", Text: "p"}); !isNew {
		t.Error("progress for same inbox id should be new")
	}
	// Progress records are not idempotent.
	if _, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "progress", Text: "p2"}); !isNew {
		t.Error("second progress should be new")
	}
	// stream_open idempotent per inbox message.
	so1, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_2", Kind: "stream_open", StreamID: "st_1"})
	so2, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_2", Kind: "stream_open", StreamID: "st_1"})
	if so1 != so2 || isNew {
		t.Errorf("stream_open not idempotent: %q %q %v", so1, so2, isNew)
	}
}

func TestEnqueueIdempotentStreamSeq(t *testing.T) {
	s, _ := newStore(t)
	u1, _, _ := s.Enqueue(&Record{ChatID: "oc_g", Kind: "stream_update", StreamID: "st_1", StreamSeq: 3, Text: "a"})
	u2, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", Kind: "stream_update", StreamID: "st_1", StreamSeq: 3, Text: "a again"})
	if u1 != u2 || isNew {
		t.Errorf("same seq should dedupe: %q %q %v", u1, u2, isNew)
	}
	if _, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", Kind: "stream_update", StreamID: "st_1", StreamSeq: 4, Text: "b"}); !isNew {
		t.Error("different seq should be new")
	}
	if _, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", Kind: "stream_close", StreamID: "st_1", StreamSeq: 3, Text: "c"}); !isNew {
		t.Error("stream_close is a different kind, should be new")
	}
	c1, _, _ := s.Enqueue(&Record{ChatID: "oc_g", Kind: "stream_close", StreamID: "st_1", StreamSeq: 9, Text: "x"})
	c2, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", Kind: "stream_close", StreamID: "st_1", StreamSeq: 9, Text: "x"})
	if c1 != c2 || isNew {
		t.Errorf("stream_close same seq should dedupe")
	}
}

func TestEnqueueAfterSentDoesNotResend(t *testing.T) {
	s, _ := newStore(t)
	qid, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply", Text: "hi"})
	claimed, err := s.ClaimDue("worker_a", 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	if ok, _ := s.MarkSent(qid, "om_sent_1", "worker_a"); !ok {
		t.Fatal("MarkSent failed")
	}
	q2, isNew, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply", Text: "hi again"})
	if q2 != qid || isNew {
		t.Errorf("re-enqueue after sent: q=%q isNew=%v, want existing sent record", q2, isNew)
	}
	got, _ := s.Get(qid)
	if got.Status != "sent" || got.SentMessageID != "om_sent_1" {
		t.Errorf("record = %+v", got)
	}
}

func TestClaimDueOrderingAndLimit(t *testing.T) {
	s, _ := newStore(t)
	// Explicit CreatedAt out of insertion order: claim must sort by it.
	for _, spec := range []struct {
		id string
		ts float64
	}{{"om_c", 300}, {"om_a", 100}, {"om_b", 200}} {
		if _, _, err := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: spec.id, Kind: "reply", CreatedAt: spec.ts}); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.ClaimDue("worker_a", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed %d, want limit 2", len(claimed))
	}
	if claimed[0].InboxMessageID != "om_a" || claimed[1].InboxMessageID != "om_b" {
		t.Errorf("claim order = %s,%s want om_a,om_b", claimed[0].InboxMessageID, claimed[1].InboxMessageID)
	}
	for _, c := range claimed {
		if c.Status != "sending" || c.ClaimedBy != "worker_a" || c.ClaimedAt <= 0 {
			t.Errorf("claimed record = %+v", c)
		}
	}
	rest, _ := s.ClaimDue("worker_a", 10)
	if len(rest) != 1 || rest[0].InboxMessageID != "om_c" {
		t.Errorf("remaining claim = %v", rest)
	}
	// Nothing left claimable.
	none, _ := s.ClaimDue("worker_a", 10)
	if len(none) != 0 {
		t.Errorf("expected no claims, got %v", none)
	}
}

func TestClaimDueRespectsNextRetryAndStaleSending(t *testing.T) {
	s, path := newStore(t)
	now := nowFloat()
	writeRaw(t, path, []string{
		`{"queue_id":"q_future","chat_id":"oc_g","kind":"reply","status":"queued","next_retry_at":` + ftoa(now+3600) + `,"created_at":1}`,
		`{"queue_id":"q_due","chat_id":"oc_g","kind":"reply","status":"queued","next_retry_at":` + ftoa(now-10) + `,"created_at":2}`,
		`{"queue_id":"q_stale","chat_id":"oc_g","kind":"reply","status":"sending","claimed_by":"dead_worker","claimed_at":` + ftoa(now-ClaimStaleAfter-5) + `,"created_at":3}`,
		`{"queue_id":"q_fresh_sending","chat_id":"oc_g","kind":"reply","status":"sending","claimed_by":"worker_b","claimed_at":` + ftoa(now-10) + `,"created_at":4}`,
		`{"queue_id":"q_sent","chat_id":"oc_g","kind":"reply","status":"sent","created_at":5}`,
	})
	claimed, err := s.ClaimDue("worker_b", 50)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, c := range claimed {
		ids[c.QueueID] = true
		if c.ClaimedBy != "worker_b" {
			t.Errorf("reclaimed record owner = %q", c.ClaimedBy)
		}
	}
	if !ids["q_due"] || !ids["q_stale"] {
		t.Errorf("claimed = %v, want q_due and q_stale", ids)
	}
	if ids["q_future"] || ids["q_fresh_sending"] || ids["q_sent"] {
		t.Errorf("claimed = %v, want future/fresh/sent untouched", ids)
	}
	// limit<=0 defaults to 50 and still respects claimability.
	again, _ := s.ClaimDue("worker_b", 0)
	if len(again) != 0 {
		t.Errorf("second claim = %v", again)
	}
}

func TestMarkSentRequiresClaimOwner(t *testing.T) {
	s, _ := newStore(t)
	qid, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply", Text: "hi"})
	// Not claimed yet: MarkSent must fail.
	if ok, _ := s.MarkSent(qid, "om_x", "worker_a"); ok {
		t.Error("MarkSent on queued record should fail")
	}
	if _, err := s.ClaimDue("worker_a", 10); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.MarkSent(qid, "om_x", "worker_b"); ok {
		t.Error("MarkSent by non-owner should fail")
	}
	got, _ := s.Get(qid)
	if got.Status != "sending" {
		t.Errorf("status = %q after failed MarkSent", got.Status)
	}
	ok, err := s.MarkSent(qid, "om_sent", "worker_a")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	got, _ = s.Get(qid)
	if got.Status != "sent" || got.SentMessageID != "om_sent" || got.ClaimedBy != "" || got.ClaimedAt != 0 || got.LastError != "" {
		t.Errorf("record after MarkSent = %+v", got)
	}
	if ok, _ := s.MarkSent(qid, "om_again", "worker_a"); ok {
		t.Error("second MarkSent should fail")
	}
	if ok, _ := s.MarkSent("q_missing", "x", "worker_a"); ok {
		t.Error("MarkSent missing id should fail")
	}
}

func TestRetryDelayTable(t *testing.T) {
	cases := map[int]float64{0: 60, 1: 60, 2: 120, 3: 240, 4: 480, 5: 960, 6: 1800, 7: 1800, 100: 1800}
	for attempts, want := range cases {
		if got := RetryDelay(attempts); got != want {
			t.Errorf("RetryDelay(%d) = %v, want %v", attempts, got, want)
		}
	}
}

func TestMarkRetryBackoffAndReclaim(t *testing.T) {
	s, path := newStore(t)
	qid, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply", Text: "hi"})
	if _, err := s.ClaimDue("worker_a", 10); err != nil {
		t.Fatal(err)
	}
	before := nowFloat()
	ok, err := s.MarkRetry(qid, "  network boom  ", "worker_a")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	got, _ := s.Get(qid)
	if got.Status != "queued" || got.Attempts != 1 || got.LastError != "network boom" || got.ClaimedBy != "" {
		t.Errorf("record after retry = %+v", got)
	}
	if got.NextRetryAt < before+59 || got.NextRetryAt > before+61 {
		t.Errorf("NextRetryAt = %v, want ~now+60 (before=%v)", got.NextRetryAt, before)
	}
	// Not claimable until due.
	if claimed, _ := s.ClaimDue("worker_a", 10); len(claimed) != 0 {
		t.Errorf("claimed before retry time: %v", claimed)
	}
	// Force due, claim, retry again: attempts=2, delay 120.
	forceDue(t, path, qid)
	claimed, _ := s.ClaimDue("worker_a", 10)
	if len(claimed) != 1 {
		t.Fatalf("reclaim after due = %v", claimed)
	}
	before = nowFloat()
	if ok, _ := s.MarkRetry(qid, "boom2", "worker_a"); !ok {
		t.Fatal("second MarkRetry failed")
	}
	got, _ = s.Get(qid)
	if got.Attempts != 2 || got.NextRetryAt < before+119 || got.NextRetryAt > before+121 {
		t.Errorf("second retry = %+v", got)
	}
	// Wrong owner cannot MarkRetry.
	forceDue(t, path, qid)
	if _, err := s.ClaimDue("worker_a", 10); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.MarkRetry(qid, "nope", "worker_b"); ok {
		t.Error("MarkRetry by non-owner should fail")
	}
}

func TestMarkRetryWithCustomDelay(t *testing.T) {
	s, _ := newStore(t)
	qid, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply"})
	if _, err := s.ClaimDue("worker_a", 10); err != nil {
		t.Fatal(err)
	}
	before := nowFloat()
	if ok, _ := s.MarkRetryWithDelay(qid, "rate limited", "worker_a", 5); !ok {
		t.Fatal("MarkRetryWithDelay failed")
	}
	got, _ := s.Get(qid)
	if got.NextRetryAt < before+4 || got.NextRetryAt > before+6 {
		t.Errorf("NextRetryAt = %v, want ~now+5", got.NextRetryAt)
	}
}

func TestMarkRetryTruncatesLongError(t *testing.T) {
	s, _ := newStore(t)
	qid, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply"})
	if _, err := s.ClaimDue("worker_a", 10); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("e", 600)
	if ok, _ := s.MarkRetry(qid, long, "worker_a"); !ok {
		t.Fatal("MarkRetry failed")
	}
	got, _ := s.Get(qid)
	if len(got.LastError) != 500 {
		t.Errorf("LastError len = %d, want 500", len(got.LastError))
	}
}

// KNOWN BUG (pinned): truncation slices bytes (errText[:500]), which splits
// multi-byte runes. JSON marshaling then replaces the broken tail with
// U+FFFD, so a 600-rune Chinese error is stored as 166 full runes + 2
// replacement runes (one per orphaned byte) instead of 500 runes (or a
// clean 166-rune prefix).
func TestMarkRetryTruncationPreservesUTF8(t *testing.T) {
	s, _ := newStore(t)
	qid, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "reply"})
	if _, err := s.ClaimDue("worker_a", 10); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.MarkRetry(qid, strings.Repeat("错", 600), "worker_a"); !ok {
		t.Fatal("MarkRetry failed")
	}
	got, _ := s.Get(qid)
	if !utf8.ValidString(got.LastError) {
		t.Fatalf("stored LastError invalid UTF-8: %q", got.LastError)
	}
	if n := utf8.RuneCountInString(got.LastError); n != 500 {
		t.Errorf("rune count = %d, want 500", n)
	}
	if strings.Contains(got.LastError, "�") {
		t.Errorf("LastError contains replacement rune: %q", got.LastError[len(got.LastError)-12:])
	}
}

func TestUnknownFieldsPreservedThroughClaimAndMark(t *testing.T) {
	s, path := newStore(t)
	writeRaw(t, path, []string{
		`{"queue_id":"q_x","chat_id":"oc_g","inbox_message_id":"om_1","kind":"reply","text":"hi","status":"queued","created_at":1,"python_legacy":{"a":1},"trace_id":"t-1"}`,
	})
	claimed, err := s.ClaimDue("worker_a", 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	if string(claimed[0].Extra["trace_id"]) != `"t-1"` {
		t.Errorf("Extra = %v", claimed[0].Extra)
	}
	assertExtras := func(stage string) {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(readRaw(t, path))), &m); err != nil {
			t.Fatal(err)
		}
		legacy, _ := m["python_legacy"].(map[string]any)
		if legacy == nil || legacy["a"] != float64(1) || m["trace_id"] != "t-1" {
			t.Errorf("%s: unknown fields lost: %v", stage, m)
		}
	}
	assertExtras("after claim")
	if ok, _ := s.MarkSent("q_x", "om_sent", "worker_a"); !ok {
		t.Fatal("MarkSent failed")
	}
	assertExtras("after mark_sent")
}

func TestBadLinePreserved(t *testing.T) {
	s, path := newStore(t)
	bad := `{"queue_id":"q_broken","status":`
	writeRaw(t, path, []string{
		bad,
		`{"queue_id":"q_ok","chat_id":"oc_g","kind":"reply","status":"queued","created_at":1}`,
	})
	claimed, err := s.ClaimDue("worker_a", 10)
	if err != nil || len(claimed) != 1 || claimed[0].QueueID != "q_ok" {
		t.Fatalf("claimed=%v err=%v", claimed, err)
	}
	if ok, _ := s.MarkSent("q_ok", "om_s", "worker_a"); !ok {
		t.Fatal("MarkSent failed")
	}
	if raw := readRaw(t, path); !strings.Contains(raw, bad) {
		t.Errorf("bad line not preserved:\n%s", raw)
	}
}

func TestGetByInboxReturnsLastMatch(t *testing.T) {
	s, _ := newStore(t)
	if _, _, err := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "progress", Text: "p1"}); err != nil {
		t.Fatal(err)
	}
	q2, _, _ := s.Enqueue(&Record{ChatID: "oc_g", InboxMessageID: "om_1", Kind: "progress", Text: "p2"})
	got, ok := s.GetByInbox("om_1", "progress")
	if !ok || got.QueueID != q2 {
		t.Errorf("GetByInbox = %+v ok=%v, want last progress record", got, ok)
	}
	if _, ok := s.GetByInbox("om_1", "reply"); ok {
		t.Error("no reply record exists")
	}
	if _, ok := s.GetByInbox("om_missing", "progress"); ok {
		t.Error("missing inbox id should not match")
	}
}

func TestRecordMarshalRoundTripExtra(t *testing.T) {
	var r Record
	data := []byte(`{"queue_id":"q_rt","status":"queued","future":"v","card":{"schema":"2.0"}}`)
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if string(r.Card) != `{"schema":"2.0"}` {
		t.Errorf("Card = %s", r.Card)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if back["future"] != "v" {
		t.Errorf("future lost: %s", out)
	}
	r.Extra["status"] = json.RawMessage(`"bogus"`)
	out2, _ := json.Marshal(r)
	var back2 map[string]any
	_ = json.Unmarshal(out2, &back2)
	if back2["status"] != "queued" {
		t.Errorf("status = %v, want struct value to win", back2["status"])
	}
}

func ftoa(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func TestClaimDueReclaimsForeignSendingImmediately(t *testing.T) {
	s, _ := newStore(t)
	qid, _, err := s.Enqueue(&Record{ChatID: "oc_x", Kind: "reply", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.ClaimDue("sender-111", 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: %v %d", err, len(first))
	}
	second, err := s.ClaimDue("sender-222", 10)
	if err != nil || len(second) != 1 || second[0].QueueID != qid || second[0].ClaimedBy != "sender-222" {
		t.Fatalf("foreign reclaim: %v %+v", err, second)
	}
	third, err := s.ClaimDue("sender-222", 10)
	if err != nil || len(third) != 0 {
		t.Fatalf("self reclaim should be empty: %v %d", err, len(third))
	}
}
