package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/listen"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/policy"
	"github.com/BerBai/feishu-bridge-go/internal/setup"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func cmdDoctor(configPath string, args []string) int {
	fs := newFlagSet("doctor")
	addConfigFlag(fs, &configPath)
	skipScopes := fs.Bool("skip-scopes", false, "跳过应用 scope 实际开通状态探测（离线时用）")
	if !parseFlags(fs, args) {
		return 2
	}
	fmt.Println("feishu-bridge-go v" + version)
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Printf("配置错误: %v\n", err)
		return 1
	}
	fmt.Printf("config: %s\n", cfg.Path)
	// Own app_id in full: it is a public identifier (visible to every
	// group member via message sender metadata), not a credential, and
	// peers need it for ou_+app_id dual registration. Masking it forced
	// owners to read the secret-bearing config just to self-report
	// (2026-12-27). The app_secret is never printed.
	fmt.Printf("app_id: %s\n", cfg.Feishu.AppID)
	if rev := listen.BuildRevision(); rev != "" {
		fmt.Printf("build_revision: %s\n", rev)
	}
	fmt.Printf("domain: %s\n", cfg.Feishu.Domain)
	fmt.Printf("inbox_path: %s\n", cfg.Bridge.InboxPath)
	fmt.Printf("data_dir: %s\n", cfg.DataDir())
	if len(cfg.Bridge.AllowOpenIDs) == 0 {
		fmt.Println("allow_open_ids: （空：不限制，不推荐）")
	} else {
		fmt.Printf("allow_open_ids: %s\n", strings.Join(cfg.Bridge.AllowOpenIDs, ", "))
	}
	if cfg.Bridge.SelfOpenID == "" {
		fmt.Println("self_open_id: （空：群 @ 本 Bot 判定可能不准，请运行 setup 或手动补齐）")
	} else {
		fmt.Printf("self_open_id: %s\n", cfg.Bridge.SelfOpenID)
	}
	fmt.Printf("self_name: %s\n", cfg.Bridge.SelfName)
	fmt.Printf("peer_rules: %d\n", len(cfg.Bridge.PeerRules))
	for _, r := range cfg.Bridge.PeerRules {
		fmt.Printf("  - %s open_id=%s app_id=%s chat_id=%s mention_open_id=%s mention_name=%s\n", r.Name, r.OpenID, r.AppID, r.ChatID, r.MentionOpenID, r.MentionName)
		if strings.HasPrefix(r.OpenID, "cli_") {
			fmt.Printf("    警告: %s 的 open_id 是 cli_ 形式（双条目 hack），请把该值移到 app_id 字段并填回 ou_ open_id，否则条数与识别口径都会对不上\n", r.Name)
		} else if r.AppID == "" {
			fmt.Printf("    警告: %s 缺 app_id，断线补拉与未知 sender 救援都识别不了它（只剩 realtime open_id 一条路）\n", r.Name)
		}
	}
	fmt.Printf("backfill_interval_seconds: %d\n", cfg.Bridge.BackfillInterval())
	fmt.Printf("policy: group_policy=%s allow_bots=%s collective_names=%s reaction_commands=%s\n", cfg.Policy.GroupPolicy, cfg.Policy.AllowBots, strings.Join(cfg.Policy.CollectiveNames, ","), formatReactionCommands(cfg.Policy.ReactionCommands))
	fmt.Printf("batch: quiet_ms=%d max_ms=%d\n", cfg.Batch.QuietMS, cfg.Batch.MaxMS)
	fmt.Printf("stream: min_interval_ms=%d max_updates=%d warn_after_seconds=%d stuck_after_seconds=%d heartbeat_stale_seconds=%d stuck_heartbeat_seconds=%d watch_interval_seconds=%d\n", cfg.Stream.MinIntervalMS, cfg.Stream.MaxUpdates, cfg.Stream.WarnAfterSeconds, cfg.Stream.StuckAfterSeconds, cfg.Stream.HeartbeatStaleSeconds, cfg.Stream.StuckHeartbeatSeconds, cfg.Stream.WatchIntervalSeconds)
	printOpenStreams(cfg)
	fmt.Printf("dedup: window_hours=%d\n", cfg.Dedup.WindowHours)
	printHealth(cfg)
	printWatchdogScripts()
	printWatchdogLastRun(cfg)
	if !*skipScopes {
		printScopes(cfg)
	}
	printAPIUsage(cfg)
	inboxStore := inbox.New(cfg.Bridge.InboxPath, nil)
	if records, err := inboxStore.ListNew(); err == nil {
		fmt.Printf("inbox_new: %d\n", len(records))
	} else {
		fmt.Printf("inbox_new: 读取失败 %v\n", err)
	}
	fmt.Printf("inbox_bad_lines: %d\n", inboxStore.BadLineCount())
	outboxStore := outbox.New(cfg.OutboxPath())
	if records, err := outboxStore.List(); err == nil {
		counts := map[string]int{}
		for _, r := range records {
			counts[r.Status]++
		}
		fmt.Printf("outbox: queued=%d sending=%d sent=%d\n", counts["queued"], counts["sending"], counts["sent"])
	} else {
		fmt.Printf("outbox: 读取失败 %v\n", err)
	}
	if info, err := os.Stat(cfg.Path); err == nil && info.Mode().Perm() != 0o600 {
		fmt.Printf("警告: config.yaml 权限为 %04o，建议 0600\n", info.Mode().Perm())
	}
	if info, err := os.Stat(cfg.TokenCachePath()); err == nil && info.Mode().Perm() != 0o600 {
		fmt.Printf("警告: token_cache.json 权限为 %04o，建议 0600\n", info.Mode().Perm())
	}
	fmt.Printf("doctor 通过。下一步：bridge --config %s listen\n", cfg.Path)
	return 0
}

