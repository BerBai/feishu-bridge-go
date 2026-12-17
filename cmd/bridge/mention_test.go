package main

import (
	"strings"
	"testing"

	"github.com/BerBai/feishu-bridge-go/internal/feishu"
)

func TestApplyCardMentions(t *testing.T) {
	card, err := feishu.BuildCard(feishu.CardOptions{Title: "标题", Markdown: "正文"})
	if err != nil {
		t.Fatal(err)
	}
	specs := []feishu.MentionSpec{{OpenID: "ou_1", Name: "小二"}}
	fb := applyCardMentions(card, "正文", specs)
	if fb != `<at user_id="ou_1">小二</at> 正文` {
		t.Errorf("fallback = %q", fb)
	}
	body := card["body"].(map[string]any)
	elements := body["elements"].([]any)
	first := elements[0].(map[string]any)
	if first["tag"] != "markdown" || !strings.Contains(first["content"].(string), `<at user_id="ou_1">小二</at>`) {
		t.Errorf("first element = %v", first)
	}
	// 无 mention 时原样返回且不改卡片。
	card2, _ := feishu.BuildCard(feishu.CardOptions{Title: "t", Markdown: "m"})
	before := len(card2["body"].(map[string]any)["elements"].([]any))
	if got := applyCardMentions(card2, "m", nil); got != "m" {
		t.Errorf("no-spec fallback = %q", got)
	}
	if after := len(card2["body"].(map[string]any)["elements"].([]any)); after != before {
		t.Errorf("elements changed without specs: %d -> %d", before, after)
	}
}
