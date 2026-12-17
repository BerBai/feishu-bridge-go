// Package docread 把飞书云文档（docx / wiki / sheets）转成 Markdown。
// 纯转换逻辑与飞书 API 调用分离，便于离线单测。
package docread

import (
	"fmt"
	"net/url"
	"strings"

	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

// Kind 文档类型。
type Kind string

const (
	KindDocx    Kind = "docx"
	KindWiki    Kind = "wiki"
	KindSheet   Kind = "sheet"
	KindBitable Kind = "bitable"
)

// Ref 一次文档引用的解析结果。
type Ref struct {
	Kind  Kind
	Token string
}

// ParseURL 从飞书文档链接提取类型与 token。
// 支持形态：/docx/<token>、/wiki/<token>、/sheets/<token>（含子域名与查询参数）。
// /docs/<token> 为旧版文档，docx 接口读不了，明确报错。
func ParseURL(raw string) (Ref, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Ref{}, fmt.Errorf("链接为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Ref{}, fmt.Errorf("链接无法解析: %w", err)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, p := range parts {
		if i+1 >= len(parts) {
			break
		}
		token := parts[i+1]
		if token == "" {
			continue
		}
		switch p {
		case "docx":
			return Ref{Kind: KindDocx, Token: token}, nil
		case "wiki":
			return Ref{Kind: KindWiki, Token: token}, nil
		case "sheets":
			return Ref{Kind: KindSheet, Token: token}, nil
		case "docs":
			return Ref{}, fmt.Errorf("旧版文档（/docs/）不支持 docx 接口读取，请在飞书中转为新版文档后重试")
		case "base", "bitable":
			return Ref{Kind: KindBitable, Token: token}, nil
		}
	}
	return Ref{}, fmt.Errorf("无法从链接识别文档类型（需 /docx/、/wiki/、/sheets/ 或 /base/ 路径）: %s", raw)
}

// ParseType 把 --type 参数归一化。
func ParseType(s string) (Kind, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "docx", "doc":
		return KindDocx, nil
	case "wiki":
		return KindWiki, nil
	case "sheet", "sheets", "spreadsheet":
		return KindSheet, nil
	case "bitable", "base":
		return KindBitable, nil
	default:
		return "", fmt.Errorf("未知 --type %q（可选 docx|wiki|sheet|bitable）", s)
	}
}

// WikiTarget wiki 节点解析结果。
type WikiTarget struct {
	Kind  Kind
	Token string
	Title string
}

// ResolveWikiNode 把 wiki 节点的 obj_type/obj_token 映射为可读目标。
func ResolveWikiNode(objType, objToken, title string) (WikiTarget, error) {
	if objToken == "" {
		return WikiTarget{}, fmt.Errorf("wiki 节点缺少 obj_token，无法读取")
	}
	switch objType {
	case "docx", "doc":
		return WikiTarget{Kind: KindDocx, Token: objToken, Title: title}, nil
	case "sheet":
		return WikiTarget{Kind: KindSheet, Token: objToken, Title: title}, nil
	case "bitable":
		return WikiTarget{Kind: KindBitable, Token: objToken, Title: title}, nil
	case "mindnote", "slides", "file", "board":
		return WikiTarget{}, fmt.Errorf("wiki 节点类型 %s 暂不支持 doc-read", objType)
	default:
		return WikiTarget{}, fmt.Errorf("wiki 节点 obj_type=%q 暂不支持 doc-read", objType)
	}
}

