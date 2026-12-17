package jsonl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppendAndReadLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	s := New(path)
	if err := s.Append(map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(map[string]any{"b": "<tag>&"}); err != nil {
		t.Fatal(err)
	}
	lines, err := s.ReadLines()
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("lines = %v", lines)
	}
	// Marshal must not HTML-escape: Feishu text often contains < > &.
	if !strings.Contains(lines[1], "<tag>&") {
		t.Errorf("line HTML-escaped: %s", lines[1])
	}
}

func TestReadLinesSkipsBlankAndStripsCR(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(path, []byte("{\"a\":1}\r\n\n   \n{\"b\":2}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := New(path).ReadLines()
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || strings.HasSuffix(lines[0], "\r") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestRewritePreservesMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	bad := `{"broken": [1,2`
	if err := os.WriteFile(path, []byte("{\"a\":1}\n"+bad+"\n{\"b\":2}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	changed, err := s.Rewrite(func(lines []string) ([]string, bool, error) {
		out := append([]string(nil), lines...)
		out[0] = `{"a":99}`
		return out, true, nil
	})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), bad) {
		t.Errorf("malformed line not preserved byte-for-byte:\n%s", raw)
	}
	if !strings.Contains(string(raw), `{"a":99}`) {
		t.Errorf("rewrite missing:\n%s", raw)
	}
}

func TestRewriteNoChangeLeavesFileUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	orig := "{\"a\":1}\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := New(path).Rewrite(func(lines []string) ([]string, bool, error) {
		return lines, false, nil
	})
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != orig {
		t.Errorf("file modified despite changed=false: %q", raw)
	}
}

func TestDecodeLine(t *testing.T) {
	var v struct {
		A int `json:"a"`
	}
	if !DecodeLine(`{"a":3}`, &v) || v.A != 3 {
		t.Error("valid line should decode")
	}
	if DecodeLine(`{"a":`, &v) {
		t.Error("truncated line should not decode")
	}
	if DecodeLine(`not json`, &v) {
		t.Error("non-JSON should not decode")
	}
}
