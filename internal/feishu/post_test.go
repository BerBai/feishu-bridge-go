package feishu

import (
	"strings"
	"testing"
)

func TestBuildPostGolden(t *testing.T) {
	post, err := BuildPost("标题", "## 小节\n\n- 一\n- 二", nil)
	if err != nil {
		t.Fatal(err)
	}
	zh := post["zh_cn"].(map[string]any)
	if zh["title"] != "标题" {
		t.Errorf("title = %v", zh["title"])
	}
	content := zh["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content rows = %d, want 1", len(content))
	}
	el := content[0].([]any)[0].(map[string]any)
	if el["tag"] != "md" || el["text"] != "## 小节\n\n- 一\n- 二" {
		t.Errorf("md element = %v", el)
	}
	// 读回：md 标签原样保留 Markdown。
	if got := PostToText(post); got != "标题\n## 小节\n\n- 一\n- 二" {
		t.Errorf("PostToText round trip = %q", got)
	}
}

func TestBuildPostMentionsDedup(t *testing.T) {
	post, err := BuildPost("", "正文", []MentionSpec{
		{OpenID: "ou_a", Name: "阿恬"},
		{OpenID: "ou_a", Name: "阿恬"},
		{OpenID: "ou_b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	content := post["zh_cn"].(map[string]any)["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content rows = %d, want at row + md row", len(content))
	}
	ats := content[0].([]any)
	if len(ats) != 2 {
		t.Fatalf("at elements = %d, want 2 (deduped)", len(ats))
	}
	if ats[0].(map[string]any)["user_name"] != "阿恬" {
		t.Errorf("at[0] = %v", ats[0])
	}
	if _, ok := ats[1].(map[string]any)["user_name"]; ok {
		t.Errorf("at[1] should omit empty user_name: %v", ats[1])
	}
}

func TestBuildPostEmptyAndOversize(t *testing.T) {
	if _, err := BuildPost("标题", "  \n", nil); err == nil {
		t.Error("empty markdown should error")
	}
	if _, err := BuildPost("", strings.Repeat("x", 29*1024), nil); err == nil || !strings.Contains(err.Error(), "超过") {
		t.Errorf("oversize err = %v", err)
	}
}

func TestPostToTextCodeBlockAndHr(t *testing.T) {
	post := parseJSON(t, `{"zh_cn":{"content":[
		[{"tag":"code_block","language":"GO","text":"fmt.Println(1)"}],
		[{"tag":"hr"}],
		[{"tag":"md","text":"**粗**"}]
	]}}`)
	want := "```go\nfmt.Println(1)\n```\n---\n**粗**"
	if got := PostToText(post); got != want {
		t.Errorf("PostToText = %q, want %q", got, want)
	}
}

func TestPostFallbackText(t *testing.T) {
	got := PostFallbackText("题", "正文", []MentionSpec{{OpenID: "ou_a", Name: "阿恬"}})
	if got != "题\n<at user_id=\"ou_a\">阿恬</at> 正文" {
		t.Errorf("fallback = %q", got)
	}
}
