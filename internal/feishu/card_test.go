package feishu

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Golden tests for card building/extraction. All fixtures are synthetic;
// no network or real Feishu payloads are involved.

func parseJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("fixture parse: %v", err)
	}
	return m
}

// normalize round-trips a value through JSON so int/float and map ordering
// differences do not affect comparisons.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertCardEquals(t *testing.T, card map[string]any, wantJSON string) {
	t.Helper()
	got := normalize(t, card)
	want := normalize(t, parseJSON(t, wantJSON))
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.MarshalIndent(got, "", "  ")
		wb, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("card mismatch\ngot:  %s\nwant: %s", gb, wb)
	}
}

func TestBuildCardMarkdownGolden(t *testing.T) {
	card, err := BuildCard(CardOptions{Title: "标题", Markdown: "**hi**"})
	if err != nil {
		t.Fatal(err)
	}
	assertCardEquals(t, card, `{
		"schema": "2.0",
		"config": {"update_multi": true},
		"header": {"title": {"tag": "plain_text", "content": "标题"}, "template": "blue"},
		"body": {"elements": [{"tag": "markdown", "content": "**hi**"}]}
	}`)
}

func TestBuildCardNoTitleNoHeaderCustomTemplate(t *testing.T) {
	card, err := BuildCard(CardOptions{Markdown: "正文"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := card["header"]; ok {
		t.Errorf("header present without title: %v", card["header"])
	}
	card2, err := BuildCard(CardOptions{Title: "警报", Markdown: "正文", Template: "red"})
	if err != nil {
		t.Fatal(err)
	}
	header := card2["header"].(map[string]any)
	if header["template"] != "red" {
		t.Errorf("template = %v", header["template"])
	}
}

func TestBuildCardMarkdownContentNotTrimmed(t *testing.T) {
	card, err := BuildCard(CardOptions{Markdown: "  padded  "})
	if err != nil {
		t.Fatal(err)
	}
	elements := card["body"].(map[string]any)["elements"].([]any)
	if elements[0].(map[string]any)["content"] != "  padded  " {
		t.Errorf("content = %q", elements[0].(map[string]any)["content"])
	}
}

func TestBuildCardEmptyErrors(t *testing.T) {
	if _, err := BuildCard(CardOptions{}); err == nil {
		t.Error("empty card should error")
	}
	if _, err := BuildCard(CardOptions{Markdown: "   \n "}); err == nil {
		t.Error("whitespace-only markdown should error")
	}
	if _, err := BuildCard(CardOptions{Title: "只有标题"}); err == nil {
		t.Error("title-only card should error (no body elements)")
	}
	if _, err := BuildCard(CardOptions{Buttons: []Button{{Value: "x"}}}); err == nil || !strings.Contains(err.Error(), "按钮 1") {
		t.Errorf("button without label err = %v", err)
	}
}

func TestBuildCardButtonsGolden(t *testing.T) {
	card, err := BuildCard(CardOptions{Buttons: []Button{
		{Label: "确认", Value: "confirm", Type: "primary"},
		{Label: "取消"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertCardEquals(t, card, `{
		"schema": "2.0",
		"config": {"update_multi": true},
		"body": {"elements": [
			{"tag": "button", "element_id": "bridge_button_1",
			 "text": {"tag": "plain_text", "content": "确认"}, "type": "primary",
			 "behaviors": [{"type": "callback", "value": {"action": "confirm"}}]},
			{"tag": "button", "element_id": "bridge_button_2",
			 "text": {"tag": "plain_text", "content": "取消"}, "type": "default",
			 "behaviors": [{"type": "callback", "value": {"action": "取消"}}]}
		]}
	}`)
}

func TestBuildCardTableGolden(t *testing.T) {
	card, err := BuildCardTable("报表", []string{"名称", "数量"}, [][]string{{"苹果", "3"}, {"梨", "5"}})
	if err != nil {
		t.Fatal(err)
	}
	assertCardEquals(t, card, `{
		"schema": "2.0",
		"config": {"update_multi": true},
		"header": {"title": {"tag": "plain_text", "content": "报表"}, "template": "blue"},
		"body": {"elements": [{
			"tag": "table", "page_size": 2, "row_height": "low",
			"header_style": {"background_style": "grey", "bold": true, "lines": 1},
			"columns": [
				{"name": "col_0", "display_name": "名称", "data_type": "text"},
				{"name": "col_1", "display_name": "数量", "data_type": "text"}
			],
			"rows": [{"col_0": "苹果", "col_1": "3"}, {"col_0": "梨", "col_1": "5"}]
		}]}
	}`)
}

func TestBuildCardTablePageSizeAndDefaults(t *testing.T) {
	// Empty title defaults to 表格; zero rows -> page_size 1, rows [].
	card, err := BuildCardTable("", []string{"列"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	header := card["header"].(map[string]any)
	if header["title"].(map[string]any)["content"] != "表格" {
		t.Errorf("default title = %v", header["title"])
	}
	table := card["body"].(map[string]any)["elements"].([]any)[0].(map[string]any)
	if table["page_size"] != 1 {
		t.Errorf("page_size = %v, want 1", table["page_size"])
	}
	if rows := table["rows"].([]any); len(rows) != 0 {
		t.Errorf("rows = %v", rows)
	}
	// Page size caps at 10.
	rows := make([][]string, 15)
	for i := range rows {
		rows[i] = []string{"x"}
	}
	card2, err := BuildCardTable("大表", []string{"列"}, rows)
	if err != nil {
		t.Fatal(err)
	}
	table2 := card2["body"].(map[string]any)["elements"].([]any)[0].(map[string]any)
	if table2["page_size"] != 10 {
		t.Errorf("page_size = %v, want cap 10", table2["page_size"])
	}
}

func TestBuildCardTableRowMismatchError(t *testing.T) {
	_, err := BuildCardTable("表", []string{"a", "b"}, [][]string{{"only-one"}})
	if err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Errorf("err = %v", err)
	}
	if _, err := BuildCardTable("表", nil, nil); err == nil {
		t.Error("table without headers should error")
	}
}

func TestBuildCardCombinedElementOrder(t *testing.T) {
	card, err := BuildCard(CardOptions{
		Title: "组合", Markdown: "前言",
		Headers: []string{"k"}, Rows: [][]string{{"v"}},
		MarkdownAfter: "注脚",
		Buttons:       []Button{{Label: "好的"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	elements := card["body"].(map[string]any)["elements"].([]any)
	tags := []string{}
	for _, e := range elements {
		tags = append(tags, e.(map[string]any)["tag"].(string))
	}
	want := []string{"markdown", "table", "markdown", "button"}
	if !reflect.DeepEqual(tags, want) {
		t.Errorf("element order = %v, want %v", tags, want)
	}
}

// KNOWN LIMITATION (pinned): Rows supplied without Headers are silently
// ignored instead of producing an error or a table.
func TestBuildCardRowsWithoutHeadersRejected(t *testing.T) {
	_, err := BuildCard(CardOptions{Markdown: "正文", Rows: [][]string{{"a"}}})
	if err == nil || !strings.Contains(err.Error(), "headers") {
		t.Fatalf("err = %v, want headers error", err)
	}
}

func TestBuildCardOversizeRejected(t *testing.T) {
	if _, err := BuildCard(CardOptions{Markdown: strings.Repeat("x", 27*1024)}); err != nil {
		t.Errorf("27KB card should pass: %v", err)
	}
	_, err := BuildCard(CardOptions{Markdown: strings.Repeat("x", 29*1024)})
	if err == nil || !strings.Contains(err.Error(), "超过") {
		t.Errorf("29KB card err = %v, want size limit error", err)
	}
}

func TestCardToTextBuildCardRoundTrip(t *testing.T) {
	card, err := BuildCard(CardOptions{
		Title: "报表", Markdown: "**结论**",
		Headers: []string{"名称", "数量"}, Rows: [][]string{{"苹果", "3"}},
		MarkdownAfter: "注脚",
		Buttons:       []Button{{Label: "确认", Value: "confirm", Type: "primary"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	text, keys := CardToText(card)
	want := "报表\n**结论**\n名称 | 数量\n苹果 | 3\n注脚\n[按钮：确认]"
	if text != want {
		t.Errorf("CardToText =\n%q\nwant\n%q", text, want)
	}
	if len(keys) != 0 {
		t.Errorf("keys = %v", keys)
	}
}

func TestCardToTextJSON2Elements(t *testing.T) {
	card := parseJSON(t, `{
		"schema": "2.0",
		"header": {"title": {"tag": "plain_text", "content": "标题2"}},
		"body": {"elements": [
			{"tag": "markdown", "content": "第一行"},
			{"tag": "div", "text": {"tag": "lark_md", "content": "正文段"},
			 "fields": [{"text": {"tag": "plain_text", "content": "字段A"}}]},
			{"tag": "img", "img_key": "img_2", "alt": {"tag": "plain_text", "content": "示意图"}},
			{"tag": "img", "image_key": "img_3"},
			{"tag": "column_set", "columns": [
				{"elements": [{"tag": "markdown", "content": "左栏"}]},
				{"elements": [{"tag": "markdown", "content": "右栏"}]}
			]},
			{"tag": "note", "elements": [{"tag": "plain_text", "content": "备注"}]},
			{"tag": "action", "actions": [{"tag": "button", "text": {"tag": "plain_text", "content": "确定"}}]},
			{"tag": "at", "user_id": "ou_someone"},
			{"tag": "a", "href": "https://example.invalid/x"},
			{"tag": "table",
			 "columns": [{"name": "n", "display_name": "名称"}, {"name": "v", "display_name": "值"}],
			 "rows": [{"n": "甲", "v": 2.5}, {"n": "乙", "v": true}]}
		]}
	}`)
	text, keys := CardToText(card)
	want := "标题2\n第一行\n正文段\n字段A\n[图片：示意图]\n[图片]\n左栏\n右栏\n备注\n[按钮：确定]\n@ou_someone\nhttps://example.invalid/x\n名称 | 值\n甲 | 2.5\n乙 | true"
	if text != want {
		t.Errorf("text =\n%q\nwant\n%q", text, want)
	}
	if !reflect.DeepEqual(keys, []string{"img_2", "img_3"}) {
		t.Errorf("keys = %v", keys)
	}
}

func TestCardToTextRawDSL(t *testing.T) {
	card := parseJSON(t, `{
		"header": {"property": {"title": {"property": {"content": "DSL标题"}}}},
		"body": {"property": {"elements": [
			{"tag": "markdown", "property": {"elements": [
				{"tag": "plain_text", "property": {"content": "你好"}},
				{"tag": "br"},
				{"tag": "lark_md", "property": {"content": "**世界**"}},
				{"tag": "br"},
				{"tag": "list", "property": {"items": [
					{"type": "ol", "order": "1", "elements": [{"tag": "plain_text", "property": {"content": "第一"}}]},
					{"type": "ul", "elements": [{"tag": "plain_text", "property": {"content": "第二"}}]}
				]}},
				{"tag": "a", "property": {"elements": [{"tag": "plain_text", "property": {"content": "链接"}}], "href": "https://example.invalid"}}
			]}},
			{"tag": "table", "property": {
				"columns": [{"name": "c1", "displayName": "名称"}, {"name": "c2", "display_name": "数量"}],
				"rows": [{"c1": "苹果", "c2": 3}, {"c1": "梨", "c2": 5}]
			}},
			{"tag": "img", "property": {"img_key": "img_dsl_1"}},
			{"tag": "button", "property": {"text": {"tag": "plain_text", "property": {"content": "点我"}}}},
			{"tag": "div", "property": {
				"text": {"tag": "plain_text", "property": {"content": "正文"}},
				"fields": [{"text": {"tag": "plain_text", "property": {"content": "字段一"}}}]
			}}
		]}}
	}`)
	text, keys := CardToText(card)
	want := "DSL标题\n你好\n**世界**\n1. 第一\n- 第二\n链接\n名称 | 数量\n苹果 | 3\n梨 | 5\n[图片]\n[按钮：点我]\n正文\n字段一"
	if text != want {
		t.Errorf("text =\n%q\nwant\n%q", text, want)
	}
	if !reflect.DeepEqual(keys, []string{"img_dsl_1"}) {
		t.Errorf("keys = %v", keys)
	}
}

func TestCardToTextDSLNestedColumnsAndActions(t *testing.T) {
	card := parseJSON(t, `{
		"body": {"property": {"elements": [
			{"tag": "column_set", "property": {"columns": [
				{"property": {"elements": [
					{"tag": "plain_text", "property": {"content": "栏内文字"}}
				]}}
			]}},
			{"tag": "action", "property": {"actions": [
				{"tag": "button", "property": {"text": {"tag": "plain_text", "property": {"content": "嵌套按钮"}}}}
			]}}
		]}}
	}`)
	text, _ := CardToText(card)
	want := "栏内文字\n[按钮：嵌套按钮]"
	if text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
}

func TestCardToTextJSONCardForm(t *testing.T) {
	inner := `{"header":{"title":{"tag":"plain_text","content":"内嵌"}},"body":{"elements":[{"tag":"img"}]}}`
	card := map[string]any{
		"json_card": inner,
		"json_attachment": map[string]any{
			"images": map[string]any{"img_1": map[string]any{"origin_key": "img_attach_1"}},
		},
	}
	text, keys := CardToText(card)
	if text != "内嵌\n[图片]" {
		t.Errorf("text = %q", text)
	}
	// Inner card yields no image key, so the attachment origin_key is used.
	if !reflect.DeepEqual(keys, []string{"img_attach_1"}) {
		t.Errorf("keys = %v, want attachment fallback", keys)
	}

	// When the inner card carries its own img_key, attachment is ignored.
	inner2 := `{"body":{"elements":[{"tag":"img","img_key":"img_inner"}]}}`
	card2 := map[string]any{
		"json_card": inner2,
		"json_attachment": map[string]any{
			"images": map[string]any{"img_1": map[string]any{"origin_key": "img_attach_1"}},
		},
	}
	_, keys2 := CardToText(card2)
	if !reflect.DeepEqual(keys2, []string{"img_inner"}) {
		t.Errorf("keys = %v, want inner key only", keys2)
	}

	// Invalid json_card payload yields empty text rather than an error.
	text3, keys3 := CardToText(map[string]any{"json_card": "{bad json"})
	if text3 != "" || keys3 != nil {
		t.Errorf("invalid json_card: text=%q keys=%v", text3, keys3)
	}
}

func TestCardToTextLegacyElementsFallback(t *testing.T) {
	card := parseJSON(t, `{"title": "旧卡", "elements": [{"tag": "markdown", "content": "旧正文"}]}`)
	text, _ := CardToText(card)
	if text != "旧卡\n旧正文" {
		t.Errorf("text = %q", text)
	}
}

func TestCardToTextEmptyInputs(t *testing.T) {
	if text, keys := CardToText(nil); text != "" || keys != nil {
		t.Errorf("nil card: %q %v", text, keys)
	}
	if text, _ := CardToText(map[string]any{}); text != "" {
		t.Errorf("empty card: %q", text)
	}
}

func TestPostToTextLocalesAndSegments(t *testing.T) {
	post := parseJSON(t, `{"zh_cn": {"title": "帖子标题", "content": [
		[{"tag": "text", "text": "第一段"}, {"tag": "a", "text": "链接", "href": "https://example.invalid"}, {"tag": "at", "user_id": "ou_x"}, {"tag": "img", "image_key": "img_p"}],
		[{"tag": "text", "text": "第二段"}]
	]}}`)
	if got := PostToText(post); got != "帖子标题\n第一段链接@ou_x[图片]\n第二段" {
		t.Errorf("PostToText = %q", got)
	}

	// zh_cn preferred over en_us.
	both := parseJSON(t, `{
		"en_us": {"title": "EN", "content": [[{"tag": "text", "text": "english"}]]},
		"zh_cn": {"title": "中文", "content": [[{"tag": "text", "text": "中文正文"}]]}
	}`)
	if got := PostToText(both); got != "中文\n中文正文" {
		t.Errorf("locale preference = %q", got)
	}

	// en_us fallback, a-tag href fallback, at-tag text fallback.
	en := parseJSON(t, `{"en_us": {"content": [[{"tag": "a", "href": "https://example.invalid/y"}, {"tag": "at", "text": "某人"}]]}}`)
	if got := PostToText(en); got != "https://example.invalid/y@某人" {
		t.Errorf("en fallback = %q", got)
	}

	// Wrapped {"post": {...}} form.
	wrapped := parseJSON(t, `{"post": {"zh_cn": {"content": [[{"tag": "text", "text": "包裹"}]]}}}`)
	if got := PostToText(wrapped); got != "包裹" {
		t.Errorf("wrapped = %q", got)
	}

	// Direct {title, content} form without locale.
	direct := parseJSON(t, `{"title": "直", "content": [[{"tag": "text", "text": "正文"}]]}`)
	if got := PostToText(direct); got != "直\n正文" {
		t.Errorf("direct = %q", got)
	}

	if got := PostToText(nil); got != "" {
		t.Errorf("nil post = %q", got)
	}
	if got := PostToText(map[string]any{}); got != "" {
		t.Errorf("empty post = %q", got)
	}
}

func TestExtractContentByMsgType(t *testing.T) {
	if got := ExtractContent("text", `{"text":"你好"}`); got.Text != "你好" {
		t.Errorf("text = %+v", got)
	}
	if got := ExtractContent("image", `{"image_key":"img_1"}`); got.ImageKey != "img_1" {
		t.Errorf("image = %+v", got)
	}
	for _, mt := range []string{"file", "audio", "media", "video"} {
		got := ExtractContent(mt, `{"file_key":"file_1","file_name":"a.pdf"}`)
		if got.FileKey != "file_1" || got.FileName != "a.pdf" {
			t.Errorf("%s = %+v", mt, got)
		}
	}
	if got := ExtractContent("merge_forward", `{}`); got.Text != "[合并转发的聊天记录]" {
		t.Errorf("merge_forward = %+v", got)
	}
	if got := ExtractContent("post", `{"zh_cn":{"content":[[{"tag":"text","text":"帖"}]]}}`); got.Text != "帖" {
		t.Errorf("post = %+v", got)
	}
	got := ExtractContent("interactive", `{"header":{"title":{"tag":"plain_text","content":"卡"}},"body":{"elements":[{"tag":"img","img_key":"img_c"}]}}`)
	if got.Text != "卡\n[图片]" || !reflect.DeepEqual(got.ImageKeys, []string{"img_c"}) {
		t.Errorf("interactive = %+v", got)
	}
	// Invalid JSON and unknown types degrade to empty extraction.
	if got := ExtractContent("text", "{bad"); got.Text != "" {
		t.Errorf("invalid json = %+v", got)
	}
	if got := ExtractContent("sticker", `{"file_key":"x"}`); got.Text != "" || got.FileKey != "" {
		t.Errorf("unknown type = %+v", got)
	}
	if got := ExtractContent("text", ""); got.Text != "" {
		t.Errorf("empty raw = %+v", got)
	}
}

// post 内嵌图片：文本保留 [图片] 占位，image_key 收集进 ImageKeys 供下载。
func TestExtractPostImageKeysCollected(t *testing.T) {
	got := ExtractContent("post", `{"zh_cn":{"title":"标题","content":[[{"tag":"text","text":"看图 "},{"tag":"img","image_key":"img_p1"}],[{"tag":"img","image_key":"img_p2"},{"tag":"img"}]]}}`)
	if got.Text != "标题\n看图 [图片]\n[图片][图片]" {
		t.Errorf("text = %q", got.Text)
	}
	if !reflect.DeepEqual(got.ImageKeys, []string{"img_p1", "img_p2"}) {
		t.Errorf("ImageKeys = %v", got.ImageKeys)
	}
	// PostToText 兼容包装仍只回文本。
	if txt := PostToText(map[string]any{"zh_cn": map[string]any{"content": []any{[]any{map[string]any{"tag": "img", "image_key": "k"}}}}}); txt != "[图片]" {
		t.Errorf("PostToText = %q", txt)
	}
}
