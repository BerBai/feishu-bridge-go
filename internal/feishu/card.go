package feishu

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type Button struct {
	Label string
	Value string
	Type  string
}

type CardOptions struct {
	Title         string
	Markdown      string
	Headers       []string
	Rows          [][]string
	MarkdownAfter string
	Buttons       []Button
	Template      string
}

func BuildCard(opts CardOptions) (map[string]any, error) {
	if len(opts.Rows) > 0 && len(opts.Headers) == 0 {
		return nil, fmt.Errorf("表格行需要表头（headers 不能为空）")
	}
	var elements []any
	if strings.TrimSpace(opts.Markdown) != "" {
		elements = append(elements, map[string]any{"tag": "markdown", "content": opts.Markdown})
	}
	if len(opts.Headers) > 0 {
		table, err := buildTable(opts.Headers, opts.Rows)
		if err != nil {
			return nil, err
		}
		elements = append(elements, table)
	}
	if strings.TrimSpace(opts.MarkdownAfter) != "" {
		elements = append(elements, map[string]any{"tag": "markdown", "content": opts.MarkdownAfter})
	}
	for i, b := range opts.Buttons {
		if strings.TrimSpace(b.Label) == "" {
			return nil, fmt.Errorf("按钮 %d 缺少 label", i+1)
		}
		typ := b.Type
		if typ == "" {
			typ = "default"
		}
		value := b.Value
		if value == "" {
			value = b.Label
		}
		elements = append(elements, map[string]any{
			"tag":        "button",
			"element_id": fmt.Sprintf("bridge_button_%d", i+1),
			"text":       map[string]any{"tag": "plain_text", "content": b.Label},
			"type":       typ,
			"behaviors": []any{map[string]any{
				"type":  "callback",
				"value": map[string]any{"action": value},
			}},
		})
	}
	if len(elements) == 0 {
		return nil, fmt.Errorf("卡片至少需要 markdown、表格或按钮之一（内容不能为空）")
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"update_multi": true},
		"body":   map[string]any{"elements": elements},
	}
	if strings.TrimSpace(opts.Title) != "" {
		template := opts.Template
		if template == "" {
			template = "blue"
		}
		card["header"] = map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": opts.Title},
			"template": template,
		}
	}
	if _, err := marshalCard(card); err != nil {
		return nil, err
	}
	return card, nil
}

func BuildCardTable(title string, headers []string, rows [][]string) (map[string]any, error) {
	if title == "" {
		title = "表格"
	}
	return BuildCard(CardOptions{Title: title, Headers: headers, Rows: rows})
}

func buildTable(headers []string, rows [][]string) (map[string]any, error) {
	if len(headers) == 0 {
		return nil, fmt.Errorf("表格至少需要一列（headers 不能为空）")
	}
	columns := make([]any, 0, len(headers))
	for i, h := range headers {
		columns = append(columns, map[string]any{
			"name": fmt.Sprintf("col_%d", i), "display_name": h, "data_type": "text",
		})
	}
	bodyRows := make([]any, 0, len(rows))
	for _, row := range rows {
		if len(row) != len(headers) {
			return nil, fmt.Errorf("表格行长度 %d 与列数 %d 不一致: %v", len(row), len(headers), row)
		}
		m := map[string]any{}
		for i, v := range row {
			m[fmt.Sprintf("col_%d", i)] = v
		}
		bodyRows = append(bodyRows, m)
	}
	pageSize := len(bodyRows)
	if pageSize < 1 {
		pageSize = 1
	}
	if pageSize > 10 {
		pageSize = 10
	}
	return map[string]any{
		"tag": "table", "page_size": pageSize, "row_height": "low",
		"header_style": map[string]any{"background_style": "grey", "bold": true, "lines": 1},
		"columns":      columns, "rows": bodyRows,
	}, nil
}

type Extracted struct {
	Text      string
	ImageKey  string
	FileKey   string
	FileName  string
	ImageKeys []string
}

func ExtractContent(msgType, rawContent string) Extracted {
	var content any
	if err := json.Unmarshal([]byte(rawContent), &content); err != nil {
		content = map[string]any{}
	}
	m, _ := content.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	out := Extracted{}
	switch msgType {
	case "text":
		out.Text = asString(m["text"])
	case "post":
		out.Text, out.ImageKeys = PostToTextAndImages(m)
	case "image":
		out.ImageKey = asString(m["image_key"])
	case "file", "audio", "media", "video":
		out.FileKey = asString(m["file_key"])
		out.FileName = asString(m["file_name"])
	case "merge_forward", "merged_forward":
		out.Text = "[合并转发的聊天记录]"
	case "interactive":
		out.Text, out.ImageKeys = CardToText(m)
	}
	return out
}

