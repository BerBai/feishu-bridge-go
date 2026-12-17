package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
)

func writeTestConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := "feishu:\n  app_id: cli_test\n  app_secret: secret_test\nbridge:\n  inbox_path: ./data/inbox.jsonl\n  allow_open_ids: [ou_owner]\n  self_open_id: ou_bot\n  self_name: 小满\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProgressAndHeartbeatCommands(t *testing.T) {
	cfgPath := writeTestConfig(t)
	dir := filepath.Dir(cfgPath)
	store, err := streamstate.Open(filepath.Join(dir, "data", "streams.json"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Create("oc_test", "om_inbox", "om_stream", "命令测试", json.RawMessage(`{"schema":"2.0"}`), "h0")
	if err != nil {
		t.Fatal(err)
	}

	if code := run([]string{"--config", cfgPath, "progress", "--stream", st.ID, "--round", "3", "--phase", "tool", "--detail", "查排期", "--text", "里程碑正文", "--quiet-until", "900"}); code != 0 {
		t.Fatalf("progress 应成功，exit=%d", code)
	}
	got, ok := store.Get(st.ID)
	if !ok {
		t.Fatal("stream 丢失")
	}
	if got.Round != 3 || got.Phase != "tool" || got.Detail != "查排期" || got.ProgressText != "里程碑正文" {
		t.Fatalf("progress 字段未更新: %+v", got)
	}
	if got.QuietUntil <= got.LastProgressAt {
		t.Fatalf("quiet-until 未生效: quiet=%v progress=%v", got.QuietUntil, got.LastProgressAt)
	}
	// progress enqueued a stream_update card.
	raw, err := os.ReadFile(filepath.Join(dir, "data", "outbox.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw[:len(raw)-1]) && len(raw) == 0 {
		t.Fatal("outbox 应有条目")
	}
	var rec map[string]any
	line := raw
	if i := len(line) - 1; i >= 0 && line[i] == '\n' {
		line = line[:i]
	}
	if err := json.Unmarshal(line, &rec); err != nil {
		t.Fatalf("outbox 条目解析失败: %v", err)
	}
	if rec["kind"] != "stream_update" || rec["stream_id"] != st.ID {
		t.Fatalf("outbox 条目不对: %v", rec)
	}

	if code := run([]string{"--config", cfgPath, "heartbeat", "--stream", st.ID}); code != 0 {
		t.Fatalf("heartbeat 应成功，exit=%d", code)
	}
	got2, _ := store.Get(st.ID)
	if got2.LastHeartbeatAt < got.LastHeartbeatAt {
		t.Fatal("heartbeat 应刷新心跳时间")
	}
	if got2.Round != 3 {
		t.Fatal("heartbeat 不应改轮次")
	}

	if code := run([]string{"--config", cfgPath, "progress", "--stream", "om_missing", "--round", "1"}); code == 0 {
		t.Fatal("不存在的 stream 应失败")
	}
	if code := run([]string{"--config", cfgPath, "heartbeat"}); code != 2 {
		t.Fatalf("缺 --stream 应 exit 2，got %d", code)
	}
}
