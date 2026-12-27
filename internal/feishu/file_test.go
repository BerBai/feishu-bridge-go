package feishu

import "testing"

func TestFeishuFileType(t *testing.T) {
	cases := map[string]string{
		"a.pdf":        "pdf",
		"a.DOCX":       "doc",
		"a.xlsx":       "xls",
		"a.ppt":        "ppt",
		"a.mp4":        "mp4",
		"a.opus":       "opus",
		"export.zip":   "stream",
		"export.tar":   "stream",
		"trades.jsonl": "stream",
		"noext":        "stream",
	}
	for path, want := range cases {
		if got := feishuFileType(path); got != want {
			t.Errorf("feishuFileType(%q) = %q, want %q", path, got, want)
		}
	}
}