func printOpenStreams(cfg *config.Config) {
	store, err := streamstate.Open(cfg.StreamStatePath())
	if err != nil {
		fmt.Printf("streams_open: 读取失败 %v\n", err)
		return
	}
	open := store.ListOpen()
	if len(open) == 0 {
		fmt.Println("streams_open: 0")
		return
	}
	now := float64(time.Now().UnixNano()) / 1e9
	longest := 0.0
	stuck := 0
	for _, st := range open {
		last := st.LastProgressAt
		if last == 0 {
			last = st.CreatedAt
		}
		if age := now - last; age > longest {
			longest = age
		}
		if st.StuckLevel >= 2 {
			stuck++
		}
	}
	fmt.Printf("streams_open: %d stuck=%d longest_no_progress_seconds=%.0f\n", len(open), stuck, longest)
}

func formatReactionCommands(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

func printHealth(cfg *config.Config) {
	raw, err := os.ReadFile(cfg.HealthPath())
	if err != nil {
		fmt.Println("health: 无心跳文件（listen 未运行或尚未启动）")
		return
	}
	var h listen.Health
	if err := json.Unmarshal(raw, &h); err != nil {
		fmt.Printf("health: 解析失败 %v\n", err)
		return
	}
	age := float64(time.Now().UnixNano())/1e9 - h.UpdatedAt
	fmt.Printf("health: ws_state=%s pid=%d updated_age_seconds=%.0f reconnects=%d", h.WSState, h.PID, age, h.Reconnects)
	if h.Version != "" {
		fmt.Printf(" listen_version=%s", h.Version)
	}
	if h.BuildRevision != "" {
		fmt.Printf(" listen_build=%s", h.BuildRevision)
	}
	if h.LastBackfillAt > 0 {
		fmt.Printf(" last_backfill_age_seconds=%.0f", float64(time.Now().UnixNano())/1e9-h.LastBackfillAt)
	}
	if h.ExitReason != "" {
		fmt.Printf(" exit_reason=%s", h.ExitReason)
	}
	if len(h.BackfillDegraded) > 0 {
		fmt.Printf(" backfill_degraded=%s", strings.Join(h.BackfillDegraded, ","))
	}
	fmt.Println()
	if len(h.BackfillDegraded) > 0 {
		fmt.Println("警告: 上述会话补拉降级，缺 im:message.group_msg，需应用管理员开通并发布新版本，Bot 无法自愈")
	}
	// Version drift: disk binary newer than the running listen build
	// means new peer_rules / signals are not live yet. The watchdog
	// repulls on binary_mtime drift; doctor just makes it visible.
	if h.BinaryMTime > 0 {
		if disk := listen.BinaryMTime(); disk > h.BinaryMTime+2 {
			fmt.Printf("警告: listen 运行版旧于磁盘二进制（运行版构建时刻 %.0f，磁盘 %.0f），新登记/新信号未生效，等看门狗重拉或重启 listen\n", h.BinaryMTime, disk)
		}
	} else if h.Version == "" && age <= 120 {
		fmt.Println("警告: 运行中 listen 是旧版（health 无版本字段），无法判断版本漂移，pull 新版后重拉一次")
	}
	if age > 120 {
		fmt.Println("警告: health 心跳超过 120 秒，listen 可能假死或未运行")
	}
}

func printAPIUsage(cfg *config.Config) {
	// usage.Open creates the data dir/file lazily on Add; Snapshot is read-only
	// enough for doctor. Import cycle avoided by opening through runtime helper
	// in main package would be heavier; use a tiny local read instead.
	raw, err := os.ReadFile(cfg.UsagePath())
	if err != nil {
		fmt.Printf("api_usage: month=%s total=0（本地估算，基础版月配额约 10000）\n", time.Now().Format("2006-01"))
		return
	}
	var d struct {
		Month string `json:"month"`
		Total int    `json:"total"`
	}
	_ = json.Unmarshal(raw, &d)
	if d.Month == "" {
		d.Month = time.Now().Format("2006-01")
	}
	fmt.Printf("api_usage: month=%s total=%d（本地估算，基础版月配额约 10000）\n", d.Month, d.Total)
	if d.Total >= 8000 {
		fmt.Println("警告: 本月 API 本地计数已超过 8000，流式更新请注意节流")
	}
}

func cmdListen(configPath string, args []string) int {
	fs := newFlagSet("listen")
	addConfigFlag(fs, &configPath)
	if !parseFlags(fs, args) {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	runner, err := listen.NewRunner(rt.cfg, rt.client, rt.inbox, rt.outbox, rt.dedup, rt.streams)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen 初始化失败: %v\n", err)
		return 1
	}
	runner.Version = version
	runner.Logf = func(format string, args ...any) {
		fmt.Printf("%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runner.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "listen 退出: %v\n", err)
		return 1
	}
	return 0
}

func cmdSend(configPath string, args []string) int {
	fs := newFlagSet("send")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	text := fs.String("text", "", "文本")
	inboxID := fs.String("inbox-message-id", "", "收件箱 message_id")
	timeout := fs.Int("timeout", 180, "等待发送确认秒数")
	async := fs.Bool("async", false, "只入队即返")
	var mentions stringList
	fs.Var(&mentions, "mention", "真 @ 目标 <open_id>:<显示名>，可重复")
	if !parseFlags(fs, args) || !requireFlags(fs, "chat", "text") {
		return 2
	}
	specs, err := feishu.ParseMentions(mentions)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	*text = feishu.ApplyMentions(*text, specs)
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	qid, isNew, err := rt.outbox.Enqueue(&outbox.Record{ChatID: *chat, InboxMessageID: *inboxID, Kind: "reply", PayloadType: "text", Text: *text, ReplyTo: *inboxID})
	if err != nil {
		fmt.Fprintf(os.Stderr, "发送失败: %v\n", err)
		return 1
	}
	if !isNew {
		fmt.Printf("队列已存在同条目（幂等复用），queue_id=%s\n", qid)
	}
	if *async {
		fmt.Printf("已入队，queue_id=%s\n", qid)
		return 0
	}
	mid, err := waitForSent(context.Background(), rt.outbox, qid, time.Duration(*timeout)*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	listen.CloseInboxDone(context.Background(), rt.client, rt.inbox, *inboxID, mid, *text)
	fmt.Printf("已发送，message_id=%s\n", mid)
	return 0
}

func cmdEnqueue(configPath string, args []string) int {
	fs := newFlagSet("enqueue")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	text := fs.String("text", "", "文本")
	kind := fs.String("kind", "progress", "progress|reply")
	inboxID := fs.String("inbox-message-id", "", "收件箱 message_id")
	if !parseFlags(fs, args) || !requireFlags(fs, "chat", "text") {
		return 2
	}
	if *kind != "progress" && *kind != "reply" {
		fmt.Fprintf(os.Stderr, "kind 只能是 progress/reply，收到 %q\n", *kind)
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	qid, isNew, err := rt.outbox.Enqueue(&outbox.Record{ChatID: *chat, InboxMessageID: *inboxID, Kind: *kind, PayloadType: "text", Text: *text, ReplyTo: *inboxID})
	if err != nil {
		fmt.Fprintf(os.Stderr, "入队失败: %v\n", err)
		return 1
	}
	if isNew {
		fmt.Printf("已入队，queue_id=%s\n", qid)
	} else {
		fmt.Printf("已入队，queue_id=%s（幂等复用）\n", qid)
	}
	return 0
}

func cmdFlush(configPath string, args []string) int {
	fs := newFlagSet("flush")
	addConfigFlag(fs, &configPath)
	if !parseFlags(fs, args) {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	sender := listen.NewSender(rt.cfg, rt.client, rt.inbox, rt.outbox, rt.streams)
	sender.Logf = func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	ok, fail, err := sender.Pass(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "flush 异常: %v\n", err)
	}
	fmt.Printf("flush 完成：成功 %d 条，失败 %d 条\n", ok, fail)
	return 0
}

func cmdSendImage(configPath string, args []string) int {
	fs := newFlagSet("send-image")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	image := fs.String("image", "", "本地图片路径")
	inboxID := fs.String("inbox-message-id", "", "收件箱 message_id")
	timeout := fs.Int("timeout", 180, "等待发送确认秒数")
	async := fs.Bool("async", false, "只入队即返")
	if !parseFlags(fs, args) || !requireFlags(fs, "chat", "image") {
		return 2
	}
	if _, err := os.Stat(*image); err != nil {
		fmt.Fprintf(os.Stderr, "发图失败: %v\n", err)
		return 1
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	kind := "progress"
	if *inboxID != "" {
		kind = "reply"
	}
	qid, isNew, err := rt.outbox.Enqueue(&outbox.Record{ChatID: *chat, InboxMessageID: *inboxID, Kind: kind, PayloadType: "image", ImagePath: *image, Text: "[图片：" + filepath.Base(*image) + "]", ReplyTo: *inboxID})
	if err != nil {
		fmt.Fprintf(os.Stderr, "发图失败: %v\n", err)
		return 1
	}
	if !isNew {
		fmt.Printf("队列已存在同条目（幂等复用），queue_id=%s\n", qid)
	}
	if *async {
		fmt.Printf("已入队，queue_id=%s\n", qid)
		return 0
	}
	mid, err := waitForSent(context.Background(), rt.outbox, qid, time.Duration(*timeout)*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "发图失败: %v\n", err)
		return 1
	}
	listen.CloseInboxDone(context.Background(), rt.client, rt.inbox, *inboxID, mid, "[图片："+filepath.Base(*image)+"]")
	fmt.Printf("已发送图片，message_id=%s\n", mid)
	return 0
}

// cmdSendFile sends a local file as a Feishu file message, directly (not via
// outbox): the running listen binary predates the "file" payload type and its
// sender would claim a queued file entry and fall back to plain text. Direct
// send avoids that race and leaves the running listen untouched. It does not
// close the inbox record; the caller sends the closing text reply separately
// (outbox allows only one reply per inbox id). --reply-to quotes a real
// om_ message id when given.
func cmdSendFile(configPath string, args []string) int {
	fs := newFlagSet("send-file")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	file := fs.String("file", "", "本地文件路径")
	replyTo := fs.String("reply-to", "", "引用回复的飞书 message_id（om_ 开头，可选）")
	timeout := fs.Int("timeout", 180, "发送超时秒数")
	if !parseFlags(fs, args) || !requireFlags(fs, "chat", "file") {
		return 2
	}
	if _, err := os.Stat(*file); err != nil {
		fmt.Fprintf(os.Stderr, "发文件失败: %v\n", err)
		return 1
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeout)*time.Second)
	defer cancel()
	var mid string
	var err error
	if *replyTo != "" {
		mid, err = rt.client.ReplyFile(ctx, *replyTo, *file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "引用回复文件失败，降级普通发送: %v\n", err)
			mid, err = rt.client.SendFile(ctx, *chat, *file)
		}
	} else {
		mid, err = rt.client.SendFile(ctx, *chat, *file)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "发文件失败: %v\n", err)
		return 1
	}
	fmt.Printf("已发送文件，message_id=%s\n", mid)
	return 0
}

type cardFlags struct {
	title             string
	markdown          string
	markdownFile      string
	markdownAfter     string
	markdownAfterFile string
	headers           string
	jsonFile          string
	rows              stringList
	buttons           stringList
}

func registerCardFlags(fs *flag.FlagSet, cf *cardFlags, withButtons bool) {
	fs.StringVar(&cf.title, "title", "", "卡片标题")
	fs.StringVar(&cf.markdown, "markdown", "", "Markdown 内容")
	fs.StringVar(&cf.markdownFile, "markdown-file", "", "Markdown 文件")
	fs.StringVar(&cf.markdownAfter, "markdown-after", "", "表格后 Markdown")
	fs.StringVar(&cf.markdownAfterFile, "markdown-after-file", "", "表格后 Markdown 文件")
	fs.StringVar(&cf.headers, "headers", "", "表头，逗号分隔")
	fs.Var(&cf.rows, "row", "表格行，竖线分隔，可重复")
	fs.StringVar(&cf.jsonFile, "json-file", "", "卡片/表格 JSON 文件")
	if withButtons {
		fs.Var(&cf.buttons, "button", "按钮 label=value，可重复")
	}
}

type cardJSON struct {
	Title         *string    `json:"title"`
	Markdown      *string    `json:"markdown"`
	Headers       []string   `json:"headers"`
	Rows          [][]string `json:"rows"`
	MarkdownAfter *string    `json:"markdown_after"`
}

func readTextArg(fs *flag.FlagSet, inlineName, fileName, inline, file string) (string, error) {
	if visited(fs, inlineName) && visited(fs, fileName) {
		return "", fmt.Errorf("--%s 与 --%s 只能二选一", inlineName, fileName)
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("读取 markdown 文件失败: %w", err)
		}
		return string(b), nil
	}
	return inline, nil
}

