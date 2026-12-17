package dedup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func nowF() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func writeLines(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := ""
	if len(lines) > 0 {
		body = strings.Join(lines, "\n") + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readEntries(t *testing.T, path string) []entry {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []entry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("dedup file line not valid JSON: %q (%v)", line, err)
		}
		out = append(out, e)
	}
	return out
}

func entryLine(id string, ts float64) string {
	b, _ := json.Marshal(entry{MessageID: id, TS: ts})
	return string(b)
}

func TestOpenSeedsFromInboxWithinWindow(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	now := nowF()
	writeLines(t, inboxPath, []string{
		fmt.Sprintf(`{"message_id":"om_recent","received_at":%f}`, now-3600),
		fmt.Sprintf(`{"message_id":"om_old","received_at":%f}`, now-25*3600),
		`{"message_id":"om_no_ts"}`,
		`not json at all`,
		fmt.Sprintf(`{"message_id":"om_edge_in","received_at":%f}`, now-23*3600),
	})
	idx, err := Open(dedupPath, inboxPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_recent") {
		t.Error("om_recent should be seeded from inbox")
	}
	if !idx.Seen("om_edge_in") {
		t.Error("om_edge_in (23h old) should be inside 24h window")
	}
	if idx.Seen("om_old") {
		t.Error("om_old (25h old) should be outside 24h window")
	}
	if idx.Seen("om_no_ts") {
		t.Error("record without received_at must not be seeded")
	}
	if idx.Seen("") {
		t.Error("empty id must never be seen")
	}
	// Open compacts: the dedup file now holds exactly the in-window seeds.
	entries := readEntries(t, dedupPath)
	if len(entries) != 2 {
		t.Fatalf("dedup file entries = %+v, want 2 seeds", entries)
	}
}

func TestOpenLoadsDedupLogDropsExpiredAndBadLines(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	now := nowF()
	writeLines(t, dedupPath, []string{
		entryLine("om_fresh", now-3600),
		entryLine("om_expired", now-30*3600),
		`{"message_id": broken`,
		entryLine("om_fresh", now-1800), // duplicate id, later ts wins in map
		`{"message_id":"","ts":123}`,
	})
	idx, err := Open(dedupPath, inboxPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_fresh") {
		t.Error("om_fresh should be seen")
	}
	if idx.Seen("om_expired") {
		t.Error("om_expired should be dropped")
	}
	entries := readEntries(t, dedupPath)
	if len(entries) != 1 || entries[0].MessageID != "om_fresh" {
		t.Fatalf("compacted entries = %+v, want single om_fresh", entries)
	}
}

func TestAddSeenAndPersistenceAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	idx, err := Open(dedupPath, inboxPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Seen("om_a") {
		t.Fatal("om_a seen before Add")
	}
	if err := idx.Add("om_a"); err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_a") {
		t.Fatal("om_a not seen after Add")
	}
	// Duplicate Add is a no-op: still one line.
	if err := idx.Add("om_a"); err != nil {
		t.Fatal(err)
	}
	if got := readEntries(t, dedupPath); len(got) != 1 {
		t.Fatalf("entries after duplicate Add = %+v", got)
	}
	// Empty Add is a no-op.
	if err := idx.Add(""); err != nil {
		t.Fatal(err)
	}
	if got := readEntries(t, dedupPath); len(got) != 1 {
		t.Fatalf("entries after empty Add = %+v", got)
	}
	// Reopen: state survives via the file.
	idx2, err := Open(dedupPath, inboxPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !idx2.Seen("om_a") {
		t.Error("om_a not seen after reopen")
	}
}

func TestSeenExpiresAfterWindow(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	// Seed an entry 1.5s old with a 2s window: kept at Open, expires shortly.
	writeLines(t, dedupPath, []string{entryLine("om_short", nowF()-1.5)})
	idx, err := Open(dedupPath, inboxPath, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_short") {
		t.Fatal("om_short should be seen inside window")
	}
	time.Sleep(700 * time.Millisecond)
	if idx.Seen("om_short") {
		t.Error("om_short should expire once past the window")
	}
}

