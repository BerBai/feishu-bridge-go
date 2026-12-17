package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/BerBai/feishu-bridge-go/internal/docread"
)

// BitableTableMeta 数据表元信息。
type BitableTableMeta struct {
	TableID string
	Name    string
}

type bitablePage struct {
	HasMore   bool   `json:"has_more"`
	PageToken string `json:"page_token"`
	Total     int    `json:"total"`
}

func (c *Client) bitableGet(ctx context.Context, path string, out any) error {
	body, err := c.rawGet(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("解析多维表格响应失败: %w", err)
	}
	return nil
}

// BitableTables 分页列出多维表格的全部数据表。
func (c *Client) BitableTables(ctx context.Context, appToken string) ([]BitableTableMeta, error) {
	return docread.CollectPages(func(pageToken string) ([]BitableTableMeta, string, bool, error) {
		c.track("bitable_tables")
		path := "/open-apis/bitable/v1/apps/" + url.PathEscape(appToken) + "/tables?page_size=100"
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}
		var parsed struct {
			Data struct {
				bitablePage
				Items []struct {
					TableID string `json:"table_id"`
					Name    string `json:"name"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := c.bitableGet(ctx, path, &parsed); err != nil {
			return nil, "", false, err
		}
		out := make([]BitableTableMeta, 0, len(parsed.Data.Items))
		for _, it := range parsed.Data.Items {
			out = append(out, BitableTableMeta{TableID: it.TableID, Name: it.Name})
		}
		return out, parsed.Data.PageToken, parsed.Data.HasMore, nil
	}, 0)
}

// BitableFields 分页列出一张数据表的字段定义（保持返回顺序）。
func (c *Client) BitableFields(ctx context.Context, appToken, tableID string) ([]docread.BitableField, error) {
	return docread.CollectPages(func(pageToken string) ([]docread.BitableField, string, bool, error) {
		c.track("bitable_fields")
		path := "/open-apis/bitable/v1/apps/" + url.PathEscape(appToken) + "/tables/" + url.PathEscape(tableID) + "/fields?page_size=100"
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}
		var parsed struct {
			Data struct {
				bitablePage
				Items []struct {
					FieldName string `json:"field_name"`
					Type      int    `json:"type"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := c.bitableGet(ctx, path, &parsed); err != nil {
			return nil, "", false, err
		}
		out := make([]docread.BitableField, 0, len(parsed.Data.Items))
		for _, it := range parsed.Data.Items {
			out = append(out, docread.BitableField{Name: it.FieldName, Type: it.Type})
		}
		return out, parsed.Data.PageToken, parsed.Data.HasMore, nil
	}, 0)
}

// BitableRecords 分页拉取一张数据表的记录（上限 maxRecords，<=0 不限）。
func (c *Client) BitableRecords(ctx context.Context, appToken, tableID string, maxRecords int) ([]map[string]any, error) {
	return docread.CollectPages(func(pageToken string) ([]map[string]any, string, bool, error) {
		c.track("bitable_records")
		path := "/open-apis/bitable/v1/apps/" + url.PathEscape(appToken) + "/tables/" + url.PathEscape(tableID) + "/records?page_size=500"
		if pageToken != "" {
			path += "&page_token=" + url.QueryEscape(pageToken)
		}
		var parsed struct {
			Data struct {
				bitablePage
				Items []struct {
					Fields map[string]any `json:"fields"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := c.bitableGet(ctx, path, &parsed); err != nil {
			return nil, "", false, err
		}
		out := make([]map[string]any, 0, len(parsed.Data.Items))
		for _, it := range parsed.Data.Items {
			out = append(out, it.Fields)
		}
		return out, parsed.Data.PageToken, parsed.Data.HasMore, nil
	}, maxRecords)
}