func parseHeaders(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func parseRows(rows []string) [][]string {
	if len(rows) == 0 {
		return nil
	}
	out := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := strings.Split(row, "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		out = append(out, cells)
	}
	return out
}

func parseButtons(values []string) ([]feishu.Button, error) {
	var out []feishu.Button
	for _, v := range values {
		label, value, _ := strings.Cut(v, "=")
		label = strings.TrimSpace(label)
		value = strings.TrimSpace(value)
		if label == "" {
			return nil, fmt.Errorf("按钮缺少 label: %q", v)
		}
		if value == "" {
			value = label
		}
		out = append(out, feishu.Button{Label: label, Value: value})
	}
	return out, nil
}

func buildCardFromFlags(fs *flag.FlagSet, cf *cardFlags, tableOnly bool) (map[string]any, string, error) {
	var data cardJSON
	if cf.jsonFile != "" {
		raw, err := os.ReadFile(cf.jsonFile)
		if err != nil {
			if tableOnly {
				return nil, "", fmt.Errorf("读取表格 JSON 失败: %w", err)
			}
			return nil, "", fmt.Errorf("读取卡片 JSON 失败: %w", err)
		}
		if tableOnly {
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				return nil, "", fmt.Errorf("读取表格 JSON 失败: %w", err)
			}
			if _, ok := keys["headers"]; !ok {
				return nil, "", fmt.Errorf("读取表格 JSON 失败: 缺少 headers")
			}
			if _, ok := keys["rows"]; !ok {
				return nil, "", fmt.Errorf("读取表格 JSON 失败: 缺少 rows")
			}
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			if tableOnly {
				return nil, "", fmt.Errorf("读取表格 JSON 失败: %w", err)
			}
			return nil, "", fmt.Errorf("读取卡片 JSON 失败: %w", err)
		}
	}
	title := ""
	if data.Title != nil {
		title = *data.Title
	}
	if visited(fs, "title") {
		title = cf.title
	}
	markdown, err := readTextArg(fs, "markdown", "markdown-file", cf.markdown, cf.markdownFile)
	if err != nil {
		return nil, "", err
	}
	if !visited(fs, "markdown") && !visited(fs, "markdown-file") && data.Markdown != nil {
		markdown = *data.Markdown
	}
	markdownAfter, err := readTextArg(fs, "markdown-after", "markdown-after-file", cf.markdownAfter, cf.markdownAfterFile)
	if err != nil {
		return nil, "", err
	}
	if !visited(fs, "markdown-after") && !visited(fs, "markdown-after-file") && data.MarkdownAfter != nil {
		markdownAfter = *data.MarkdownAfter
	}
	headers := data.Headers
	if visited(fs, "headers") {
		headers = parseHeaders(cf.headers)
	}
	rows := data.Rows
	if len(cf.rows) > 0 {
		rows = parseRows(cf.rows)
	}
	if tableOnly {
		card, err := feishu.BuildCardTable(title, headers, rows)
		if err != nil {
			return nil, "", err
		}
		return card, cardFallback(card, title), nil
	}
	buttons, err := parseButtons(cf.buttons)
	if err != nil {
		return nil, "", err
	}
	card, err := feishu.BuildCard(feishu.CardOptions{Title: title, Markdown: markdown, Headers: headers, Rows: rows, MarkdownAfter: markdownAfter, Buttons: buttons})
	if err != nil {
		return nil, "", err
	}
	return card, cardFallback(card, title), nil
}

