package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/listen"
	"github.com/BerBai/feishu-bridge-go/internal/policy"
	"github.com/BerBai/feishu-bridge-go/internal/usage"
)

type hookResult struct {
	Decision string         `json:"decision"`
	Reason   string         `json:"reason"`
	Payload  map[string]any `json:"payload"`
}

func cmdHookPoll(configPath string, args []string) int {
	fs := newFlagSet("hook-poll")
	addConfigFlag(fs, &configPath)
	stateDir := fs.String("state-dir", "", "hook 状态目录")
	staleSecs := fs.Int("stale-secs", 600, "wake 后未处理重试秒数")
	listenDownCooldown := fs.Int("listen-down-cooldown", 600, "listen 不在时告警冷却秒数")
	healthMaxAge := fs.Int("health-max-age", 120, "health 心跳最大年龄秒数")
	format := fs.String("format", "hatch", "hatch|json")
	dryRunFlag := fs.Bool("dry-run", false, "不写状态、不加 Get")
	if !parseFlags(fs, args) {
		return 2
	}
	if *format != "hatch" && *format != "json" {
		fmt.Fprintf(os.Stderr, "--format 只能是 hatch/json\n")
		return 2
	}
	dry := *dryRunFlag || os.Getenv("HATCH_HOOK_DRY_RUN") == "1"
	sd := *stateDir
	if sd == "" {
		sd = os.Getenv("STATE_DIR_OVERRIDE")
	}
	if sd == "" {
		sd = "~/hooks/state/feishu-inbox"
	}
	sd = expandHome(sd)
	cfg, err := config.Load(configPath)
	if err != nil {
		emitHook(*format, hookResult{Decision: "silent", Reason: "hook-poll 配置错误", Payload: map[string]any{}})
		fmt.Fprintf(os.Stderr, "hook-poll 配置错误: %v\n", err)
		return 0
	}
	if err := os.MkdirAll(sd, 0o755); err != nil {
		emitHook(*format, hookResult{Decision: "silent", Reason: "hook-poll 状态目录不可用", Payload: map[string]any{}})
		fmt.Fprintf(os.Stderr, "hook-poll 状态目录错误: %v\n", err)
		return 0
	}
	now := time.Now().Unix()
	if !listenAlive(cfg, *healthMaxAge) {
		lastWake := readIntFile(filepath.Join(sd, "listen_down_waked_at"))
		if now-lastWake > int64(*listenDownCooldown) {
			if !dry {
				_ = os.WriteFile(filepath.Join(sd, "listen_down_waked_at"), []byte(strconv.FormatInt(now, 10)), 0o644)
			}
			emitHook(*format, hookResult{Decision: "wake", Reason: "飞书监听进程不在", Payload: map[string]any{"event": "listen_restart_failed"}})
		} else {
			emitHook(*format, hookResult{Decision: "silent", Reason: "监听进程不在，10 分钟内已唤醒过 worker，等待恢复", Payload: map[string]any{}})
		}
		return 0
	}
	if !dry {
		_ = os.Remove(filepath.Join(sd, "listen_down_waked_at"))
	}
	seen := loadSeen(filepath.Join(sd, "seen.json"))
	inboxStore := inbox.New(cfg.Bridge.InboxPath, nil)
	records, err := inboxStore.ListNew()
	if err != nil {
		emitHook(*format, hookResult{Decision: "silent", Reason: "收件箱读取失败", Payload: map[string]any{}})
		fmt.Fprintf(os.Stderr, "hook-poll 读取收件箱失败: %v\n", err)
		return 0
	}
	if len(records) == 0 {
		emitHook(*format, hookResult{Decision: "silent", Reason: "无新消息", Payload: map[string]any{}})
		return 0
	}
	toWake, batchIDs, circuit, circuitLoop, immature := selectWakeRecords(cfg, records, seen, now, int64(*staleSecs))
	if len(toWake) == 0 {
		reason := "新消息都已唤起过处理"
		if immature {
			reason = "新消息批处理窗口未成熟"
		}
		emitHook(*format, hookResult{Decision: "silent", Reason: reason, Payload: map[string]any{}})
		return 0
	}
	if !dry {
		ensureGetReactions(cfg, inboxStore, toWake)
		for _, rec := range toWake {
			seen[rec.MessageID] = now
		}
		if err := saveSeen(filepath.Join(sd, "seen.json"), seen); err != nil {
			fmt.Fprintf(os.Stderr, "hook-poll 写 seen.json 失败: %v\n", err)
		}
	}
	ids := make([]string, 0, len(toWake))
	for _, rec := range toWake {
		ids = append(ids, rec.MessageID)
	}
	payload := map[string]any{"event": "new_messages", "message_ids": ids}
	if len(batchIDs) > 0 {
		payload["batch_ids"] = batchIDs
	}
	if circuit {
		payload["circuit_breaker"] = true
	}
	if circuitLoop {
		payload["circuit_loop"] = true
	}
	emitHook(*format, hookResult{Decision: "wake", Reason: fmt.Sprintf("飞书收到 %d 条新消息", len(ids)), Payload: payload})
	return 0
}

