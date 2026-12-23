package feishu

import (
	"fmt"
	"strings"
)

// BuildPost 把 Markdown 长文组装成飞书 post 富文本（msg_type=post）。
//
// 混合分工（2026-12-23 Jason 拍板）：长说明/调研/复盘等「读」的内容走 post
// （无卡片边框、可复制可搜索、其他 Bot 读到干净文本）；需要点按钮的决策、
// 流式进度与真表格仍走卡片；短答复走纯文本。
//
// 正文用单个 md 标签承载整篇 Markdown（标题/列表/加粗/引用/代码块/链接由
// 飞书渲染）；真 @ 用独立的 at 标签行前置，纯文本 @名字 不触发通知。
// 注意：md 里的 Markdown 表格飞书不渲染成表格，表格类内容请用 send-card
// 的表格组件，不要塞进 post。
func BuildPost(title, markdown string, mentions []MentionSpec) (map[string]any, error) {
	if strings.TrimSpace(markdown) == "" {
		return nil, fmt.Errorf("post 正文不能为空（--markdown/--markdown-file）")
	}
	var content []any
	if len(mentions) > 0 {
		var row []any
		seen := map[string]bool{}
		for _, m := range mentions {
			if m.OpenID == "" || seen[m.OpenID] {
				continue
			}
			seen[m.OpenID] = true
			at := map[string]any{"tag": "at", "user_id": m.OpenID}
			if name := strings.TrimSpace(m.Name); name != "" {
				at["user_name"] = name
			}
			row = append(row, at)
		}
		if len(row) > 0 {
			content = append(content, row)
		}
	}
	content = append(content, []any{map[string]any{"tag": "md", "text": markdown}})
	post := map[string]any{
		"zh_cn": map[string]any{
			"title":   strings.TrimSpace(title),
			"content": content,
		},
	}
	if _, err := marshalPost(post); err != nil {
		return nil, err
	}
	return post, nil
}

// PostFallbackText 是 post 入队时存的纯文本降级（回滚到旧发送端时仍可读、
// inbox 闭环摘要与日志也用它）。
func PostFallbackText(title, markdown string, mentions []MentionSpec) string {
	body := ApplyMentions(markdown, mentions)
	if t := strings.TrimSpace(title); t != "" {
		return t + "\n" + body
	}
	return body
}
