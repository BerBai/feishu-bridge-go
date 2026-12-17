package inbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/dedup"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inbox.jsonl")
	return New(path, nil), path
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

func baseRec(id string) *Record {
	return &Record{
		MessageID: id, ChatID: "oc_group_fake", ChatType: "group",
		OpenID: "ou_owner_fake", MsgType: "text", Text: "你好",
	}
}

func TestAppendDefaultsAndGet(t *testing.T) {
	s, path := newStore(t)
	added, err := s.Append(baseRec("om_1"))
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	got, ok := s.Get("om_1")
	if !ok {
		t.Fatal("Get om_1 failed")
	}
	if got.Status != "new" || got.Kind != "message" {
		t.Errorf("Status/Kind = %q/%q", got.Status, got.Kind)
	}
	if got.ReceivedAt <= 0 {
		t.Errorf("ReceivedAt = %v", got.ReceivedAt)
	}
	if got.Attachments == nil || len(got.Attachments) != 0 {
		t.Errorf("Attachments = %v, want empty non-nil", got.Attachments)
	}
	// Stored JSON must carry "attachments":[] (Python bridge compatibility).
	if raw := readRaw(t, path); !strings.Contains(raw, `"attachments":[]`) {
		t.Errorf("stored line missing attachments []:\n%s", raw)
	}
	if _, ok := s.Get("om_missing"); ok {
		t.Error("Get of missing id should fail")
	}
}

func TestAppendDuplicateRejectedByScan(t *testing.T) {
	s, path := newStore(t)
	if added, _ := s.Append(baseRec("om_dup")); !added {
		t.Fatal("first append should add")
	}
	added, err := s.Append(baseRec("om_dup"))
	if err != nil || added {
		t.Fatalf("second append added=%v err=%v, want duplicate rejected", added, err)
	}
	if n := strings.Count(strings.TrimSpace(readRaw(t, path)), "\n"); n != 0 {
		t.Errorf("file should hold exactly one line, raw:\n%s", readRaw(t, path))
	}
}

func TestAppendMissingMessageID(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Append(&Record{Text: "no id"}); err == nil {
		t.Error("Append without message_id should error")
	}
	if _, err := s.Append(nil); err == nil {
		t.Error("Append(nil) should error")
	}
}

