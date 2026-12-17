package feishu

import (
	"fmt"
	"strings"
)

// MentionSpec 一次真 @ 目标（open_id + 显示名）。
type MentionSpec struct {
	OpenID string
	Name   string
}

// ParseMention 解析 --mention 参数：<open_id>:<显示名>（显示名可省）。
func ParseMention(spec string) (MentionSpec, error) {
	spec = strings.TrimSpace(spec)
	id, name, _ := strings.Cut(spec, ":")
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if id == "" {
		return MentionSpec{}, fmt.Errorf("--mention 缺少 open_id: %q", spec)
	}
	if strings.ContainsAny(id, " \t\"'<>") {
		return MentionSpec{}, fmt.Errorf("--mention open_id 不合法: %q", id)
	}
	return MentionSpec{OpenID: id, Name: name}, nil
}

// ParseMentions 批量解析 --mention 参数。
func ParseMentions(specs []string) ([]MentionSpec, error) {
	var out []MentionSpec
	for _, s := range specs {
		m, err := ParseMention(s)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (m MentionSpec) tag() string {
	name := strings.NewReplacer("<", "", ">", "").Replace(m.Name)
	return fmt.Sprintf(`<at user_id="%s">%s</at>`, m.OpenID, name)
}

// ApplyMentions 在正文前拼真 @ 标签（空格分隔）。
// 已有同 user_id 的 <at> 标签或重复 --mention 不重复拼。
func ApplyMentions(text string, mentions []MentionSpec) string {
	var tags []string
	seen := map[string]bool{}
	for _, m := range mentions {
		if m.OpenID == "" || seen[m.OpenID] {
			continue
		}
		seen[m.OpenID] = true
		if strings.Contains(text, `user_id="`+m.OpenID+`"`) {
			continue
		}
		tags = append(tags, m.tag())
	}
	if len(tags) == 0 {
		return text
	}
	prefix := strings.Join(tags, " ")
	if strings.TrimSpace(text) == "" {
		return prefix
	}
	return prefix + " " + text
}

// MentionTags 只拼 @ 标签串（卡片 markdown 注入用），同样去重。
func MentionTags(mentions []MentionSpec) string {
	return ApplyMentions("", mentions)
}