// KNOWN BUG (pinned): Add() checks map presence without checking expiry, so
// re-adding an id whose entry has expired (but was never Seen/Compacted
// since) is a silent no-op; the next Seen then reports false even though
// Add was just called. The inbox.Append flow masks this because it calls
// Seen (which deletes the stale entry) before Add.
func TestAddAfterExpiryRefreshes(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	writeLines(t, dedupPath, []string{entryLine("om_stale", nowF()-1.5)})
	idx, err := Open(dedupPath, inboxPath, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond) // entry now expired, still in map
	if err := idx.Add("om_stale"); err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_stale") {
		t.Error("Seen false after Add refreshed expired entry")
	}
}

func TestOpenZeroWindowDefaultsTo24h(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	now := nowF()
	writeLines(t, dedupPath, []string{
		entryLine("om_23h", now-23*3600),
		entryLine("om_25h", now-25*3600),
	})
	idx, err := Open(dedupPath, inboxPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_23h") || idx.Seen("om_25h") {
		t.Error("zero window should behave as 24h")
	}
}

func TestCompactRewritesOnlyInWindowEntries(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	inboxPath := filepath.Join(dir, "inbox.jsonl")
	idx, err := Open(dedupPath, inboxPath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"om_1", "om_2", "om_3"} {
		if err := idx.Add(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := idx.Compact(); err != nil {
		t.Fatal(err)
	}
	entries := readEntries(t, dedupPath)
	if len(entries) != 3 {
		t.Fatalf("entries = %+v", entries)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.MessageID] = true
		if e.TS <= 0 {
			t.Errorf("entry %+v has no ts", e)
		}
	}
	for _, id := range []string{"om_1", "om_2", "om_3"} {
		if !seen[id] {
			t.Errorf("%s missing after Compact", id)
		}
	}
	// Compact is idempotent.
	if err := idx.Compact(); err != nil {
		t.Fatal(err)
	}
	if got := readEntries(t, dedupPath); len(got) != 3 {
		t.Fatalf("entries after second Compact = %+v", got)
	}
}

func TestOpenCreatesParentDirs(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "a", "b", "dedup.log")
	inboxPath := filepath.Join(dir, "a", "b", "inbox.jsonl")
	idx, err := Open(dedupPath, inboxPath, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("om_nested"); err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_nested") {
		t.Error("om_nested not seen")
	}
}

func TestNormalizeIDTrimsWhitespace(t *testing.T) {
	if got := NormalizeID("  om_x \t\n"); got != "om_x" {
		t.Errorf("NormalizeID = %q", got)
	}
	if got := NormalizeID("om_x"); got != "om_x" {
		t.Errorf("NormalizeID = %q", got)
	}
}

// KNOWN LIMITATION (pinned): Index.Add/Seen do not apply NormalizeID
// internally, and NormalizeID has no callers in the codebase, so ids with
// surrounding whitespace would not dedupe against their trimmed form.
func TestIndexNormalizesIDs(t *testing.T) {
	dir := t.TempDir()
	idx, err := Open(filepath.Join(dir, "dedup.log"), filepath.Join(dir, "inbox.jsonl"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(" om_spaced "); err != nil {
		t.Fatal(err)
	}
	if !idx.Seen("om_spaced") {
		t.Error("Seen(trimmed) should be true after normalization")
	}
	if !idx.Seen(" om_spaced ") {
		t.Error("Seen(untrimmed) should be true")
	}
}

func TestConcurrentAdds(t *testing.T) {
	dir := t.TempDir()
	dedupPath := filepath.Join(dir, "dedup.log")
	idx, err := Open(dedupPath, filepath.Join(dir, "inbox.jsonl"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = idx.Add("om_same")
		}()
	}
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = idx.Add(fmt.Sprintf("om_%d", n))
		}(i)
	}
	wg.Wait()
	entries := readEntries(t, dedupPath)
	if len(entries) != 31 {
		t.Fatalf("entries = %d, want 31 (1 shared + 30 distinct)", len(entries))
	}
	count := 0
	for _, e := range entries {
		if e.MessageID == "om_same" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("om_same written %d times, want 1", count)
	}
}