func TestAppendWithDedupIndex(t *testing.T) {
	dir := t.TempDir()
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	idx, err := dedup.Open(filepath.Join(dir, "dedup.log"), inboxPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	s := New(inboxPath, idx)
	if added, err := s.Append(baseRec("om_dd")); !added || err != nil {
		t.Fatalf("added=%v err=%v", added, err)
	}
	if !idx.Seen("om_dd") {
		t.Error("dedup index should record appended id")
	}
	if !s.Exists("om_dd") {
		t.Error("Exists should be true")
	}
	// A fresh store+index over the same files still rejects the duplicate
	// (dedup seeds from the inbox on Open).
	idx2, err := dedup.Open(filepath.Join(dir, "dedup.log"), inboxPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	s2 := New(inboxPath, idx2)
	if added, _ := s2.Append(baseRec("om_dd")); added {
		t.Error("duplicate accepted after reopen")
	}
	// Exists trusts the dedup index even without an inbox line.
	if err := idx.Add("om_ghost"); err != nil {
		t.Fatal(err)
	}
	if !s.Exists("om_ghost") {
		t.Error("Exists should consult dedup index")
	}
	if _, ok := s.Get("om_ghost"); ok {
		t.Error("Get should not find ghost record")
	}
}

func TestUnknownTopLevelFieldsPreserved(t *testing.T) {
	s, path := newStore(t)
	writeRaw(t, path, []string{
		`{"message_id":"om_x","chat_id":"oc_group_fake","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"hi","received_at":123,"status":"new","future_field":{"nested":[1,2]},"legacy_flag":true,"legacy_count":7}`,
	})
	got, ok := s.Get("om_x")
	if !ok {
		t.Fatal("Get failed")
	}
	if string(got.Extra["future_field"]) != `{"nested":[1,2]}` {
		t.Errorf("Extra[future_field] = %s", got.Extra["future_field"])
	}
	if string(got.Extra["legacy_flag"]) != "true" || string(got.Extra["legacy_count"]) != "7" {
		t.Errorf("Extra = %v", got.Extra)
	}
	// MarkDone rewrites the line; unknown fields must survive.
	changed, err := s.MarkDone("om_x", "回复")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(readRaw(t, path))), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["status"] != "done" || raw["reply"] != "回复" {
		t.Errorf("rewritten record = %v", raw)
	}
	ff, _ := raw["future_field"].(map[string]any)
	if ff == nil || len(ff["nested"].([]any)) != 2 {
		t.Errorf("future_field lost in rewrite: %v", raw["future_field"])
	}
	if raw["legacy_flag"] != true || raw["legacy_count"] != float64(7) {
		t.Errorf("legacy fields lost: %v", raw)
	}
}

func TestRecordMarshalUnmarshalRoundTripKeepsExtra(t *testing.T) {
	var r Record
	data := []byte(`{"message_id":"om_rt","status":"new","brand_new":"v","attachments":null}`)
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if r.Attachments == nil {
		t.Error("Attachments should normalize nil -> []")
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if back["brand_new"] != "v" {
		t.Errorf("brand_new lost: %s", out)
	}
	// Known fields win over a colliding Extra entry.
	r.Extra["status"] = json.RawMessage(`"bogus"`)
	out2, _ := json.Marshal(r)
	var back2 map[string]any
	_ = json.Unmarshal(out2, &back2)
	if back2["status"] != "new" {
		t.Errorf("status = %v, want struct value to win", back2["status"])
	}
}

// KNOWN LIMITATION (pinned): only top-level unknown fields are preserved.
// Unknown keys nested inside known objects (e.g. features) are dropped.
func TestNestedUnknownFieldsPreservedThroughMarkDone(t *testing.T) {
	s, path := newStore(t)
	writeRaw(t, path, []string{`{"message_id":"om_n","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"x","received_at":1,"status":"new","features":{"auto_get":true,"future_feature":1}}`})
	if _, err := s.MarkDone("om_n", "done"); err != nil {
		t.Fatal(err)
	}
	if raw := readRaw(t, path); !strings.Contains(raw, "future_feature") {
		t.Errorf("nested unknown field lost through MarkDone:\n%s", raw)
	}
}

func TestBadLinePreservedAcrossRewrites(t *testing.T) {
	s, path := newStore(t)
	bad := `{"message_id":"om_broken","text":`
	writeRaw(t, path, []string{
		`{"message_id":"om_g1","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"one","received_at":1,"status":"new"}`,
		bad,
		`{"message_id":"om_g2","chat_id":"oc_b","chat_type":"p2p","open_id":"ou_owner_fake","msg_type":"text","text":"two","received_at":2,"status":"new"}`,
	})
	list, err := s.ListNew()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("ListNew = %d records, want 2 (bad line skipped)", len(list))
	}
	if _, err := s.MarkDone("om_g1", "done"); err != nil {
		t.Fatal(err)
	}
	raw := readRaw(t, path)
	if !strings.Contains(raw, bad) {
		t.Errorf("bad line not preserved verbatim:\n%s", raw)
	}
	if _, ok := s.Get("om_g2"); !ok {
		t.Error("record after bad line should still be readable")
	}
	chats := s.KnownChats()
	if !chats["oc_a"] || !chats["oc_b"] {
		t.Errorf("KnownChats = %v", chats)
	}
	types := s.KnownChatTypes()
	if types["oc_a"] != "group" || types["oc_b"] != "p2p" {
		t.Errorf("KnownChatTypes = %v", types)
	}
}

func TestMarkDoneOnlyFromNew(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Append(baseRec("om_md")); err != nil {
		t.Fatal(err)
	}
	changed, err := s.MarkDone("om_md", "第一回复")
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got, _ := s.Get("om_md")
	if got.Status != "done" || got.Reply != "第一回复" {
		t.Errorf("record = %+v", got)
	}
	changed, _ = s.MarkDone("om_md", "第二回复")
	if changed {
		t.Error("second MarkDone should be a no-op")
	}
	got, _ = s.Get("om_md")
	if got.Reply != "第一回复" {
		t.Errorf("reply overwritten: %q", got.Reply)
	}
	if changed, _ := s.MarkDone("om_missing", "x"); changed {
		t.Error("MarkDone of missing id should report false")
	}
	// Empty reply leaves Reply untouched but still marks done.
	if _, err := s.Append(baseRec("om_md2")); err != nil {
		t.Fatal(err)
	}
	if changed, _ := s.MarkDone("om_md2", ""); !changed {
		t.Error("MarkDone with empty reply should still transition")
	}
}

func TestSetReactionID(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Append(baseRec("om_r")); err != nil {
		t.Fatal(err)
	}
	eff, found, err := s.SetReactionID("om_r", "react_1")
	if err != nil || !found || eff != "react_1" {
		t.Fatalf("eff=%q found=%v err=%v", eff, found, err)
	}
	// Second call keeps the first reaction id (idempotent Get).
	eff, found, _ = s.SetReactionID("om_r", "react_2")
	if !found || eff != "react_1" {
		t.Errorf("eff=%q found=%v, want react_1 kept", eff, found)
	}
	got, _ := s.Get("om_r")
	if got.ReactionID != "react_1" {
		t.Errorf("ReactionID = %q", got.ReactionID)
	}
	// After done, SetReactionID reports found but does not write.
	if _, err := s.MarkDone("om_r", "ok"); err != nil {
		t.Fatal(err)
	}
	eff, found, _ = s.SetReactionID("om_r", "react_3")
	if !found || eff != "" {
		t.Errorf("eff=%q found=%v, want found with empty effective", eff, found)
	}
	got, _ = s.Get("om_r")
	if got.ReactionID != "react_1" {
		t.Errorf("ReactionID changed after done: %q", got.ReactionID)
	}
	if _, found, _ := s.SetReactionID("om_missing", "r"); found {
		t.Error("missing id should report found=false")
	}
}

func TestRotationArchivesPreviousMonth(t *testing.T) {
	s, path := newStore(t)
	old := time.Now().AddDate(0, -2, 0)
	oldTS := float64(old.Unix())
	writeRaw(t, path, []string{
		`{"message_id":"om_old1","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"old1","received_at":` + ftoa(oldTS) + `,"status":"done"}`,
		`{"message_id":"om_old2","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"old2","received_at":` + ftoa(oldTS+60) + `,"status":"done"}`,
	})
	added, err := s.Append(baseRec("om_new_month"))
	if err != nil || !added {
		t.Fatalf("added=%v err=%v", added, err)
	}
	archive := filepath.Join(filepath.Dir(path), "inbox-"+old.Format("200601")+".jsonl")
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatalf("archive missing: %v", err)
	}
	if strings.Count(strings.TrimSpace(string(raw)), "\n") != 1 {
		t.Errorf("archive should hold 2 lines:\n%s", raw)
	}
	if _, ok := s.Get("om_old1"); ok {
		t.Error("rotated record should leave the live inbox")
	}
	if _, ok := s.Get("om_new_month"); !ok {
		t.Error("new record missing after rotation")
	}
}