func emitHook(format string, result hookResult) {
	if result.Payload == nil {
		result.Payload = map[string]any{}
	}
	b, _ := json.Marshal(result)
	if format == "json" {
		fmt.Println(string(b))
		return
	}
	fmt.Printf("HATCH_HOOK_RESULT:%s\n", string(b))
}

func expandHome(path string) string {
	if path == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	if strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(path, "~/"))
	}
	return path
}

func listenAlive(cfg *config.Config, maxAge int) bool {
	raw, err := os.ReadFile(cfg.HealthPath())
	if err != nil {
		return false
	}
	var h listen.Health
	if err := json.Unmarshal(raw, &h); err != nil {
		return false
	}
	if h.PID <= 0 || h.WSState == "exiting" {
		return false
	}
	age := float64(time.Now().UnixNano())/1e9 - h.UpdatedAt
	return age >= 0 && age <= float64(maxAge)
}

func readIntFile(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	return n
}

func loadSeen(path string) map[string]int64 {
	seen := map[string]int64{}
	raw, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(raw, &seen)
	}
	return seen
}

func saveSeen(path string, seen map[string]int64) error {
	b, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func selectWakeRecords(cfg *config.Config, records []*inbox.Record, seen map[string]int64, now, staleSecs int64) ([]*inbox.Record, []string, bool, bool, bool) {
	type group struct {
		id      string
		records []*inbox.Record
		first   float64
		last    float64
	}
	var groups []*group
	byID := map[string]*group{}
	for _, rec := range records {
		key := rec.BatchID
		if rec.Kind == "card_action" || rec.Kind == "reaction" || key == "" {
			key = "single:" + rec.MessageID
		}
		g := byID[key]
		if g == nil {
			g = &group{id: rec.BatchID, first: rec.ReceivedAt, last: rec.ReceivedAt}
			byID[key] = g
			groups = append(groups, g)
		}
		g.records = append(g.records, rec)
		if rec.ReceivedAt < g.first {
			g.first = rec.ReceivedAt
		}
		if rec.ReceivedAt > g.last {
			g.last = rec.ReceivedAt
		}
	}
	quiet := float64(cfg.Batch.QuietMS) / 1000
	maxAge := float64(cfg.Batch.MaxMS) / 1000
	nowF := float64(now)
	var out []*inbox.Record
	batchSet := map[string]bool{}
	circuit := false
	circuitLoop := false
	immature := false
	for _, g := range groups {
		mature := true
		if g.id != "" {
			mature = nowF-g.last >= quiet || nowF-g.first >= maxAge
		}
		if !mature {
			immature = true
			continue
		}
		for _, rec := range g.records {
			seenAt := seen[rec.MessageID]
			if seenAt == 0 || now-seenAt > staleSecs {
				out = append(out, rec)
				if rec.BatchID != "" {
					batchSet[rec.BatchID] = true
				}
				if rec.Features != nil && rec.Features.CircuitBreaker {
					circuit = true
				}
				if rec.Features != nil && rec.Features.CircuitLoop {
					circuitLoop = true
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ReceivedAt < out[j].ReceivedAt })
	batchIDs := make([]string, 0, len(batchSet))
	for id := range batchSet {
		batchIDs = append(batchIDs, id)
	}
	sort.Strings(batchIDs)
	return out, batchIDs, circuit, circuitLoop, immature
}

func ensureGetReactions(cfg *config.Config, inboxStore *inbox.Store, records []*inbox.Record) {
	var targets []*inbox.Record
	for _, rec := range records {
		if rec.Kind == "message" && rec.ReactionID == "" && policy.DesignatedForStoredRecord(cfg, rec) {
			targets = append(targets, rec)
		}
	}
	if len(targets) == 0 {
		return
	}
	tracker, err := usage.Open(cfg.UsagePath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "hook-poll usage 初始化失败: %v\n", err)
		return
	}
	client := feishu.New(cfg, tracker)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	for _, rec := range targets {
		rid, err := client.AddReaction(ctx, rec.MessageID, "Get")
		if err != nil {
			fmt.Fprintf(os.Stderr, "hook-poll Get 失败 %s: %s\n", rec.MessageID, feishu.Sanitize(err.Error()))
			continue
		}
		effective, found, err := inboxStore.SetReactionID(rec.MessageID, rid)
		if err == nil && found && effective != "" && effective != rid {
			_ = client.RemoveReaction(ctx, rec.MessageID, rid)
		}
	}
}