func strp(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func boolp(b *bool) bool { return b != nil && *b }

// elementText 把一个 TextElement 转为 Markdown 片段（保留粗/斜/删/行内代码/链接）。
func elementText(el *larkdocx.TextElement) string {
	if el == nil {
		return ""
	}
	if el.TextRun != nil {
		s := strp(el.TextRun.Content)
		st := el.TextRun.TextElementStyle
		if st != nil {
			if boolp(st.InlineCode) {
				return "`" + s + "`"
			}
			if st.Link != nil && strp(st.Link.Url) != "" {
				link, err := url.PathUnescape(strp(st.Link.Url))
				if err != nil {
					link = strp(st.Link.Url)
				}
				s = "[" + s + "](" + link + ")"
			}
			if boolp(st.Bold) {
				s = "**" + s + "**"
			}
			if boolp(st.Italic) {
				s = "*" + s + "*"
			}
			if boolp(st.Strikethrough) {
				s = "~~" + s + "~~"
			}
		}
		return s
	}
	if el.MentionUser != nil {
		return "@" + strp(el.MentionUser.UserId)
	}
	if el.MentionDoc != nil {
		title := strp(el.MentionDoc.Title)
		if title == "" {
			title = "文档"
		}
		return "[" + title + "](" + strp(el.MentionDoc.Url) + ")"
	}
	if el.Reminder != nil {
		return "⏰"
	}
	return ""
}

func textOf(t *larkdocx.Text) string {
	if t == nil {
		return ""
	}
	var b strings.Builder
	for _, el := range t.Elements {
		b.WriteString(elementText(el))
	}
	return b.String()
}

// BlocksToMarkdown 把 docx Block 列表（文档顺序、含父子关系）转 Markdown。
// 规则：page 子树按 Children 顺序深度优先；标题 1-9 映射 #..######（7-9 降为 6 级并保留层级注释不做，直接 6 个 #）；
// bullet/ordered 按嵌套深度缩进；code 围栏；table 按 cells 顺序 + column_size 还原行列；image/file 等输出占位说明。
func BlocksToMarkdown(blocks []*larkdocx.Block, title string) string {
	byID := map[string]*larkdocx.Block{}
	var page *larkdocx.Block
	for _, b := range blocks {
		if b == nil {
			continue
		}
		byID[strp(b.BlockId)] = b
		if b.Page != nil {
			page = b
		}
	}
	var out strings.Builder
	if strings.TrimSpace(title) != "" {
		out.WriteString("# " + strings.TrimSpace(title) + "\n\n")
	}
	visited := map[string]bool{}
	var walk func(b *larkdocx.Block, depth int)
	renderChildren := func(b *larkdocx.Block, depth int) {
		for _, cid := range b.Children {
			if c := byID[cid]; c != nil {
				walk(c, depth)
			}
		}
	}
	orderedIdx := map[string]int{}
	walk = func(b *larkdocx.Block, depth int) {
		id := strp(b.BlockId)
		if id != "" {
			if visited[id] {
				return
			}
			visited[id] = true
		}
		indent := strings.Repeat("  ", depth)
		switch {
		case b.Page != nil:
			renderChildren(b, 0)
		case b.Heading1 != nil:
			out.WriteString("## " + textOf(b.Heading1) + "\n\n")
			renderChildren(b, depth)
		case b.Heading2 != nil:
			out.WriteString("### " + textOf(b.Heading2) + "\n\n")
			renderChildren(b, depth)
		case b.Heading3 != nil:
			out.WriteString("#### " + textOf(b.Heading3) + "\n\n")
			renderChildren(b, depth)
		case b.Heading4 != nil:
			out.WriteString("##### " + textOf(b.Heading4) + "\n\n")
			renderChildren(b, depth)
		case b.Heading5 != nil, b.Heading6 != nil, b.Heading7 != nil, b.Heading8 != nil, b.Heading9 != nil:
			t := firstText(b.Heading5, b.Heading6, b.Heading7, b.Heading8, b.Heading9)
			out.WriteString("###### " + t + "\n\n")
			renderChildren(b, depth)
		case b.Bullet != nil:
			out.WriteString(indent + "- " + textOf(b.Bullet) + "\n")
			renderChildren(b, depth+1)
		case b.Ordered != nil:
			parent := strp(b.ParentId)
			orderedIdx[parent]++
			out.WriteString(fmt.Sprintf("%s%d. %s\n", indent, orderedIdx[parent], textOf(b.Ordered)))
			renderChildren(b, depth+1)
		case b.Code != nil:
			lang := ""
			if b.Code.Style != nil && b.Code.Style.Language != nil {
				lang = codeLang(*b.Code.Style.Language)
			}
			out.WriteString("```" + lang + "\n" + plainText(b.Code) + "\n```\n\n")
		case b.Quote != nil:
			for _, line := range strings.Split(textOf(b.Quote), "\n") {
				out.WriteString("> " + line + "\n")
			}
			out.WriteString("\n")
			renderChildren(b, depth)
		case b.Todo != nil:
			box := "[ ]"
			if b.Todo.Style != nil && boolp(b.Todo.Style.Done) {
				box = "[x]"
			}
			out.WriteString(indent + "- " + box + " " + textOf(b.Todo) + "\n")
			renderChildren(b, depth+1)
		case b.Text != nil:
			if s := textOf(b.Text); strings.TrimSpace(s) != "" {
				out.WriteString(indent + s + "\n\n")
			}
			renderChildren(b, depth)
		case b.Table != nil:
			out.WriteString(tableMarkdown(b, byID, visited))
			out.WriteString("\n")
		case b.TableCell != nil:
			renderChildren(b, depth)
		case b.Divider != nil:
			out.WriteString("---\n\n")
		case b.Image != nil:
			cap := ""
			if b.Image.Caption != nil {
				cap = strp(b.Image.Caption.Content)
			}
			if cap == "" {
				cap = "图片"
			}
			out.WriteString("![" + cap + "](feishu-image:" + strp(b.Image.Token) + ")\n\n")
		case b.File != nil:
			out.WriteString("[附件: " + strp(b.File.Name) + "](feishu-file:" + strp(b.File.Token) + ")\n\n")
		case b.Callout != nil:
			renderChildren(b, depth)
		case b.Grid != nil, b.GridColumn != nil, b.QuoteContainer != nil, b.View != nil:
			renderChildren(b, depth)
		case b.Sheet != nil:
			out.WriteString("[嵌入电子表格: token=" + strp(b.Sheet.Token) + "，可用 bridge doc-read --token <token> --type sheet 读取]\n\n")
		case b.Bitable != nil:
			out.WriteString("[嵌入多维表格: token=" + strp(b.Bitable.Token) + "，可用 bridge doc-read --token <token> --type bitable 读取]\n\n")
		case b.Iframe != nil:
			out.WriteString("[嵌入网页: " + strp(b.Iframe.Component.Url) + "]\n\n")
		default:
			// 未知/未支持块：有子块则继续下钻，没有则留占位，不静默丢弃。
			if len(b.Children) > 0 {
				renderChildren(b, depth)
			} else {
				out.WriteString(fmt.Sprintf("[未支持的块类型 block_type=%d]\n\n", intVal(b.BlockType)))
			}
		}
	}
	if page != nil {
		walk(page, 0)
	} else {
		// 无 page 根时按出现顺序渲染未访问块。
		for _, b := range blocks {
			walk(b, 0)
		}
	}
	return strings.TrimRight(out.String(), "\n") + "\n"
}

func firstText(ts ...*larkdocx.Text) string {
	for _, t := range ts {
		if t != nil {
			return textOf(t)
		}
	}
	return ""
}

func plainText(t *larkdocx.Text) string {
	if t == nil {
		return ""
	}
	var b strings.Builder
	for _, el := range t.Elements {
		if el != nil && el.TextRun != nil {
			b.WriteString(strp(el.TextRun.Content))
		}
	}
	return b.String()
}

func intVal(i *int) int {
	if i == nil {
		return 0
	}
	return *i
}

// codeLang 飞书代码块语言枚举（常见子集），未知返回空。
func codeLang(n int) string {
	switch n {
	case 1:
		return "plaintext"
	case 7:
		return "bash"
	case 22:
		return "go"
	case 28:
		return "java"
	case 30:
		return "javascript"
	case 36:
		return "python"
	case 44:
		return "sql"
	case 49:
		return "typescript"
	case 51:
		return "yaml"
	case 52:
		return "json"
	default:
		return ""
	}
}

func tableMarkdown(b *larkdocx.Block, byID map[string]*larkdocx.Block, visited map[string]bool) string {
	cols := 0
	if b.Table.Property != nil {
		cols = intVal(b.Table.Property.ColumnSize)
	}
	cells := b.Table.Cells
	if cols <= 0 {
		cols = len(cells)
	}
	if cols == 0 {
		return ""
	}
	cellText := func(cid string) string {
		c := byID[cid]
		if c == nil {
			return ""
		}
		visited[cid] = true
		var parts []string
		var collect func(x *larkdocx.Block)
		collect = func(x *larkdocx.Block) {
			if x == nil {
				return
			}
			visited[strp(x.BlockId)] = true
			if x.Text != nil {
				if s := textOf(x.Text); s != "" {
					parts = append(parts, s)
				}
			}
			for _, ch := range x.Children {
				collect(byID[ch])
			}
		}
		for _, ch := range c.Children {
			collect(byID[ch])
		}
		return strings.ReplaceAll(strings.Join(parts, " "), "|", "\\|")
	}
	var out strings.Builder
	for i := 0; i < len(cells); i += cols {
		row := make([]string, cols)
		for j := 0; j < cols && i+j < len(cells); j++ {
			row[j] = cellText(cells[i+j])
		}
		out.WriteString("| " + strings.Join(row, " | ") + " |\n")
		if i == 0 {
			out.WriteString("|" + strings.Repeat(" --- |", cols) + "\n")
		}
	}
	return out.String()
}

// SheetValuesToMarkdown 把二维单元格值转 Markdown 表格（首行作表头）。
func SheetValuesToMarkdown(title string, values [][]string) string {
	var out strings.Builder
	if strings.TrimSpace(title) != "" {
		out.WriteString("## " + strings.TrimSpace(title) + "\n\n")
	}
	// 去掉尾部全空行。
	for len(values) > 0 && rowEmpty(values[len(values)-1]) {
		values = values[:len(values)-1]
	}
	if len(values) == 0 {
		out.WriteString("（空表）\n")
		return out.String()
	}
	cols := 0
	for _, r := range values {
		if len(r) > cols {
			cols = len(r)
		}
	}
	for i, r := range values {
		row := make([]string, cols)
		for j := 0; j < cols && j < len(r); j++ {
			row[j] = strings.ReplaceAll(strings.ReplaceAll(r[j], "\n", " "), "|", "\\|")
		}
		out.WriteString("| " + strings.Join(row, " | ") + " |\n")
		if i == 0 {
			out.WriteString("|" + strings.Repeat(" --- |", cols) + "\n")
		}
	}
	return out.String()
}

func rowEmpty(r []string) bool {
	for _, c := range r {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

// ColumnName 把列号（1 起）转 A1 列名。
func ColumnName(n int) string {
	if n < 1 {
		n = 1
	}
	s := ""
	for n > 0 {
		n--
		s = string(rune('A'+n%26)) + s
		n /= 26
	}
	return s
}