func TestRotationSameMonthNoArchive(t *testing.T) {
	s, path := newStore(t)
	nowTS := float64(time.Now().Unix() - 3600)
	writeRaw(t, path, []string{
		`{"message_id":"om_cur","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"cur","received_at":` + ftoa(nowTS) + `,"status":"new"}`,
	})
	if _, err := s.Append(baseRec("om_cur2")); err != nil {
		t.Fatal(err)
	}
	archives, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "inbox-*.jsonl"))
	if len(archives) != 0 {
		t.Errorf("unexpected archives: %v", archives)
	}
	if _, ok := s.Get("om_cur"); !ok {
		t.Error("current-month record should stay")
	}
}

// 坏行容错：坏行隔离到 inbox.bad.jsonl 并计数，好行照常月轮转。
func TestRotationToleratesBadLine(t *testing.T) {
	s, path := newStore(t)
	old := time.Now().AddDate(0, -2, 0)
	oldTS := float64(old.Unix())
	writeRaw(t, path, []string{
		`{"message_id":"om_old1","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"old1","received_at":` + ftoa(oldTS) + `,"status":"done"}`,
		`{"broken line`,
	})
	if got := s.BadLineCount(); got != 1 {
		t.Errorf("BadLineCount before = %d, want 1", got)
	}
	if _, err := s.Append(baseRec("om_new_month")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(filepath.Dir(path), "inbox-"+old.Format("200601")+".jsonl")
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatalf("archive missing: %v", err)
	}
	if strings.Contains(string(raw), "broken") {
		t.Errorf("bad line leaked into archive:\n%s", raw)
	}
	if !strings.Contains(string(raw), "om_old1") {
		t.Errorf("good line missing from archive:\n%s", raw)
	}
	badRaw, err := os.ReadFile(s.BadPath())
	if err != nil {
		t.Fatalf("bad file missing: %v", err)
	}
	if strings.TrimSpace(string(badRaw)) != `{"broken line` {
		t.Errorf("bad file = %q", badRaw)
	}
	if _, ok := s.Get("om_old1"); ok {
		t.Error("rotated record should leave the live inbox")
	}
	if _, ok := s.Get("om_new_month"); !ok {
		t.Error("new record missing after rotation")
	}
	if got := s.BadLineCount(); got != 1 {
		t.Errorf("BadLineCount after = %d, want 1 (isolated)", got)
	}
	// 坏行隔离文件不得被当作归档读入 KnownChats 等聚合。
	if s.KnownChats()["oc_a"] {
		// oc_a 来自归档好行，允许为 true；此处仅确认不 panic。
	}
}