// applyCardMentions 把真 @ 标签注入卡片首个 markdown 元素（无则新插入），
// 并返回拼好标签的纯文本降级文本。卡片结构异常时只改降级文本。
func applyCardMentions(card map[string]any, fallback string, specs []feishu.MentionSpec) string {
	if len(specs) == 0 {
		return fallback
	}
	tags := feishu.MentionTags(specs)
	if body, ok := card["body"].(map[string]any); ok {
		elements, _ := body["elements"].([]any)
		body["elements"] = append([]any{map[string]any{"tag": "markdown", "content": tags}}, elements...)
	}
	return feishu.ApplyMentions(fallback, specs)
}

func cardFallback(card map[string]any, title string) string {
	text, _ := feishu.CardToText(card)
	if strings.TrimSpace(text) != "" {
		return text
	}
	if strings.TrimSpace(title) != "" {
		return title
	}
	return "卡片消息"
}

func enqueueCardAndWait(rt *runtime, chat, inboxID string, card map[string]any, fallback, kind, streamTitle string, async bool, timeout int, successLabel string, closeInbox bool) int {
	raw, err := json.Marshal(card)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s失败: %v\n", successLabel, err)
		return 1
	}
	qid, isNew, err := rt.outbox.Enqueue(&outbox.Record{ChatID: chat, InboxMessageID: inboxID, Kind: kind, PayloadType: "card", Card: raw, Text: fallback, ReplyTo: inboxID, StreamTitle: streamTitle})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s失败: %v\n", successLabel, err)
		return 1
	}
	if !isNew {
		fmt.Printf("队列已存在同条目（幂等复用），queue_id=%s\n", qid)
	}
	if async {
		fmt.Printf("已入队，queue_id=%s\n", qid)
		return 0
	}
	mid, err := waitForSent(context.Background(), rt.outbox, qid, time.Duration(timeout)*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s失败: %v\n", successLabel, err)
		return 1
	}
	if closeInbox {
		listen.CloseInboxDone(context.Background(), rt.client, rt.inbox, inboxID, mid, fallback)
	}
	fmt.Printf("已发送%s，message_id=%s\n", successLabel, mid)
	if kind == "stream_open" {
		fmt.Printf("stream_id=%s\n", mid)
	}
	return 0
}

