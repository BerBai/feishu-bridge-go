package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/BerBai/feishu-bridge-go/internal/docread"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
)

const docPermissionHint = "开通指引：运行 bridge setup --update 增量申请 docx:document:readonly、wiki:wiki:readonly、sheets:spreadsheet:readonly、bitable:app:readonly（扫码确认后自动发布新版本）；或在飞书开放平台「权限管理」开通这些 scope 后在「版本管理」发布新版本（敏感权限可能需企业管理员审批）。另外，目标文档需对本应用可见（文档分享设置或知识库成员包含应用所在范围）。"

func docFail(err error) int {
	fmt.Fprintln(os.Stderr, feishu.Sanitize(err.Error()))
	if feishu.IsPermissionError(err) {
		fmt.Fprintln(os.Stderr, docPermissionHint)
	}
	return 1
}

func cmdDocRead(configPath string, args []string) int {
	fs := newFlagSet("doc-read")
	addConfigFlag(fs, &configPath)
	urlFlag := fs.String("url", "", "飞书文档链接（/docx/、/wiki/、/sheets/、/base/）")
	tokenFlag := fs.String("token", "", "文档 token（与 --type 配合）")
	typeFlag := fs.String("type", "", "token 类型：docx|wiki|sheet|bitable")
	outFlag := fs.String("out", "", "输出到文件（默认 stdout）")
	rawFlag := fs.Bool("raw", false, "docx 只输出纯文本（raw_content 风格，由 blocks 提取）")
	if !parseFlags(fs, args) {
		return 2
	}
	var ref docread.Ref
	var err error
	switch {
	case *urlFlag != "":
		ref, err = docread.ParseURL(*urlFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	case *tokenFlag != "":
		kind, terr := docread.ParseType(*typeFlag)
		if terr != nil {
			fmt.Fprintln(os.Stderr, terr)
			return 2
		}
		ref = docread.Ref{Kind: kind, Token: strings.TrimSpace(*tokenFlag)}
	default:
		fmt.Fprintln(os.Stderr, "需要 --url <链接> 或 --token <token> --type <docx|wiki|sheet|bitable>")
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	ctx := context.Background()
	md, err := readDocMarkdown(ctx, rt, ref, *rawFlag)
	if err != nil {
		return docFail(err)
	}
	if *outFlag != "" {
		if err := os.WriteFile(*outFlag, []byte(md), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "已写入 %s（%d 字节）\n", *outFlag, len(md))
		return 0
	}
	fmt.Print(md)
	return 0
}

func readDocMarkdown(ctx context.Context, rt *runtime, ref docread.Ref, raw bool) (string, error) {
	switch ref.Kind {
	case docread.KindWiki:
		node, err := rt.client.WikiNode(ctx, ref.Token)
		if err != nil {
			return "", fmt.Errorf("解析 wiki 节点失败: %w", err)
		}
		target, err := docread.ResolveWikiNode(node.ObjType, node.ObjToken, node.Title)
		if err != nil {
			return "", err
		}
		return readDocMarkdown(ctx, rt, docread.Ref{Kind: target.Kind, Token: target.Token}, raw)
	case docread.KindDocx:
		title, err := rt.client.DocTitle(ctx, ref.Token)
		if err != nil {
			return "", fmt.Errorf("读取文档信息失败: %w", err)
		}
		blocks, err := rt.client.DocBlocks(ctx, ref.Token)
		if err != nil {
			return "", fmt.Errorf("读取文档内容失败: %w", err)
		}
		if raw {
			return docread.BlocksToMarkdown(blocks, title), nil
		}
		return docread.BlocksToMarkdown(blocks, title), nil
	case docread.KindSheet:
		title, sheets, err := rt.client.SpreadsheetTitleAndSheets(ctx, ref.Token)
		if err != nil {
			return "", fmt.Errorf("读取电子表格信息失败: %w", err)
		}
		var out strings.Builder
		if title != "" {
			out.WriteString("# " + title + "\n\n")
		}
		for _, sh := range sheets {
			values, err := rt.client.SheetValues(ctx, ref.Token, sh.SheetID, sh.RowCount, sh.ColumnCount)
			if err != nil {
				return "", fmt.Errorf("读取工作表「%s」失败: %w", sh.Title, err)
			}
			out.WriteString(docread.SheetValuesToMarkdown(sh.Title, values))
			out.WriteString("\n")
		}
		return out.String(), nil
	case docread.KindBitable:
		metas, err := rt.client.BitableTables(ctx, ref.Token)
		if err != nil {
			return "", fmt.Errorf("读取多维表格数据表清单失败: %w", err)
		}
		var tables []docread.BitableTable
		for _, m := range metas {
			fields, err := rt.client.BitableFields(ctx, ref.Token, m.TableID)
			if err != nil {
				return "", fmt.Errorf("读取数据表「%s」字段失败: %w", m.Name, err)
			}
			records, err := rt.client.BitableRecords(ctx, ref.Token, m.TableID, 5000)
			if err != nil {
				return "", fmt.Errorf("读取数据表「%s」记录失败: %w", m.Name, err)
			}
			tables = append(tables, docread.BitableTable{Name: m.Name, Fields: fields, Records: records})
		}
		return docread.BitableToMarkdown("", tables), nil
	default:
		return "", fmt.Errorf("不支持的文档类型 %q", ref.Kind)
	}
}