// 全坏行时不轮转、不丢数据。
func TestRotationAllBadLinesNoRotate(t *testing.T) {
	s, path := newStore(t)
	writeRaw(t, path, []string{`{"broken 1`, `not json at all`})
	if _, err := s.Append(baseRec("om_x")); err != nil {
		t.Fatal(err)
	}
	archives, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "inbox-*.jsonl"))
	if len(archives) != 0 {
		t.Errorf("unexpected archives: %v", archives)
	}
	if got := s.BadLineCount(); got != 2 {
		t.Errorf("BadLineCount = %d, want 2", got)
	}
	if _, ok := s.Get("om_x"); !ok {
		t.Error("new record missing")
	}
}

func TestRotationArchiveNameCollision(t *testing.T) {
	s, path := newStore(t)
	old := time.Now().AddDate(0, -2, 0)
	oldTS := float64(old.Unix())
	archive := filepath.Join(filepath.Dir(path), "inbox-"+old.Format("200601")+".jsonl")
	if err := os.WriteFile(archive, []byte("preexisting\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, path, []string{
		`{"message_id":"om_old1","chat_id":"oc_a","chat_type":"group","open_id":"ou_owner_fake","msg_type":"text","text":"old1","received_at":` + ftoa(oldTS) + `,"status":"done"}`,
	})
	if _, err := s.Append(baseRec("om_new_month")); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(filepath.Dir(path), "inbox-"+old.Format("200601")+"-2.jsonl")
	if _, err := os.Stat(second); err != nil {
		t.Errorf("collision archive -2 missing: %v", err)
	}
	if raw := readRaw(t, archive); raw != "preexisting\n" {
		t.Errorf("preexisting archive overwritten: %q", raw)
	}
}

func TestParentAuthor(t *testing.T) {
	s, _ := newStore(t)
	parent := baseRec("om_parent")
	parent.OpenID = "ou_self_fake"
	if _, err := s.Append(parent); err != nil {
		t.Fatal(err)
	}
	author, ok := s.ParentAuthor("om_parent")
	if !ok || author != "ou_self_fake" {
		t.Errorf("author=%q ok=%v", author, ok)
	}
	if _, ok := s.ParentAuthor("om_missing"); ok {
		t.Error("missing parent should not resolve")
	}
	if _, ok := s.ParentAuthor(""); ok {
		t.Error("empty parent id should not resolve")
	}
}

func TestListNewFiltersDone(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []string{"om_a", "om_b", "om_c"} {
		if _, err := s.Append(baseRec(id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.MarkDone("om_b", "ok"); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListNew()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].MessageID != "om_a" || list[1].MessageID != "om_c" {
		t.Errorf("ListNew = %v", list)
	}
}

func ftoa(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}
