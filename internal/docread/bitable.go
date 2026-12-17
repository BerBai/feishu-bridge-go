package docread

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// BitableField 多维表格字段定义。
type BitableField struct {
	Name string
	Type int
}

// BitableTable 一张数据表（字段定义 + 记录）。
type BitableTable struct {
	Name    string
	Fields  []BitableField
	Records []map[string]any
}

// CollectPages 通用分页收集：fetch 返回本页条目、下一页 token、是否还有更多。
// limit<=0 表示不限；超限截断并返回已收集部分（不报错，调用方据条数提示）。
func CollectPages[T any](fetch func(pageToken string) ([]T, string, bool, error), limit int) ([]T, error) {
	var out []T
	token := ""
	for {
		items, next, hasMore, err := fetch(token)
		if err != nil {
			return out, err
		}
		out = append(out, items...)
		if limit > 0 && len(out) >= limit {
			return out[:limit], nil
		}
		if !hasMore || next == "" || next == token {
			return out, nil
		}
		token = next
	}
}

// FieldValueToText 把多维表格字段值转可读文本。
// fieldType 为飞书字段类型枚举；未知结构回退为通用渲染，不静默丢弃。
func FieldValueToText(v any, fieldType int) string {
	if v == nil {
		return ""
	}
	switch fieldType {
	case 5, 1001, 1002: // 日期 / 创建时间 / 修改时间（毫秒时间戳）
		if ms, ok := asFloat(v); ok && ms > 0 {
			return time.UnixMilli(int64(ms)).Format("2006-01-02 15:04")
		}
		return genericText(v)
	case 7: // 复选框
		if b, ok := v.(bool); ok {
			if b {
				return "✓"
			}
			return ""
		}
		return genericText(v)
	case 17: // 附件
		var names []string
		for _, e := range asAnySlice(v) {
			if m, ok := e.(map[string]any); ok {
				name := strOf(m["name"])
				if name == "" {
					name = strOf(m["file_token"])
				}
				names = append(names, "[附件: "+name+"]")
			}
		}
		return strings.Join(names, " ")
	case 11, 23, 1003, 1004: // 人员 / 群组 / 创建人 / 修改人
		var names []string
		for _, e := range asAnySlice(v) {
			if m, ok := e.(map[string]any); ok {
				n := strOf(m["name"])
				if n == "" {
					n = strOf(m["id"])
				}
				names = append(names, n)
			} else {
				names = append(names, genericText(e))
			}
		}
		return strings.Join(names, ", ")
	case 18, 21: // 单向/双向关联
		var ids []string
		for _, e := range asAnySlice(v) {
			if m, ok := e.(map[string]any); ok {
				for _, id := range asAnySlice(m["record_ids"]) {
					ids = append(ids, genericText(id))
				}
				if t := strOf(m["text"]); t != "" {
					ids = append(ids, t)
				}
			} else {
				ids = append(ids, genericText(e))
			}
		}
		return strings.Join(ids, ", ")
	case 20: // 公式：{type, value:[...]}
		if m, ok := v.(map[string]any); ok {
			var parts []string
			for _, e := range asAnySlice(m["value"]) {
				parts = append(parts, genericText(e))
			}
			return strings.Join(parts, "")
		}
		return genericText(v)
	case 15: // 超链接
		if m, ok := v.(map[string]any); ok {
			text, link := strOf(m["text"]), strOf(m["link"])
			if text != "" && link != "" {
				return "[" + text + "](" + link + ")"
			}
			if link != "" {
				return link
			}
			return text
		}
		return genericText(v)
	case 22: // 地理位置
		if m, ok := v.(map[string]any); ok {
			if a := strOf(m["full_address"]); a != "" {
				return a
			}
			return strOf(m["address"])
		}
		return genericText(v)
	case 2: // 数字（含进度/货币/评分等数值渲染）
		if f, ok := asFloat(v); ok {
			return formatNumber(f)
		}
		return genericText(v)
	default:
		return genericText(v)
	}
}

func asAnySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func asFloat(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}

func formatNumber(f float64) string {
	return fmt.Sprintf("%v", f)
}

// genericText 通用渲染：文本片段数组、多选数组、标量。
func genericText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return formatNumber(x)
	case []any:
		var parts []string
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				// 文本片段 {text,type} / 人员 {name} 等。
				if t := strOf(m["text"]); t != "" {
					parts = append(parts, t)
					continue
				}
				if n := strOf(m["name"]); n != "" {
					parts = append(parts, n)
					continue
				}
			}
			parts = append(parts, genericText(e))
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		if t := strOf(x["text"]); t != "" {
			return t
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, k+"="+genericText(x[k]))
		}
		return strings.Join(parts, "; ")
	default:
		return fmt.Sprint(x)
	}
}

func escapeCell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "|", "\\|")
}

// BitableToMarkdown 把多维表格转 Markdown（逐表：## 表名 + 字段作表头）。
func BitableToMarkdown(title string, tables []BitableTable) string {
	var out strings.Builder
	if strings.TrimSpace(title) != "" {
		out.WriteString("# " + strings.TrimSpace(title) + "\n\n")
	}
	if len(tables) == 0 {
		out.WriteString("（无数据表）\n")
		return out.String()
	}
	for _, tb := range tables {
		out.WriteString("## " + tb.Name + "\n\n")
		if len(tb.Fields) == 0 {
			out.WriteString("（无字段）\n\n")
			continue
		}
		head := make([]string, len(tb.Fields))
		for i, f := range tb.Fields {
			head[i] = escapeCell(f.Name)
		}
		out.WriteString("| " + strings.Join(head, " | ") + " |\n")
		out.WriteString("|" + strings.Repeat(" --- |", len(tb.Fields)) + "\n")
		for _, rec := range tb.Records {
			row := make([]string, len(tb.Fields))
			for i, f := range tb.Fields {
				row[i] = escapeCell(FieldValueToText(rec[f.Name], f.Type))
			}
			out.WriteString("| " + strings.Join(row, " | ") + " |\n")
		}
		if len(tb.Records) == 0 {
			out.WriteString("\n（无记录）\n")
		}
		out.WriteString("\n")
	}
	return out.String()
}