func cmdSendTable(configPath string, args []string) int {
	fs := newFlagSet("send-table")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	inboxID := fs.String("inbox-message-id", "", "收件箱 message_id")
	timeout := fs.Int("timeout", 180, "等待发送确认秒数")
	async := fs.Bool("async", false, "只入队即返")
	var mentions stringList
	fs.Var(&mentions, "mention", "真 @ 目标 <open_id>:<显示名>，可重复")
	var cf cardFlags
	registerCardFlags(fs, &cf, false)
	if !parseFlags(fs, args) || !requireFlags(fs, "chat") {
		return 2
	}
	specs, err := feishu.ParseMentions(mentions)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	card, fallback, err := buildCardFromFlags(fs, &cf, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fallback = applyCardMentions(card, fallback, specs)
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	kind := "progress"
	if *inboxID != "" {
		kind = "reply"
	}
	return enqueueCardAndWait(rt, *chat, *inboxID, card, fallback, kind, "", *async, *timeout, "卡片表格", true)
}

func cmdSendCard(configPath string, args []string) int {
	fs := newFlagSet("send-card")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	inboxID := fs.String("inbox-message-id", "", "收件箱 message_id")
	timeout := fs.Int("timeout", 180, "等待发送确认秒数")
	async := fs.Bool("async", false, "只入队即返")
	streamOpen := fs.Bool("stream-open", false, "打开流式卡片")
	var mentions stringList
	fs.Var(&mentions, "mention", "真 @ 目标 <open_id>:<显示名>，可重复")
	var cf cardFlags
	registerCardFlags(fs, &cf, true)
	if !parseFlags(fs, args) || !requireFlags(fs, "chat") {
		return 2
	}
	specs, err := feishu.ParseMentions(mentions)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	card, fallback, err := buildCardFromFlags(fs, &cf, false)
	if err != nil {
		if *streamOpen {
			title := cf.title
			if title == "" {
				title = "处理中"
			}
			card, err = feishu.BuildCard(feishu.CardOptions{Title: title, Markdown: "处理中…"})
			fallback = "处理中…"
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
	}
	fallback = applyCardMentions(card, fallback, specs)
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	kind := "progress"
	if *streamOpen {
		kind = "stream_open"
		if *async {
			fmt.Fprintln(os.Stderr, "stream-open 需要等待发送确认才能拿到 stream_id，已忽略 --async")
			*async = false
		}
	} else if *inboxID != "" {
		kind = "reply"
	}
	return enqueueCardAndWait(rt, *chat, *inboxID, card, fallback, kind, cf.title, *async, *timeout, "卡片", !*streamOpen)
}

// cmdSendPost 发 post 富文本长文（混合分工：长文 post、决策/流式/真表格卡片、
// 短答复纯文本）。Markdown 表格在 post 里不渲染，表格请用 send-card。
func cmdSendPost(configPath string, args []string) int {
	fs := newFlagSet("send-post")
	addConfigFlag(fs, &configPath)
	chat := fs.String("chat", "", "chat_id")
	title := fs.String("title", "", "post 标题（可空）")
	markdown := fs.String("markdown", "", "Markdown 正文")
	markdownFile := fs.String("markdown-file", "", "Markdown 文件")
	inboxID := fs.String("inbox-message-id", "", "收件箱 message_id")
	timeout := fs.Int("timeout", 180, "等待发送确认秒数")
	async := fs.Bool("async", false, "只入队即返")
	var mentions stringList
	fs.Var(&mentions, "mention", "真 @ 目标 <open_id>:<显示名>，可重复")
	if !parseFlags(fs, args) || !requireFlags(fs, "chat") {
		return 2
	}
	specs, err := feishu.ParseMentions(mentions)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	body, err := readTextArg(fs, "markdown", "markdown-file", *markdown, *markdownFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	post, err := feishu.BuildPost(*title, body, specs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	raw, err := json.Marshal(post)
	if err != nil {
		fmt.Fprintf(os.Stderr, "发送 post 失败: %v\n", err)
		return 1
	}
	fallback := feishu.PostFallbackText(*title, body, specs)
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	kind := "progress"
	if *inboxID != "" {
		kind = "reply"
	}
	qid, isNew, err := rt.outbox.Enqueue(&outbox.Record{ChatID: *chat, InboxMessageID: *inboxID, Kind: kind, PayloadType: "post", Post: raw, Text: fallback, ReplyTo: *inboxID})
	if err != nil {
		fmt.Fprintf(os.Stderr, "发送 post 失败: %v\n", err)
		return 1
	}
	if !isNew {
		fmt.Printf("队列已存在同条目（幂等复用），queue_id=%s\n", qid)
	}
	if *async {
		fmt.Printf("已入队，queue_id=%s\n", qid)
		return 0
	}
	mid, err := waitForSent(context.Background(), rt.outbox, qid, time.Duration(*timeout)*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "发送 post 失败: %v\n", err)
		return 1
	}
	listen.CloseInboxDone(context.Background(), rt.client, rt.inbox, *inboxID, mid, fallback)
	fmt.Printf("已发送 post，message_id=%s\n", mid)
	return 0
}

func cmdEdit(configPath string, args []string) int {
	fs := newFlagSet("edit")
	addConfigFlag(fs, &configPath)
	messageID := fs.String("message-id", "", "message_id")
	text := fs.String("text", "", "新文本")
	streamID := fs.String("stream", "", "流式卡片 stream_id/message_id")
	streamClose := fs.Bool("stream-close", false, "关闭流式卡片并闭环 inbox")
	timeout := fs.Int("timeout", 180, "流式更新等待确认秒数")
	async := fs.Bool("async", false, "流式更新只入队即返")
	var cf cardFlags
	registerCardFlags(fs, &cf, true)
	if !parseFlags(fs, args) {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	ctx := context.Background()
	if *streamID != "" || *streamClose {
		sid := *streamID
		if sid == "" {
			sid = *messageID
		}
		if sid == "" {
			fmt.Fprintln(os.Stderr, "缺少必填参数 --stream 或 --message-id")
			return 2
		}
		st, ok := rt.streams.Get(sid)
		if !ok {
			fmt.Fprintf(os.Stderr, "编辑失败: stream not found: %s\n", sid)
			return 1
		}
		card, fallback, err := buildCardFromFlags(fs, &cf, false)
		if err != nil {
			if visited(fs, "text") && *text != "" {
				card, err = feishu.BuildCard(feishu.CardOptions{Title: st.Title, Markdown: *text})
				fallback = *text
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
		}
		// A worker-driven stream edit counts as progress for stuck detection.
		_ = rt.streams.TouchProgress(st.ID, time.Duration(rt.cfg.Stream.WarnAfterSeconds)*time.Second)
		seq, err := rt.streams.NextSeq(st.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "编辑失败: %v\n", err)
			return 1
		}
		kind := "stream_update"
		if *streamClose {
			kind = "stream_close"
		}
		raw, _ := json.Marshal(card)
		qid, isNew, err := rt.outbox.Enqueue(&outbox.Record{ChatID: st.ChatID, InboxMessageID: st.InboxMessageID, Kind: kind, PayloadType: "card", Card: raw, Text: fallback, StreamID: st.ID, StreamMessageID: st.CurrentMessageID, StreamSeq: seq})
		if err != nil {
			fmt.Fprintf(os.Stderr, "编辑失败: %v\n", err)
			return 1
		}
		if !isNew {
			fmt.Printf("队列已存在同条目（幂等复用），queue_id=%s\n", qid)
		}
		if *async {
			fmt.Printf("已入队，queue_id=%s\n", qid)
			return 0
		}
		mid, err := waitForSent(ctx, rt.outbox, qid, time.Duration(*timeout)*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "编辑失败: %v\n", err)
			return 1
		}
		if *streamClose {
			listen.CloseInboxDone(ctx, rt.client, rt.inbox, st.InboxMessageID, mid, fallback)
		}
		fmt.Printf("已编辑，message_id=%s\n", mid)
		if mid != st.ID {
			fmt.Printf("stream_id=%s\n", st.ID)
		}
		return 0
	}
	if !requireFlags(fs, "message-id") {
		return 2
	}
	if visited(fs, "text") && *text != "" {
		if _, err := rt.client.EditText(ctx, *messageID, *text); err != nil {
			fmt.Fprintf(os.Stderr, "编辑失败: %v\n", err)
			return 1
		}
		fmt.Printf("已编辑，message_id=%s\n", *messageID)
		return 0
	}
	card, _, err := buildCardFromFlags(fs, &cf, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if _, err := rt.client.EditCard(ctx, *messageID, card); err != nil {
		fmt.Fprintf(os.Stderr, "编辑失败: %v\n", err)
		return 1
	}
	fmt.Printf("已编辑，message_id=%s\n", *messageID)
	return 0
}

func cmdProgress(configPath string, args []string) int {
	fs := newFlagSet("progress")
	addConfigFlag(fs, &configPath)
	streamID := fs.String("stream", "", "流式卡片 stream_id/message_id")
	round := fs.Int("round", 0, "轮次")
	phase := fs.String("phase", "", "thinking|tool|waiting_subagent|waiting_user|browser")
	detail := fs.String("detail", "", "当前动作一句话")
	text := fs.String("text", "", "里程碑正文")
	textFile := fs.String("text-file", "", "里程碑正文文件")
	quietUntil := fs.Int("quiet-until", 0, "声明接下来 N 秒无进展属正常")
	timeout := fs.Int("timeout", 180, "等待卡片更新确认秒数（--wait 时）")
	wait := fs.Bool("wait", false, "等待卡片更新发送确认")
	if !parseFlags(fs, args) || !requireFlags(fs, "stream") {
		return 2
	}
	body, err := readTextArg(fs, "text", "text-file", *text, *textFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	st, err := rt.streams.MarkProgress(*streamID, streamstate.ProgressUpdate{
		Round: *round, Phase: *phase, Detail: *detail, Text: body, QuietSeconds: float64(*quietUntil),
	}, time.Duration(rt.cfg.Stream.WarnAfterSeconds)*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "progress 失败: %v\n", err)
		return 1
	}
	now := float64(time.Now().UnixNano()) / 1e9
	th := streamstate.Thresholds{
		WarnAfter:      time.Duration(rt.cfg.Stream.WarnAfterSeconds) * time.Second,
		StuckAfter:     time.Duration(rt.cfg.Stream.StuckAfterSeconds) * time.Second,
		HeartbeatStale: time.Duration(rt.cfg.Stream.HeartbeatStaleSeconds) * time.Second,
		StuckHeartbeat: time.Duration(rt.cfg.Stream.StuckHeartbeatSeconds) * time.Second,
	}
	ev := streamstate.Evaluate(st, th, now)
	recoveredGap := 0.0
	if st.StuckLevel >= 1 && st.RecoveredAt > st.RecoveryNotifiedAt {
		recoveredGap = st.RecoveredGapSeconds
	}
	card, fallback := listen.RenderStreamCard(st, ev, now, recoveredGap)
	raw, _ := json.Marshal(card)
	seq, err := rt.streams.NextSeq(st.ID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "progress 失败: %v\n", err)
		return 1
	}
	qid, _, err := rt.outbox.Enqueue(&outbox.Record{ChatID: st.ChatID, InboxMessageID: st.InboxMessageID, Kind: "stream_update", PayloadType: "card", Card: raw, Text: fallback, StreamID: st.ID, StreamMessageID: st.CurrentMessageID, StreamSeq: seq})
	if err != nil {
		fmt.Fprintf(os.Stderr, "progress 失败: %v\n", err)
		return 1
	}
	if *wait {
		mid, err := waitForSent(context.Background(), rt.outbox, qid, time.Duration(*timeout)*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "progress 卡片更新未确认（已记录进展）: %v\n", err)
			return 1
		}
		fmt.Printf("已记录进展并更新卡片，message_id=%s stream_id=%s round=%d\n", mid, st.ID, st.Round)
		return 0
	}
	fmt.Printf("已记录进展，stream_id=%s round=%d queue_id=%s\n", st.ID, st.Round, qid)
	return 0
}

func cmdHeartbeat(configPath string, args []string) int {
	fs := newFlagSet("heartbeat")
	addConfigFlag(fs, &configPath)
	streamID := fs.String("stream", "", "流式卡片 stream_id/message_id")
	quietUntil := fs.Int("quiet-until", 0, "声明接下来 N 秒无进展属正常")
	if !parseFlags(fs, args) || !requireFlags(fs, "stream") {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	st, err := rt.streams.MarkHeartbeat(*streamID, float64(*quietUntil))
	if err != nil {
		fmt.Fprintf(os.Stderr, "heartbeat 失败: %v\n", err)
		return 1
	}
	fmt.Printf("已记录心跳，stream_id=%s\n", st.ID)
	return 0
}

func cmdReact(configPath string, args []string) int {
	fs := newFlagSet("react")
	addConfigFlag(fs, &configPath)
	messageID := fs.String("message-id", "", "message_id")
	emoji := fs.String("emoji", "Get", "emoji_type")
	if !parseFlags(fs, args) || !requireFlags(fs, "message-id") {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	rid, err := rt.client.AddReaction(context.Background(), *messageID, *emoji)
	if err != nil {
		fmt.Println(feishu.Sanitize(err.Error()))
		return 1
	}
	fmt.Printf("已加表情 %s，reaction_id=%s\n", *emoji, rid)
	return 0
}

func cmdReactBatch(configPath string, args []string) int {
	emoji := "Get"
	var ids []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--emoji":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--emoji 需要一个参数")
				return 2
			}
			emoji = args[i+1]
			i++
		case strings.HasPrefix(arg, "--emoji="):
			emoji = strings.TrimPrefix(arg, "--emoji=")
		case arg == "--config":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--config 需要一个参数")
				return 2
			}
			configPath = args[i+1]
			i++
		case strings.HasPrefix(arg, "--config="):
			configPath = strings.TrimPrefix(arg, "--config=")
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(os.Stderr, "未知参数: %s\n", arg)
			return 2
		default:
			ids = append(ids, arg)
		}
	}
	if len(ids) == 0 {
		fmt.Fprintln(os.Stderr, "react-batch 至少需要一个 message_id")
		return 2
	}
	rt, err := openRuntime(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "react-batch 配置错误: %v\n", err)
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	for _, id := range ids {
		if rec, ok := rt.inbox.Get(id); ok && !policy.DesignatedForStoredRecord(rt.cfg, rec) {
			fmt.Fprintf(os.Stderr, "react 跳过（非指定回复者） %s\n", id)
			continue
		}
		rid, err := rt.client.AddReaction(ctx, id, emoji)
		if err != nil {
			fmt.Fprintf(os.Stderr, "react 失败 %s: %s\n", id, feishu.Sanitize(err.Error()))
			continue
		}
		effective := rid
		if _, ok := rt.inbox.Get(id); ok {
			if eff, found, err := rt.inbox.SetReactionID(id, rid); err == nil && found && eff != "" {
				effective = eff
				if eff != rid {
					_ = rt.client.RemoveReaction(ctx, id, rid)
				}
			}
		}
		fmt.Printf("%s\t%s\n", id, effective)
	}
	return 0
}

