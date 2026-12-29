package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/setup"
)

// expectedScriptVersion is the marker version shipped in
// scripts/listen-watchdog.sh and scripts/run_listen.sh. Bump it (and
// the markers) whenever either script changes behavior, so doctor can
// flag a stale deployed copy — a peer bot ran an old adapted watchdog
// without version-drift repull and nothing surfaced it (2026-12-28).
const expectedScriptVersion = 4

var scriptVersionRe = regexp.MustCompile(`(?m)^# bridge-(?:watchdog|run-listen)-version: (\d+)\s*$`)

// scriptVersion extracts the marker version; 0 means no marker (a
// pre-marker or hand-adapted copy).
func scriptVersion(content string) int {
	m := scriptVersionRe.FindStringSubmatch(content)
	if m == nil {
		return 0
	}
	v, _ := strconv.Atoi(m[1])
	return v
}

// deployedScriptPath resolves which copy of a repo script to check:
// an explicit env override (the copy cron actually runs) wins, else
// the copy next to the running binary (<repo>/scripts/...).
func deployedScriptPath(envKey, name string) string {
	if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Join(filepath.Dir(exe), "..", "scripts", name)
}

func printWatchdogScripts() {
	for _, s := range []struct{ env, name string }{
		{"BRIDGE_WATCHDOG_SCRIPT", "listen-watchdog.sh"},
		{"BRIDGE_RUN_LISTEN_SCRIPT", "run_listen.sh"},
	} {
		path := deployedScriptPath(s.env, s.name)
		raw, err := os.ReadFile(path)
		if err != nil {
			fmt.Printf("watchdog_script %s: 读取失败 %v（cron 实际跑的是别处副本时，设 %s 指向它再跑 doctor）\n", path, err, s.env)
			continue
		}
		v := scriptVersion(string(raw))
		fmt.Printf("watchdog_script %s version=%d\n", path, v)
		if v < expectedScriptVersion {
			fmt.Printf("警告: %s 过旧（version=%d，仓内应为 %d，无版本标记按 0 计）。git pull 后把仓内 scripts/%s 同步到 cron 实际执行的副本，否则版本漂移重拉/虚拟机替换立即拉起等保活逻辑不生效\n", s.name, v, expectedScriptVersion, s.name)
		}
	}
}

// printWatchdogLastRun shows how long ago the watchdog script body
// actually executed (it rewrites watchdog_last_run every round since
// script v4). No/stale record while the scheduler claims rounds are
// succeeding means the script body is being skipped — the 2026-12-29
// drift-repull failure mode, invisible before this heartbeat.
func printWatchdogLastRun(cfg *config.Config) {
	raw, err := os.ReadFile(cfg.WatchdogLastRunPath())
	if err != nil {
		fmt.Printf("watchdog_last_run: 无记录（%s 不存在；看门狗脚本 v4 每轮写心跳，无记录说明 cron 未真跑脚本、跑的是旧副本，或尚未跑过第一轮）\n", cfg.WatchdogLastRunPath())
		return
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || ts <= 0 {
		fmt.Printf("watchdog_last_run: 内容无法解析（%q）\n", strings.TrimSpace(string(raw)))
		return
	}
	age := time.Now().Unix() - ts
	fmt.Printf("watchdog_last_run_age_seconds: %d\n", age)
	if age > 180 {
		fmt.Printf("警告: 看门狗脚本已 %d 秒未真执行（cron 建议每 60 秒一轮）；若调度器显示轮次 succeeded，说明脚本正文被跳过或 cron 跑的不是仓内 scripts/listen-watchdog.sh\n", age)
	}
}

// missingScopes returns the wanted scopes absent from the granted set,
// preserving wanted order.
func missingScopes(wanted, granted []string) []string {
	have := make(map[string]bool, len(granted))
	for _, s := range granted {
		have[s] = true
	}
	var missing []string
	for _, s := range wanted {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

// printScopes probes which tenant scopes are actually in effect and
// diffs them against setup.BaseScopes. Probe failure is a warning,
// not a doctor failure: doctor must stay usable offline.
func printScopes(cfg *config.Config) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	granted, err := feishu.New(cfg, nil).AppScopes(ctx)
	if err != nil {
		fmt.Printf("scopes: 探测失败 %v（无法确认应用实际开通的权限；探测方式为新版 tenant token 的有效 scope 清单）\n", err)
		return
	}
	missing := missingScopes(setup.BaseScopes, granted)
	fmt.Printf("scopes: 已生效 %d 项，setup 清单 %d 项中缺 %d 项（探测方式：新版 tenant token 有效 scope；已配置但未发布/未审批的不计入生效）\n",
		len(granted), len(setup.BaseScopes), len(missing))
	for _, s := range setup.BaseScopes {
		state := "已开通"
		for _, m := range missing {
			if m == s {
				state = "缺失"
			}
		}
		fmt.Printf("  - %s %s\n", s, state)
	}
	groupMsg := "已开通"
	if len(missingScopes([]string{"im:message.group_msg"}, granted)) > 0 {
		groupMsg = "未开通（可选，多 Bot 群补拉需要，管理员开通并发布）"
	}
	fmt.Printf("  - im:message.group_msg %s\n", groupMsg)
	if len(missing) > 0 {
		fmt.Printf("警告: 缺失 scope %s。补救：bridge --config %s setup --update 扫码增量申请，或在开放平台权限管理开通后发布新版本，再跑 doctor 复核\n",
			strings.Join(missing, "、"), cfg.Path)
	}
}
