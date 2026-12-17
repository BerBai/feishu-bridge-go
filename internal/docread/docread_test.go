package docread

import (
	"strings"
	"testing"

	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
)

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }
func bp(b bool) *bool     { return &b }

func textBlock(id, parent string, children []string, content string) *larkdocx.Block {
	return &larkdocx.Block{
		BlockId: sp(id), ParentId: sp(parent), Children: children, BlockType: ip(2),
		Text: &larkdocx.Text{Elements: []*larkdocx.TextElement{{TextRun: &larkdocx.TextRun{Content: sp(content)}}}},
	}
}

func TestParseURL(t *testing.T) {
	cases := []struct {
		url     string
		kind    Kind
		token   string
		wantErr bool
	}{
		{"https://my.feishu.cn/docx/AbCdEf123", KindDocx, "AbCdEf123", false},
		{"https://my.feishu.cn/wiki/WikiToken9?from=copy", KindWiki, "WikiToken9", false},
		{"https://xxx.feishu.cn/sheets/ShtToken1#gid=0", KindSheet, "ShtToken1", false},
		{"https://my.feishu.cn/docs/OldDoc", "", "", true},
		{"https://my.feishu.cn/base/BaseTok?table=tbl1", KindBitable, "BaseTok", false},
		{"https://example.com/foo/bar", "", "", true},
		{"", "", "", true},
	}
	for _, c := range cases {
		ref, err := ParseURL(c.url)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseURL(%q) 应报错", c.url)
			}
			continue
		}
		if err != nil || ref.Kind != c.kind || ref.Token != c.token {
			t.Errorf("ParseURL(%q) = %+v, %v; want %s/%s", c.url, ref, err, c.kind, c.token)
		}
	}
}

func TestParseType(t *testing.T) {
	if k, _ := ParseType("sheets"); k != KindSheet {
		t.Error("sheets 应归一为 sheet")
	}
	if k, _ := ParseType("bitable"); k != KindBitable {
		t.Error("bitable 应归一为 bitable")
	}
	if k, _ := ParseType("base"); k != KindBitable {
		t.Error("base 应归一为 bitable")
	}
}

func TestResolveWikiNode(t *testing.T) {
	tg, err := ResolveWikiNode("docx", "tok1", "标题")
	if err != nil || tg.Kind != KindDocx || tg.Token != "tok1" {
		t.Errorf("docx 节点解析错: %+v %v", tg, err)
	}
	tg, err = ResolveWikiNode("sheet", "tok2", "")
	if err != nil || tg.Kind != KindSheet {
		t.Errorf("sheet 节点解析错: %+v %v", tg, err)
	}
	tg, err = ResolveWikiNode("bitable", "tok3", "")
	if err != nil || tg.Kind != KindBitable || tg.Token != "tok3" {
		t.Errorf("bitable 节点解析错: %+v %v", tg, err)
	}
	if _, err := ResolveWikiNode("docx", "", ""); err == nil {
		t.Error("空 obj_token 应报错")
	}
}

