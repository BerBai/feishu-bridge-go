package feishu

import "testing"

func TestParseMention(t *testing.T) {
	m, err := ParseMention("ou_abc:小二")
	if err != nil || m.OpenID != "ou_abc" || m.Name != "小二" {
		t.Errorf("ParseMention = %+v, %v", m, err)
	}
	m, err = ParseMention("ou_abc")
	if err != nil || m.OpenID != "ou_abc" || m.Name != "" {
		t.Errorf("no-name = %+v, %v", m, err)
	}
	for _, bad := range []string{"", ":小二", `ou"bad:小二`, "ou bad:小二"} {
		if _, err := ParseMention(bad); err == nil {
			t.Errorf("ParseMention(%q) 应报错", bad)
		}
	}
}

func TestApplyMentions(t *testing.T) {
	one := []MentionSpec{{OpenID: "ou_1", Name: "小二"}}
	if got := ApplyMentions("看一下", one); got != `<at user_id="ou_1">小二</at> 看一下` {
		t.Errorf("basic = %q", got)
	}
	two := []MentionSpec{{OpenID: "ou_1", Name: "小二"}, {OpenID: "ou_2", Name: "阿恬"}}
	if got := ApplyMentions("集合", two); got != `<at user_id="ou_1">小二</at> <at user_id="ou_2">阿恬</at> 集合` {
		t.Errorf("two = %q", got)
	}
	// 正文已有同 user_id 的 <at> 标签：不重复拼。
	existing := `<at user_id="ou_1">小二</at> 已在正文`
	if got := ApplyMentions(existing, one); got != existing {
		t.Errorf("existing dup = %q", got)
	}
	// 已有标签只挡同 id，其他照拼。
	if got := ApplyMentions(existing, two); got != `<at user_id="ou_2">阿恬</at> `+existing {
		t.Errorf("partial dup = %q", got)
	}
	// 重复 --mention 去重。
	dup := []MentionSpec{{OpenID: "ou_1", Name: "小二"}, {OpenID: "ou_1", Name: "小二"}}
	if got := ApplyMentions("hi", dup); got != `<at user_id="ou_1">小二</at> hi` {
		t.Errorf("dup spec = %q", got)
	}
	// 空正文只出标签；无 mention 原样返回。
	if got := ApplyMentions("", one); got != `<at user_id="ou_1">小二</at>` {
		t.Errorf("empty text = %q", got)
	}
	if got := ApplyMentions("纯文本 @小二", nil); got != "纯文本 @小二" {
		t.Errorf("no mentions = %q", got)
	}
	// 显示名中的尖括号被剥除，不破坏标签。
	if got := ApplyMentions("x", []MentionSpec{{OpenID: "ou_9", Name: "<b>名</b>"}}); got != `<at user_id="ou_9">b名/b</at> x` {
		t.Errorf("escape = %q", got)
	}
}