func asString(v any) string {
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
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case map[string]any:
		if d, ok := x["data"]; ok {
			return asString(d)
		}
		b, _ := json.Marshal(x)
		return string(b)
	default:
		return fmt.Sprint(x)
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func PostToText(post map[string]any) string {
	text, _ := PostToTextAndImages(post)
	return text
}

// PostToTextAndImages 把 post 富文本转纯文本，并收集内嵌图片的 image_key
// （文本中仍以 [图片] 占位，调用方据 keys 下载附件）。
func PostToTextAndImages(post map[string]any) (string, []string) {
	if post == nil {
		return "", nil
	}
	if inner := asMap(post["post"]); inner != nil {
		post = inner
	}
	var block map[string]any
	for _, locale := range []string{"zh_cn", "en_us"} {
		if b := asMap(post[locale]); b != nil {
			block = b
			break
		}
	}
	if block == nil {
		if _, ok := post["content"].([]any); ok {
			block = post
		}
	}
	if block == nil {
		keys := make([]string, 0, len(post))
		for k := range post {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if b := asMap(post[k]); b != nil {
				block = b
				break
			}
		}
	}
	if block == nil {
		return "", nil
	}
	var imageKeys []string
	var lines []string
	for _, paraAny := range asSlice(block["content"]) {
		var segs strings.Builder
		for _, elAny := range asSlice(paraAny) {
			el := asMap(elAny)
			if el == nil {
				continue
			}
			switch asString(el["tag"]) {
			case "text", "md":
				// md 是整篇 Markdown（send-post 发出的形态，content_v2 保留原文）；
				// 读回来时原样保留，其他 Bot 拿到的是干净 Markdown。
				segs.WriteString(asString(el["text"]))
			case "code_block":
				segs.WriteString("```" + strings.ToLower(asString(el["language"])) + "\n" + asString(el["text"]) + "\n```")
			case "hr":
				segs.WriteString("---")
			case "a":
				if t := asString(el["text"]); t != "" {
					segs.WriteString(t)
				} else {
					segs.WriteString(asString(el["href"]))
				}
			case "at":
				id := asString(el["user_id"])
				if id == "" {
					id = asString(el["text"])
				}
				segs.WriteString("@" + id)
			case "img":
				segs.WriteString("[图片]")
				if k := asString(el["image_key"]); k != "" {
					imageKeys = append(imageKeys, k)
				}
			}
		}
		lines = append(lines, segs.String())
	}
	body := strings.TrimSpace(strings.Join(lines, "\n"))
	title := strings.TrimSpace(asString(block["title"]))
	if title != "" {
		return strings.TrimSpace(title + "\n" + body), imageKeys
	}
	return body, imageKeys
}

func cardTextObj(v any) string {
	if m := asMap(v); m != nil {
		return asString(m["content"])
	}
	return asString(v)
}

func dslSegmentsToText(segments any, imageKeys *[]string) string {
	var parts strings.Builder
	for _, segAny := range asSlice(segments) {
		seg := asMap(segAny)
		if seg == nil {
			continue
		}
		tag := asString(seg["tag"])
		prop := asMap(seg["property"])
		if prop == nil {
			prop = map[string]any{}
		}
		switch tag {
		case "br":
			parts.WriteString("\n")
		case "plain_text", "lark_md":
			parts.WriteString(asString(prop["content"]))
		case "list":
			for _, itemAny := range asSlice(prop["items"]) {
				item := asMap(itemAny)
				if item == nil {
					continue
				}
				text := dslSegmentsToText(item["elements"], imageKeys)
				if asString(item["type"]) == "ol" {
					parts.WriteString(fmt.Sprintf("%s. %s\n", asString(item["order"]), text))
				} else {
					parts.WriteString("- " + text + "\n")
				}
			}
		case "a":
			text := dslSegmentsToText(prop["elements"], imageKeys)
			if text == "" {
				text = asString(prop["content"])
			}
			if text == "" {
				text = asString(prop["href"])
			}
			parts.WriteString(text)
		default:
			if _, ok := prop["elements"].([]any); ok {
				parts.WriteString(dslSegmentsToText(prop["elements"], imageKeys))
			} else if s, ok := prop["content"].(string); ok {
				parts.WriteString(s)
			}
		}
	}
	return parts.String()
}

func dslImgKey(prop map[string]any) string {
	for _, key := range []string{"img_key", "image_key", "imgKey", "origin_key"} {
		if s := asString(prop[key]); s != "" {
			if _, isMap := prop[key].(map[string]any); !isMap {
				return s
			}
		}
		if nested := asMap(prop[key]); nested != nil {
			if s := dslImgKey(nested); s != "" {
				return s
			}
		}
	}
	return ""
}

func dslNodeToLines(node any, imageKeys *[]string) []string {
	m := asMap(node)
	if m == nil {
		return nil
	}
	tag := asString(m["tag"])
	prop := asMap(m["property"])
	if prop == nil {
		prop = map[string]any{}
	}
	var lines []string
	switch tag {
	case "markdown":
		text := dslSegmentsToText(prop["elements"], imageKeys)
		for _, s := range strings.Split(text, "\n") {
			if s = strings.TrimSpace(s); s != "" {
				lines = append(lines, s)
			}
		}
	case "table":
		columns := asSlice(prop["columns"])
		var names, headers []string
		for _, cAny := range columns {
			c := asMap(cAny)
			if c == nil {
				continue
			}
			names = append(names, asString(c["name"]))
			h := asString(c["displayName"])
			if h == "" {
				h = asString(c["display_name"])
			}
			if h == "" {
				h = asString(c["name"])
			}
			headers = append(headers, h)
		}
		if len(headers) > 0 {
			lines = append(lines, strings.Join(headers, " | "))
		}
		for _, rowAny := range asSlice(prop["rows"]) {
			row := asMap(rowAny)
			if row == nil {
				continue
			}
			var cells []string
			for _, n := range names {
				cells = append(cells, asString(row[n]))
			}
			lines = append(lines, strings.Join(cells, " | "))
		}
	case "img":
		if key := dslImgKey(prop); key != "" {
			*imageKeys = append(*imageKeys, key)
		}
		lines = append(lines, "[图片]")
	case "button":
		if text := strings.TrimSpace(dslSegmentsToText([]any{prop["text"]}, imageKeys)); text != "" {
			lines = append(lines, "[按钮："+text+"]")
		}
	case "div":
		if text := strings.TrimSpace(dslSegmentsToText([]any{prop["text"]}, imageKeys)); text != "" {
			lines = append(lines, text)
		}
		for _, fAny := range asSlice(prop["fields"]) {
			f := asMap(fAny)
			if f == nil {
				continue
			}
			if text := strings.TrimSpace(dslSegmentsToText([]any{f["text"]}, imageKeys)); text != "" {
				lines = append(lines, text)
			}
		}
	case "plain_text", "lark_md":
		if text := strings.TrimSpace(asString(prop["content"])); text != "" {
			lines = append(lines, text)
		}
	default:
		for _, sub := range asSlice(prop["elements"]) {
			lines = append(lines, dslNodeToLines(sub, imageKeys)...)
		}
		for _, colAny := range asSlice(prop["columns"]) {
			col := asMap(colAny)
			if col == nil {
				continue
			}
			cp := asMap(col["property"])
			for _, sub := range asSlice(cp["elements"]) {
				lines = append(lines, dslNodeToLines(sub, imageKeys)...)
			}
		}
		for _, sub := range asSlice(prop["actions"]) {
			lines = append(lines, dslNodeToLines(sub, imageKeys)...)
		}
	}
	return lines
}

func cardElementToText(el any, imageKeys *[]string) []string {
	if arr, ok := el.([]any); ok {
		var lines []string
		for _, sub := range arr {
			lines = append(lines, cardElementToText(sub, imageKeys)...)
		}
		return lines
	}
	m := asMap(el)
	if m == nil {
		return nil
	}
	if asMap(m["property"]) != nil && asString(m["tag"]) != "" {
		return dslNodeToLines(m, imageKeys)
	}
	var lines []string
	switch asString(m["tag"]) {
	case "markdown":
		if text := strings.TrimSpace(asString(m["content"])); text != "" {
			lines = append(lines, text)
		}
	case "div":
		if text := strings.TrimSpace(cardTextObj(m["text"])); text != "" {
			lines = append(lines, text)
		}
		for _, fAny := range asSlice(m["fields"]) {
			f := asMap(fAny)
			if f == nil {
				continue
			}
			if text := strings.TrimSpace(cardTextObj(f["text"])); text != "" {
				lines = append(lines, text)
			}
		}
	case "plain_text", "lark_md":
		if text := strings.TrimSpace(cardTextObj(m)); text != "" {
			lines = append(lines, text)
		}
	case "text":
		if text := strings.TrimSpace(asString(m["text"])); text != "" {
			lines = append(lines, text)
		}
	case "a":
		text := strings.TrimSpace(asString(m["text"]))
		if text == "" {
			text = strings.TrimSpace(asString(m["href"]))
		}
		if text != "" {
			lines = append(lines, text)
		}
	case "at":
		id := asString(m["user_id"])
		if id == "" {
			id = asString(m["text"])
		}
		lines = append(lines, "@"+id)
	case "table":
		columns := asSlice(m["columns"])
		var names, headers []string
		for _, cAny := range columns {
			c := asMap(cAny)
			if c == nil {
				continue
			}
			names = append(names, asString(c["name"]))
			h := asString(c["display_name"])
			if h == "" {
				h = asString(c["name"])
			}
			headers = append(headers, h)
		}
		if len(headers) > 0 {
			lines = append(lines, strings.Join(headers, " | "))
		}
		for _, rowAny := range asSlice(m["rows"]) {
			row := asMap(rowAny)
			if row == nil {
				continue
			}
			var cells []string
			for _, n := range names {
				cells = append(cells, asString(row[n]))
			}
			lines = append(lines, strings.Join(cells, " | "))
		}
	case "img":
		key := asString(m["img_key"])
		if key == "" {
			key = asString(m["image_key"])
		}
		if key != "" {
			*imageKeys = append(*imageKeys, key)
		}
		if alt := strings.TrimSpace(cardTextObj(m["alt"])); alt != "" {
			lines = append(lines, "[图片："+alt+"]")
		} else {
			lines = append(lines, "[图片]")
		}
	case "note", "form":
		for _, sub := range asSlice(m["elements"]) {
			lines = append(lines, cardElementToText(sub, imageKeys)...)
		}
	case "column_set":
		for _, colAny := range asSlice(m["columns"]) {
			col := asMap(colAny)
			if col == nil {
				continue
			}
			for _, sub := range asSlice(col["elements"]) {
				lines = append(lines, cardElementToText(sub, imageKeys)...)
			}
		}
	case "action":
		for _, sub := range asSlice(m["actions"]) {
			lines = append(lines, cardElementToText(sub, imageKeys)...)
		}
	case "button":
		if text := strings.TrimSpace(cardTextObj(m["text"])); text != "" {
			lines = append(lines, "[按钮："+text+"]")
		}
	}
	return lines
}

func CardToText(card map[string]any) (string, []string) {
	if card == nil {
		return "", nil
	}
	if raw, ok := card["json_card"].(string); ok {
		var attachKeys []string
		attach := asMap(card["json_attachment"])
		images := asMap(attach["images"])
		imageIDs := make([]string, 0, len(images))
		for id := range images {
			imageIDs = append(imageIDs, id)
		}
		sort.Strings(imageIDs)
		for _, id := range imageIDs {
			info := asMap(images[id])
			if key := asString(info["origin_key"]); key != "" {
				attachKeys = append(attachKeys, key)
			}
		}
		var inner map[string]any
		if err := json.Unmarshal([]byte(raw), &inner); err != nil {
			return "", nil
		}
		text, keys := CardToText(inner)
		if len(keys) == 0 && strings.Contains(text, "[图片") {
			keys = attachKeys
		}
		return text, keys
	}
	var imageKeys []string
	var lines []string
	header := asMap(card["header"])
	if header != nil {
		if hp := asMap(header["property"]); hp != nil {
			titleNode := asMap(hp["title"])
			tp := asMap(titleNode["property"])
			if title := strings.TrimSpace(asString(tp["content"])); title != "" {
				lines = append(lines, title)
			}
		} else if title := strings.TrimSpace(cardTextObj(header["title"])); title != "" {
			lines = append(lines, title)
		}
	}
	if title, ok := card["title"].(string); ok && strings.TrimSpace(title) != "" {
		lines = append(lines, strings.TrimSpace(title))
	}
	body := asMap(card["body"])
	var elements []any
	if bp := asMap(body["property"]); bp != nil {
		elements = asSlice(bp["elements"])
	} else {
		elements = asSlice(body["elements"])
		if len(elements) == 0 {
			elements = asSlice(card["elements"])
		}
	}
	for _, el := range elements {
		lines = append(lines, cardElementToText(el, &imageKeys)...)
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), imageKeys
}