func TestBlocksToMarkdown(t *testing.T) {
	page := &larkdocx.Block{BlockId: sp("page"), BlockType: ip(1),
		Page:     &larkdocx.Text{},
		Children: []string{"h1", "p1", "b1", "o1", "o2", "code", "tbl", "img", "div"}}
	h1 := &larkdocx.Block{BlockId: sp("h1"), ParentId: sp("page"), BlockType: ip(3),
		Heading1: &larkdocx.Text{Elements: []*larkdocx.TextElement{{TextRun: &larkdocx.TextRun{Content: sp("章节一")}}}}}
	p1 := &larkdocx.Block{BlockId: sp("p1"), ParentId: sp("page"), BlockType: ip(2),
		Text: &larkdocx.Text{Elements: []*larkdocx.TextElement{
			{TextRun: &larkdocx.TextRun{Content: sp("正文")}},
			{TextRun: &larkdocx.TextRun{Content: sp("加粗"), TextElementStyle: &larkdocx.TextElementStyle{Bold: bp(true)}}},
		}}}
	b1 := &larkdocx.Block{BlockId: sp("b1"), ParentId: sp("page"), BlockType: ip(12),
		Bullet: &larkdocx.Text{Elements: []*larkdocx.TextElement{{TextRun: &larkdocx.TextRun{Content: sp("要点")}}}}}
	mkOrdered := func(id, txt string) *larkdocx.Block {
		return &larkdocx.Block{BlockId: sp(id), ParentId: sp("page"), BlockType: ip(13),
			Ordered: &larkdocx.Text{Elements: []*larkdocx.TextElement{{TextRun: &larkdocx.TextRun{Content: sp(txt)}}}}}
	}
	code := &larkdocx.Block{BlockId: sp("code"), ParentId: sp("page"), BlockType: ip(14),
		Code: &larkdocx.Text{Style: &larkdocx.TextStyle{Language: ip(22)},
			Elements: []*larkdocx.TextElement{{TextRun: &larkdocx.TextRun{Content: sp("fmt.Println(1)")}}}}}
	cell := func(id, txt string) *larkdocx.Block {
		return &larkdocx.Block{BlockId: sp(id), ParentId: sp("tbl"), BlockType: ip(32), TableCell: &larkdocx.TableCell{}, Children: []string{id + "t"}}
	}
	tbl := &larkdocx.Block{BlockId: sp("tbl"), ParentId: sp("page"), BlockType: ip(31),
		Table: &larkdocx.Table{Cells: []string{"c1", "c2", "c3", "c4"}, Property: &larkdocx.TableProperty{ColumnSize: ip(2), RowSize: ip(2)}}}
	img := &larkdocx.Block{BlockId: sp("img"), ParentId: sp("page"), BlockType: ip(27),
		Image: &larkdocx.Image{Token: sp("imgtok"), Caption: &larkdocx.Caption{Content: sp("示意图")}}}
	div := &larkdocx.Block{BlockId: sp("div"), ParentId: sp("page"), BlockType: ip(22), Divider: &larkdocx.Divider{}}
	blocks := []*larkdocx.Block{page, h1, p1, b1, mkOrdered("o1", "第一"), mkOrdered("o2", "第二"), code, tbl,
		cell("c1", "列A"), cell("c2", "列B"), cell("c3", "1"), cell("c4", "2"),
		textBlock("c1t", "c1", nil, "列A"), textBlock("c2t", "c2", nil, "列B"), textBlock("c3t", "c3", nil, "1"), textBlock("c4t", "c4", nil, "2"),
		img, div}
	md := BlocksToMarkdown(blocks, "测试文档")
	for _, want := range []string{"# 测试文档", "## 章节一", "正文**加粗**", "- 要点", "1. 第一", "2. 第二",
		"```go", "fmt.Println(1)", "| 列A | 列B |", "| --- | --- |", "| 1 | 2 |", "![示意图](feishu-image:imgtok)", "---"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown 缺少 %q\n---\n%s", want, md)
		}
	}
}

func TestSheetValuesToMarkdown(t *testing.T) {
	md := SheetValuesToMarkdown("Sheet1", [][]string{{"名称", "数量"}, {"苹果", "3"}, {"", ""}})
	for _, want := range []string{"## Sheet1", "| 名称 | 数量 |", "| --- | --- |", "| 苹果 | 3 |"} {
		if !strings.Contains(md, want) {
			t.Errorf("表格 Markdown 缺少 %q\n%s", want, md)
		}
	}
	if strings.Count(md, "|") < 8 {
		t.Error("表格行数不对")
	}
	empty := SheetValuesToMarkdown("空", nil)
	if !strings.Contains(empty, "（空表）") {
		t.Error("空表应输出占位")
	}
}

func TestColumnName(t *testing.T) {
	if ColumnName(1) != "A" || ColumnName(26) != "Z" || ColumnName(27) != "AA" || ColumnName(53) != "BA" {
		t.Error("列名转换错")
	}
}
