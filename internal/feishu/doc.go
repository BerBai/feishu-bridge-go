package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	larkdocx "github.com/larksuite/oapi-sdk-go/v3/service/docx/v1"
	larkwiki "github.com/larksuite/oapi-sdk-go/v3/service/wiki/v2"
)

// DocPermissionError 权限类错误（scope 未开通/未发布/无文档访问权）。
func IsPermissionError(err error) bool {
	code := ErrorCode(err)
	switch code {
	case 99991672, 99991679, 99991668, 99991663, 230027, 1061002, 1061004:
		return true
	}
	if err != nil {
		m := strings.ToLower(err.Error())
		if strings.Contains(m, "permission") || strings.Contains(m, "scope") || strings.Contains(m, "no permission") {
			return true
		}
	}
	return false
}

// DocTitle 读取 docx 文档标题。
func (c *Client) DocTitle(ctx context.Context, docID string) (string, error) {
	c.track("doc_get")
	req := larkdocx.NewGetDocumentReqBuilder().DocumentId(docID).Build()
	resp, err := c.sdk.Docx.Document.Get(ctx, req)
	if err != nil {
		return "", err
	}
	if !resp.Success() {
		return "", apiError(resp.Code, resp.Msg, resp.ApiResp.Header)
	}
	if resp.Data == nil || resp.Data.Document == nil {
		return "", fmt.Errorf("文档信息为空")
	}
	return deref(resp.Data.Document.Title), nil
}

// DocBlocks 分页拉取 docx 全部 Block（文档顺序）。
func (c *Client) DocBlocks(ctx context.Context, docID string) ([]*larkdocx.Block, error) {
	var out []*larkdocx.Block
	pageToken := ""
	for {
		c.track("doc_blocks")
		b := larkdocx.NewListDocumentBlockReqBuilder().DocumentId(docID).PageSize(500)
		if pageToken != "" {
			b = b.PageToken(pageToken)
		}
		resp, err := c.sdk.Docx.DocumentBlock.List(ctx, b.Build())
		if err != nil {
			return nil, err
		}
		if !resp.Success() {
			return nil, apiError(resp.Code, resp.Msg, resp.ApiResp.Header)
		}
		if resp.Data != nil {
			out = append(out, resp.Data.Items...)
			if resp.Data.HasMore == nil || !*resp.Data.HasMore {
				break
			}
			pageToken = deref(resp.Data.PageToken)
			if pageToken == "" {
				break
			}
		} else {
			break
		}
		if len(out) > 20000 {
			return out, fmt.Errorf("文档块数超过 20000，已截断返回前 %d 块", len(out))
		}
	}
	return out, nil
}

// WikiNodeInfo wiki 节点解析结果。
type WikiNodeInfo struct {
	ObjType  string
	ObjToken string
	Title    string
}

// WikiNode 用 wiki v2 get_node 解析节点。
func (c *Client) WikiNode(ctx context.Context, token string) (*WikiNodeInfo, error) {
	c.track("wiki_get_node")
	req := larkwiki.NewGetNodeSpaceReqBuilder().Token(token).Build()
	resp, err := c.sdk.Wiki.Space.GetNode(ctx, req)
	if err != nil {
		return nil, err
	}
	if !resp.Success() {
		return nil, apiError(resp.Code, resp.Msg, resp.ApiResp.Header)
	}
	if resp.Data == nil || resp.Data.Node == nil {
		return nil, fmt.Errorf("wiki 节点为空")
	}
	n := resp.Data.Node
	return &WikiNodeInfo{ObjType: deref(n.ObjType), ObjToken: deref(n.ObjToken), Title: deref(n.Title)}, nil
}

func (c *Client) tenantToken(ctx context.Context) (string, error) {
	payload, _ := json.Marshal(map[string]string{"app_id": c.cfg.Feishu.AppID, "app_secret": c.cfg.Feishu.AppSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.cfg.Feishu.Domain, "/")+"/open-apis/auth/v3/tenant_access_token/internal",
		strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var parsed struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("解析 tenant_access_token 响应失败: %w", err)
	}
	if parsed.Code != 0 {
		return "", apiError(parsed.Code, parsed.Msg, resp.Header)
	}
	if parsed.TenantAccessToken == "" {
		return "", fmt.Errorf("tenant_access_token 为空")
	}
	return parsed.TenantAccessToken, nil
}

