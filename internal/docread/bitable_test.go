package docread

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFieldValueToText(t *testing.T) {
	cases := []struct {
		v    any
		typ  int
		want string
	}{
		{[]any{map[string]any{"text": "你好", "type": "text"}}, 1, "你好"},
		{float64(42), 2, "42"},
		{"选项A", 3, "选项A"},
		{[]any{"红", "蓝"}, 4, "红, 蓝"},
		{float64(1765958400000), 5, time.UnixMilli(1765958400000).Format("2006-01-02 15:04")},
		{true, 7, "✓"},
		{false, 7, ""},
		{[]any{map[string]any{"name": "张三", "id": "ou_1"}}, 11, "张三"},
		{map[string]any{"text": "官网", "link": "https://example.com"}, 15, "[官网](https://example.com)"},
		{[]any{map[string]any{"name": "报告.pdf", "file_token": "ft1"}}, 17, "[附件: 报告.pdf]"},
		{[]any{map[string]any{"record_ids": []any{"rec1", "rec2"}}}, 21, "rec1, rec2"},
		{map[string]any{"type": float64(1), "value": []any{"计算结果"}}, 20, "计算结果"},
		{map[string]any{"full_address": "北京市海淀区"}, 22, "北京市海淀区"},
		{nil, 1, ""},
		{"13800000000", 13, "13800000000"},
		{float64(1765958400000), 1001, time.UnixMilli(1765958400000).Format("2006-01-02 15:04")},
	}
	for i, c := range cases {
		if got := FieldValueToText(c.v, c.typ); got != c.want {
			t.Errorf("case %d: FieldValueToText(%v,%d) = %q, want %q", i, c.v, c.typ, got, c.want)
		}
	}
}

func TestBitableToMarkdown(t *testing.T) {
	md := BitableToMarkdown("项目表", []BitableTable{
		{
			Name:   "任务",
			Fields: []BitableField{{Name: "名称", Type: 1}, {Name: "负责人", Type: 11}, {Name: "附件", Type: 17}},
			Records: []map[string]any{
				{"名称": []any{map[string]any{"text": "写|文档"}}, "负责人": []any{map[string]any{"name": "李四"}}, "附件": []any{map[string]any{"name": "a.png"}}},
				{"名称": "空负责人行"},
			},
		},
		{Name: "空表", Fields: []BitableField{{Name: "x", Type: 1}}},
	})
	for _, want := range []string{"# 项目表", "## 任务", "| 名称 | 负责人 | 附件 |", `写\|文档`, "李四", "[附件: a.png]", "## 空表", "（无记录）"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
	if got := BitableToMarkdown("", nil); !strings.Contains(got, "（无数据表）") {
		t.Errorf("empty = %q", got)
	}
}

func TestCollectPages(t *testing.T) {
	pages := map[string]struct {
		items   []int
		next    string
		hasMore bool
	}{
		"":   {[]int{1, 2}, "t2", true},
		"t2": {[]int{3}, "t3", true},
		"t3": {[]int{4, 5}, "", false},
	}
	fetch := func(tok string) ([]int, string, bool, error) {
		p := pages[tok]
		return p.items, p.next, p.hasMore, nil
	}
	got, err := CollectPages(fetch, 0)
	if err != nil || len(got) != 5 || got[4] != 5 {
		t.Errorf("CollectPages = %v, %v", got, err)
	}
	got, err = CollectPages(fetch, 3)
	if err != nil || len(got) != 3 {
		t.Errorf("CollectPages limit = %v, %v", got, err)
	}
	// 错误透传 + 已收集部分返回。
	boom := errors.New("boom")
	got, err = CollectPages(func(tok string) ([]int, string, bool, error) {
		if tok == "t2" {
			return nil, "", false, boom
		}
		return []int{1}, "t2", true, nil
	}, 0)
	if !errors.Is(err, boom) || len(got) != 1 {
		t.Errorf("error case = %v, %v", got, err)
	}
	// token 不前进时防死循环。
	got, err = CollectPages(func(tok string) ([]int, string, bool, error) {
		return []int{9}, tok, true, nil
	}, 0)
	if err != nil || len(got) != 1 {
		t.Errorf("stuck token = %v, %v", got, err)
	}
}