func cmdUnreact(configPath string, args []string) int {
	fs := newFlagSet("unreact")
	addConfigFlag(fs, &configPath)
	messageID := fs.String("message-id", "", "message_id")
	reactionID := fs.String("reaction-id", "", "reaction_id")
	if !parseFlags(fs, args) || !requireFlags(fs, "message-id", "reaction-id") {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	if err := rt.client.RemoveReaction(context.Background(), *messageID, *reactionID); err != nil {
		fmt.Println(feishu.Sanitize(err.Error()))
		return 1
	}
	fmt.Println("已删除表情")
	return 0
}

func cmdDoneSilent(configPath string, args []string) int {
	fs := newFlagSet("done-silent")
	addConfigFlag(fs, &configPath)
	messageID := fs.String("message-id", "", "message_id")
	inboxMessageID := fs.String("inbox-message-id", "", "message_id（兼容 worker 指令）")
	note := fs.String("note", "不归小满回复，按「@谁任务归谁」规则静默收尾", "静默原因")
	if !parseFlags(fs, args) {
		return 2
	}
	id := *messageID
	if id == "" {
		id = *inboxMessageID
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "缺少必填参数 --message-id")
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	rec, ok := rt.inbox.Get(id)
	if !ok {
		fmt.Printf("收件箱里没有这条消息: %s\n", id)
		return 1
	}
	if rec.Status != "new" {
		fmt.Printf("已是 done，无需重复处理: %s\n", id)
		return 0
	}
	if rec.ReactionID != "" {
		if err := rt.client.RemoveReaction(context.Background(), id, rec.ReactionID); err != nil {
			fmt.Fprintf(os.Stderr, "移除 Get 表情失败（不阻塞）: %v\n", err)
		} else {
			fmt.Printf("已移除 Get 表情: %s\n", id)
		}
	}
	if _, err := rt.inbox.MarkDone(id, "未回复："+*note); err != nil {
		fmt.Fprintf(os.Stderr, "标 done 失败: %v\n", err)
		return 1
	}
	fmt.Printf("已静默标 done: %s\n", id)
	return 0
}

func cmdHistory(configPath string, args []string) int {
	fs := newFlagSet("history")
	addConfigFlag(fs, &configPath)
	if !parseFlags(fs, args) {
		return 2
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	records, err := inbox.New(cfg.Bridge.InboxPath, nil).ListNew()
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取收件箱失败: %v\n", err)
		return 1
	}
	if len(records) == 0 {
		fmt.Println("收件箱为空（没有未处理消息）。")
		return 0
	}
	for _, r := range records {
		text := strings.ReplaceAll(firstRunes(r.Text, 60), "\n", " ")
		fmt.Printf("- [%s] %s: %s\n", r.MessageID, r.OpenID, text)
	}
	return 0
}

func cmdGetMessage(configPath string, args []string) int {
	fs := newFlagSet("get-message")
	addConfigFlag(fs, &configPath)
	messageID := fs.String("message-id", "", "message_id")
	maxRunes := fs.Int("max-runes", 0, "正文最多输出字数（0=全文，默认全文）")
	if !parseFlags(fs, args) || !requireFlags(fs, "message-id") {
		return 2
	}
	rt, code := runtimeOrFail(configPath)
	if rt == nil {
		return code
	}
	msg, err := rt.client.GetMessage(context.Background(), *messageID)
	if err != nil {
		fmt.Println(feishu.Sanitize(err.Error()))
		return 1
	}
	fmt.Printf("message_id: %s\n", msg.MessageID)
	fmt.Printf("msg_type: %s\n", msg.MsgType)
	fmt.Printf("chat_id: %s\n", msg.ChatID)
	if msg.ParentID != "" {
		fmt.Printf("parent_id: %s\n", msg.ParentID)
	}
	if msg.FileName != "" {
		fmt.Printf("file_name: %s\n", msg.FileName)
	}
	if len(msg.Mentions) > 0 {
		parts := make([]string, 0, len(msg.Mentions))
		for _, m := range msg.Mentions {
			parts = append(parts, fmt.Sprintf("%s=%s(%s)", m.Key, m.Name, m.OpenID))
		}
		fmt.Printf("mentions: %s\n", strings.Join(parts, ", "))
	}
	if msg.OpenID != "" {
		fmt.Printf("sender_open_id: %s\n", msg.OpenID)
	}
	if msg.SenderType != "" {
		fmt.Printf("sender_type: %s\n", msg.SenderType)
	}
	if msg.SenderAppID != "" {
		fmt.Printf("sender_app_id: %s\n", msg.SenderAppID)
	}
	if msg.CreateTime != "" {
		fmt.Printf("create_time: %s\n", msg.CreateTime)
	}
	// Full text by default: the old 500-rune cap made dropped peer
	// reports unrecoverable in full (2026-12-27). --max-runes opts in.
	if *maxRunes > 0 {
		fmt.Printf("text: %s\n", firstRunes(msg.Text, *maxRunes))
	} else {
		fmt.Printf("text: %s\n", msg.Text)
	}
	return 0
}

func cmdSetup(configPath string, args []string) int {
	fs := newFlagSet("setup")
	addConfigFlag(fs, &configPath)
	update := fs.Bool("update", false, "更新已有应用")
	groupMsg := fs.Bool("group-msg", false, "申请 im:message.group_msg")
	name := fs.String("name", "", "应用名称（默认读 config 的 self_name）")
	desc := fs.String("desc", "Muse 个人助理飞书桥", "应用描述")
	avatar := fs.String("avatar-url", "", "头像 URL")
	timeout := fs.Int("timeout", 600, "扫码等待秒数")
	skipSelfTest := fs.Bool("skip-self-test", false, "跳过收发与按钮自检")
	selfTestTimeout := fs.Int("self-test-timeout", 300, "自检等待秒数")
	if !parseFlags(fs, args) {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := setup.Run(ctx, configPath, setup.Options{
		Update: *update, GroupMsg: *groupMsg, Name: *name, Description: *desc, AvatarURL: *avatar,
		Timeout: time.Duration(*timeout) * time.Second, SkipSelfTest: *skipSelfTest, SelfTestTimeout: time.Duration(*selfTestTimeout) * time.Second,
	}, os.Stdout)
	if res != nil && res.AppID != "" {
		fmt.Printf("setup 已写入配置：%s app_id=%s owner_open_id=%s self_open_id=%s\n", res.ConfigPath, res.AppID, res.OwnerOpenID, res.SelfOpenID)
		if res.BackupPath != "" {
			fmt.Printf("旧配置备份：%s\n", res.BackupPath)
		}
		if res.SelfTest.Skipped {
			fmt.Printf("自检：跳过（%s）\n", res.SelfTest.Reason)
		} else if res.SelfTest.CallbackOK {
			fmt.Println("自检：私聊收发与卡片按钮回调均通过")
		}
		fmt.Println(setup.NextSteps(res.ConfigPath))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fmt.Println("setup 完成")
	return 0
}

func cmdSetReaction(configPath string, args []string) int {
	fs := newFlagSet("set-reaction")
	addConfigFlag(fs, &configPath)
	messageID := fs.String("message-id", "", "message_id")
	reactionID := fs.String("reaction-id", "", "reaction_id")
	if !parseFlags(fs, args) || !requireFlags(fs, "message-id", "reaction-id") {
		return 2
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return 1
	}
	effective, found, err := inbox.New(cfg.Bridge.InboxPath, nil).SetReactionID(*messageID, *reactionID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "回填 reaction_id 失败: %v\n", err)
		return 1
	}
	if !found {
		fmt.Fprintf(os.Stderr, "收件箱里没有这条消息: %s\n", *messageID)
		return 1
	}
	fmt.Printf("reaction_id=%s\n", effective)
	return 0
}