func (c *Client) rawGet(ctx context.Context, path string) ([]byte, error) {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.cfg.Feishu.Domain, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, err
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.Unmarshal(body, &env)
	if env.Code != 0 {
		return nil, apiError(env.Code, env.Msg, resp.Header)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, Sanitize(string(body[:min(len(body), 200)])))
	}
	return body, nil
}

// SheetMeta 一个工作表的元信息。
type SheetMeta struct {
	SheetID     string
	Title       string
	RowCount    int
	ColumnCount int
}

// SpreadsheetTitleAndSheets 读电子表格标题与工作表清单（sheets v2 metainfo）。
func (c *Client) SpreadsheetTitleAndSheets(ctx context.Context, token string) (string, []SheetMeta, error) {
	c.track("sheet_metainfo")
	body, err := c.rawGet(ctx, "/open-apis/sheets/v2/spreadsheets/"+url.PathEscape(token)+"/metainfo")
	if err != nil {
		return "", nil, err
	}
	var parsed struct {
		Data struct {
			Properties struct {
				Title string `json:"title"`
			} `json:"properties"`
			Sheets []struct {
				SheetID     string `json:"sheetId"`
				Title       string `json:"title"`
				RowCount    int    `json:"rowCount"`
				ColumnCount int    `json:"columnCount"`
				Hidden      bool   `json:"hidden"`
			} `json:"sheets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", nil, fmt.Errorf("解析电子表格元信息失败: %w", err)
	}
	var out []SheetMeta
	for _, s := range parsed.Data.Sheets {
		out = append(out, SheetMeta{SheetID: s.SheetID, Title: s.Title, RowCount: s.RowCount, ColumnCount: s.ColumnCount})
	}
	return parsed.Data.Properties.Title, out, nil
}

// SheetValues 读一个工作表的单元格值（A1 范围，ToString 渲染）。
func (c *Client) SheetValues(ctx context.Context, token, sheetID string, rows, cols int) ([][]string, error) {
	c.track("sheet_values")
	if rows < 1 {
		rows = 1
	}
	if rows > 1000 {
		rows = 1000
	}
	if cols < 1 {
		cols = 1
	}
	if cols > 100 {
		cols = 100
	}
	colName := ""
	n := cols
	for n > 0 {
		n--
		colName = string(rune('A'+n%26)) + colName
		n /= 26
	}
	rng := fmt.Sprintf("%s!A1:%s%d", sheetID, colName, rows)
	path := "/open-apis/sheets/v2/spreadsheets/" + url.PathEscape(token) + "/values/" + url.PathEscape(rng) + "?valueRenderOption=ToString"
	body, err := c.rawGet(ctx, path)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Data struct {
			ValueRange struct {
				Values [][]any `json:"values"`
			} `json:"valueRange"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析电子表格数据失败: %w", err)
	}
	out := make([][]string, 0, len(parsed.Data.ValueRange.Values))
	for _, row := range parsed.Data.ValueRange.Values {
		r := make([]string, 0, len(row))
		for _, cell := range row {
			r = append(r, cellString(cell))
		}
		out = append(out, r)
	}
	return out, nil
}

func cellString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return fmt.Sprintf("%v", x)
	case bool:
		return fmt.Sprintf("%v", x)
	case map[string]any:
		// 富文本/链接等结构：取 text 或 link 字段。
		if t, ok := x["text"].(string); ok {
			return t
		}
		if t, ok := x["link"].(string); ok {
			return t
		}
		b, _ := json.Marshal(x)
		return string(b)
	case []any:
		var parts []string
		for _, e := range x {
			parts = append(parts, cellString(e))
		}
		return strings.Join(parts, "")
	default:
		return fmt.Sprintf("%v", x)
	}
}
