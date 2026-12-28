package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/scene/registration"
	"gopkg.in/yaml.v3"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/dedup"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/filelock"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/listen"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
	"github.com/BerBai/feishu-bridge-go/internal/usage"
)

type Options struct {
	Update          bool
	GroupMsg        bool
	Name            string
	Description     string
	AvatarURL       string
	Timeout         time.Duration
	SkipSelfTest    bool
	SelfTestTimeout time.Duration
}

type SelfTestResult struct {
	Skipped       bool
	Reason        string
	MessageOK     bool
	ReplyOK       bool
	CardSent      bool
	CallbackOK    bool
	CardMessageID string
}

type Result struct {
	ConfigPath  string
	BackupPath  string
	AppID       string
	OwnerOpenID string
	SelfOpenID  string
	SelfName    string
	QRURL       string
	SelfTest    SelfTestResult
}

// BaseScopes is the single source of truth for the tenant scopes setup
// requests. ManualRemediation derives its checklist from it so the two
// can never drift apart (the drift is how three scopes went missing).
// im:chat:readonly / im:chat.members:read /
// im:message.group_at_msg.include_bot:readonly were proven necessary by
// a peer bot's live deployment (2026-12-28): without them a new bot
// following setup silently misses group chat/member visibility and
// bot-included group @ events.
var BaseScopes = []string{
	"im:message",
	"im:message:send_as_bot",
	"im:message.p2p_msg:readonly",
	"im:message.group_at_msg:readonly",
	"im:message.group_at_msg.include_bot:readonly",
	"im:chat:readonly",
	"im:chat.members:read",
	"im:resource",
	"im:message.reactions:read",
	"im:message:update",
	"docx:document:readonly",
	"wiki:wiki:readonly",
	"sheets:spreadsheet:readonly",
	"bitable:app:readonly",
}

func BuildAddons(groupMsg bool) *registration.AppAddons {
	preset := false
	scopes := append([]string(nil), BaseScopes...)
	if groupMsg {
		scopes = append(scopes, "im:message.group_msg")
	}
	return &registration.AppAddons{
		Preset: &preset,
		Scopes: registration.AppAddonsScopes{Tenant: scopes},
		Events: registration.AppAddonsEvents{Items: registration.AppAddonsEventItems{Tenant: []string{
			"im.message.receive_v1",
			"im.message.reaction.created_v1",
			"im.message.reaction.deleted_v1",
		}}},
		Callbacks: registration.AppAddonsCallbacks{Items: []string{"card.action.trigger"}},
	}
}

func ManualRemediation() string {
	return "手动补救路径：打开 https://open.feishu.cn/app 选择该应用，逐项核对：权限管理中的 " + strings.Join(BaseScopes, "、") + "（需要群历史补拉时再加 im:message.group_msg，多 Bot 协作群强烈建议开通）；事件订阅中的 im.message.receive_v1、im.message.reaction.created_v1、im.message.reaction.deleted_v1；回调配置中的 card.action.trigger。改完发布新版本后再运行 bridge setup --update 或 bridge doctor。"
}

func NextSteps(configPath string) string {
	return fmt.Sprintf("下一步（由主会话确认后落地，不自动修改 hook 定义）：\n  bridge --config %s doctor\n  bridge --config %s listen\n  hook 轮询脚本切换为：bridge --config %s hook-poll --state-dir ~/hooks/state/feishu-inbox\n  看门狗改为检查 data/health.json 新鲜度（>120s 判假死）后再拉起 listen。", configPath, configPath, configPath)
}

func Run(ctx context.Context, configPath string, opts Options, out io.Writer) (*Result, error) {
	if out == nil {
		out = io.Discard
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Minute
	}
	if opts.SelfTestTimeout <= 0 {
		opts.SelfTestTimeout = 5 * time.Minute
	}
	cfg, err := config.LoadForSetup(configPath)
	if err != nil {
		return nil, err
	}
	if opts.Update && cfg.Feishu.AppID == "" {
		return nil, fmt.Errorf("--update 需要现有 config.yaml 中已有 feishu.app_id")
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = cfg.Bridge.SelfName
	}
	if name == "" {
		name = "小满"
	}
	desc := strings.TrimSpace(opts.Description)
	if desc == "" {
		desc = "Muse 个人助理飞书桥"
	}
	accountsDomain, openDomain := domainsFor(cfg.Feishu.Domain)
	preset := &registration.AppPreset{Name: name, Desc: desc}
	if strings.TrimSpace(opts.AvatarURL) != "" {
		preset.Avatar = []string{strings.TrimSpace(opts.AvatarURL)}
	}
	res := &Result{ConfigPath: cfg.Path}
	regCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	regOpts := &registration.Options{
		Source:     "feishu-bridge-go",
		Domain:     accountsDomain,
		AppPreset:  preset,
		Addons:     BuildAddons(opts.GroupMsg),
		CreateOnly: !opts.Update,
		OnQRCode: func(info *registration.QRCodeInfo) {
			res.QRURL = info.URL
			fmt.Fprintf(out, "请用飞书扫码或打开链接确认创建/更新应用（有效期约 %d 秒）：\n%s\n确认页请核对权限、事件与回调清单后提交。\n", info.ExpireIn, info.URL)
		},
		OnStatusChange: func(info *registration.StatusChangeInfo) {
			switch info.Status {
			case registration.StatusPolling:
				fmt.Fprintln(out, "等待扫码确认…")
			case registration.StatusSlowDown:
				fmt.Fprintf(out, "平台要求放慢轮询，间隔调整为 %d 秒…\n", info.Interval)
			case registration.StatusDomainSwitched:
				fmt.Fprintln(out, "检测到 Lark 租户，已切换注册域名…")
			}
		},
	}
	if opts.Update {
		regOpts.AppID = cfg.Feishu.AppID
	}
	reg, err := registration.RegisterApp(regCtx, regOpts)
	if err != nil {
		return res, fmt.Errorf("RegisterApp 失败: %w\n%s", err, ManualRemediation())
	}
	if reg.ClientID == "" || reg.ClientSecret == "" {
		return res, fmt.Errorf("RegisterApp 返回缺少 client_id/client_secret\n%s", ManualRemediation())
	}
	res.AppID = reg.ClientID
	if reg.UserInfo != nil {
		res.OwnerOpenID = reg.UserInfo.OpenID
	}
	backup, err := writeMergedConfig(cfg.Path, reg, res.OwnerOpenID, opts.Update, openDomain, name, true)
	if err != nil {
		return res, err
	}
	res.BackupPath = backup
	loaded, err := config.Load(cfg.Path)
	if err != nil {
		return res, fmt.Errorf("setup 已写入配置但重新加载失败: %w", err)
	}
	if res.OwnerOpenID == "" && len(loaded.Bridge.AllowOpenIDs) == 0 {
		return res, fmt.Errorf("已保存新应用凭证到 %s，但 RegisterApp 未返回扫描者 open_id；请手动填写 bridge.allow_open_ids 后再启动 listen", cfg.Path)
	}
	if info, err := fetchBotInfo(ctx, loaded); err == nil && info != nil {
		res.SelfOpenID = info.OpenID
		res.SelfName = info.Name
		if res.SelfName == "" {
			res.SelfName = name
		}
		if err := updateSelfIdentity(cfg.Path, res.SelfOpenID, res.SelfName); err != nil {
			fmt.Fprintf(out, "已获取 Bot 身份但写回 self_open_id/self_name 失败（可手动补）：%v\n", err)
		} else {
			loaded, _ = config.Load(cfg.Path)
		}
	} else if err != nil {
		fmt.Fprintf(out, "未能自动获取 Bot open_id（self_open_id 可能为空，群 @ 判定需补齐）：%v\n", err)
	}
	if opts.SkipSelfTest {
		res.SelfTest = SelfTestResult{Skipped: true, Reason: "--skip-self-test"}
		return res, nil
	}
	st, err := selfTest(ctx, loaded, res.OwnerOpenID, opts.SelfTestTimeout, out)
	res.SelfTest = st
	if err != nil {
		return res, fmt.Errorf("setup 自检未通过: %w\n%s", err, ManualRemediation())
	}
	return res, nil
}

func domainsFor(domain string) (accounts, open string) {
	if strings.Contains(domain, "larksuite") {
		return "https://accounts.larksuite.com", "https://open.larksuite.com"
	}
	return "https://accounts.feishu.cn", "https://open.feishu.cn"
}

func fetchBotInfo(ctx context.Context, cfg *config.Config) (*feishu.BotInfo, error) {
	tracker, err := usage.Open(cfg.UsagePath())
	if err != nil {
		return nil, err
	}
	client := feishu.New(cfg, tracker)
	bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return client.BotInfo(bctx)
}

func writeMergedConfig(path string, reg *registration.RegisterAppResult, owner string, update bool, openDomain, selfName string, backup bool) (string, error) {
	doc, err := loadDocument(path)
	if err != nil {
		return "", err
	}
	root := rootMap(doc)
	feishuNode := ensureMap(root, "feishu")
	setScalar(feishuNode, "app_id", reg.ClientID)
	setScalar(feishuNode, "app_secret", reg.ClientSecret)
	if getNode(feishuNode, "domain") == nil {
		setScalar(feishuNode, "domain", openDomain)
	}
	bridgeNode := ensureMap(root, "bridge")
	if getNode(bridgeNode, "inbox_path") == nil {
		setScalar(bridgeNode, "inbox_path", "./data/inbox.jsonl")
	}
	if getNode(bridgeNode, "self_name") == nil && selfName != "" {
		setScalar(bridgeNode, "self_name", selfName)
	}
	if owner != "" {
		if update {
			allow := getSeq(bridgeNode, "allow_open_ids")
			if !contains(allow, owner) {
				allow = append(allow, owner)
			}
			setSeq(bridgeNode, "allow_open_ids", allow)
		} else {
			setSeq(bridgeNode, "allow_open_ids", []string{owner})
		}
	}
	ensureDefaults(root)
	return writeDocument(path, doc, backup)
}

func updateSelfIdentity(path, selfOpenID, selfName string) error {
	doc, err := loadDocument(path)
	if err != nil {
		return err
	}
	root := rootMap(doc)
	bridgeNode := ensureMap(root, "bridge")
	if selfOpenID != "" {
		setScalar(bridgeNode, "self_open_id", selfOpenID)
	}
	if selfName != "" {
		setScalar(bridgeNode, "self_name", selfName)
	}
	_, err = writeDocument(path, doc, false)
	return err
}

func ensureDefaults(root *yaml.Node) {
	policy := ensureMap(root, "policy")
	setScalarIfMissing(policy, "group_policy", "allowlist")
	setScalarIfMissing(policy, "allow_bots", "mentions")
	if getNode(policy, "collective_names") == nil {
		setSeq(policy, "collective_names", []string{"你们几个", "大家"})
	}
	if getNode(policy, "reaction_commands") == nil {
		rc := ensureMap(policy, "reaction_commands")
		setScalar(rc, "OK", "confirm")
		setScalar(rc, "ThumbsDown", "cancel")
	}
	batch := ensureMap(root, "batch")
	setIntScalarIfMissing(batch, "quiet_ms", 3000)
	setIntScalarIfMissing(batch, "max_ms", 10000)
	stream := ensureMap(root, "stream")
	setIntScalarIfMissing(stream, "min_interval_ms", 1000)
	setIntScalarIfMissing(stream, "max_updates", 200)
	dedupNode := ensureMap(root, "dedup")
	setIntScalarIfMissing(dedupNode, "window_hours", 24)
}

func loadDocument(path string) (*yaml.Node, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}, nil
		}
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("解析现有 config 失败: %w", err)
	}
	if doc.Kind == 0 {
		doc.Kind = yaml.DocumentNode
	}
	if len(doc.Content) == 0 {
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	return &doc, nil
}

func rootMap(doc *yaml.Node) *yaml.Node {
	if doc.Kind != yaml.DocumentNode {
		return doc
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	return doc.Content[0]
}

func getNode(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func ensureMap(m *yaml.Node, key string) *yaml.Node {
	if n := getNode(m, key); n != nil {
		if n.Kind == yaml.MappingNode {
			return n
		}
		n.Kind = yaml.MappingNode
		n.Tag = "!!map"
		n.Value = ""
		n.Content = nil
		return n
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	m.Content = append(m.Content, keyNode, valNode)
	return valNode
}

func setScalar(m *yaml.Node, key, value string) {
	if n := getNode(m, key); n != nil {
		n.Kind = yaml.ScalarNode
		n.Tag = "!!str"
		n.Value = value
		n.Content = nil
		return
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
}

func setScalarIfMissing(m *yaml.Node, key, value string) {
	if getNode(m, key) == nil {
		setScalar(m, key, value)
	}
}

func setIntScalarIfMissing(m *yaml.Node, key string, value int) {
	if getNode(m, key) != nil {
		return
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(value)})
}

func getSeq(m *yaml.Node, key string) []string {
	n := getNode(m, key)
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	var out []string
	for _, item := range n.Content {
		if item.Value != "" {
			out = append(out, item.Value)
		}
	}
	return out
}

func setSeq(m *yaml.Node, key string, values []string) {
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, v := range values {
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
	}
	if n := getNode(m, key); n != nil {
		*n = *seq
		return
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, seq)
}

func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

func writeDocument(path string, doc *yaml.Node, backup bool) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	backupPath := ""
	if backup {
		if raw, err := os.ReadFile(path); err == nil {
			backupPath = path + ".bak-" + time.Now().Format("20060102-150405")
			for n := 2; ; n++ {
				if _, err := os.Stat(backupPath); os.IsNotExist(err) {
					break
				}
				backupPath = fmt.Sprintf("%s.bak-%s-%d", path, time.Now().Format("20060102-150405"), n)
			}
			if err := os.WriteFile(backupPath, raw, 0o600); err != nil {
				return "", err
			}
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	enc := yaml.NewEncoder(tmp)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := enc.Close(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	_ = os.Chmod(path, 0o600)
	return backupPath, nil
}

func selfTest(ctx context.Context, cfg *config.Config, owner string, timeout time.Duration, out io.Writer) (SelfTestResult, error) {
	var result SelfTestResult
	if owner == "" && len(cfg.Bridge.AllowOpenIDs) > 0 {
		owner = cfg.Bridge.AllowOpenIDs[0]
	}
	if owner == "" {
		return result, fmt.Errorf("无法自检：owner open_id 为空")
	}
	lock, err := filelock.Acquire(filepath.Join(cfg.DataDir(), "listen.lock"), true, true)
	if err != nil {
		result.Skipped = true
		result.Reason = "已有 listen 在运行，跳过临时 listen 自检"
		fmt.Fprintln(out, "自检跳过：已有 listen 在运行，未启动临时 listen 抢消息。")
		return result, nil
	}
	_ = lock.Release()

	tracker, err := usage.Open(cfg.UsagePath())
	if err != nil {
		return result, err
	}
	dedupIndex, err := dedup.Open(cfg.DedupPath(), cfg.Bridge.InboxPath, time.Duration(cfg.Dedup.WindowHours)*time.Hour)
	if err != nil {
		return result, err
	}
	inboxStore := inbox.New(cfg.Bridge.InboxPath, dedupIndex)
	outboxStore := outbox.New(cfg.OutboxPath())
	streams, err := streamstate.Open(cfg.StreamStatePath())
	if err != nil {
		return result, err
	}
	client := feishu.New(cfg, tracker)
	runner, err := listen.NewRunner(cfg, client, inboxStore, outboxStore, dedupIndex, streams)
	if err != nil {
		return result, err
	}
	runner.Logf = func(format string, args ...any) { fmt.Fprintf(out, "[setup listen] "+format+"\n", args...) }

	testCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	runCtx, stop := context.WithCancel(testCtx)
	defer stop()
	runErr := make(chan error, 1)
	go func() { runErr <- runner.Run(runCtx) }()
	if err := waitConnected(testCtx, cfg.HealthPath(), runErr); err != nil {
		return result, err
	}
	started := float64(time.Now().UnixNano()) / 1e9
	fmt.Fprintln(out, "自检：请在飞书私聊给 Bot 发一条「在吗」。")
	msg, err := waitOwnerMessage(testCtx, inboxStore, owner, started)
	if err != nil {
		return result, err
	}
	result.MessageOK = true
	qid, _, err := outboxStore.Enqueue(&outbox.Record{ChatID: msg.ChatID, InboxMessageID: msg.MessageID, Kind: "reply", PayloadType: "text", Text: "收到，自检回复正常。", ReplyTo: msg.MessageID})
	if err != nil {
		return result, err
	}
	sentMID, err := waitOutboxSent(testCtx, outboxStore, qid, 30*time.Second)
	if err != nil {
		return result, err
	}
	listen.CloseInboxDone(testCtx, client, inboxStore, msg.MessageID, sentMID, "setup 自检回复")
	result.ReplyOK = true

	card, err := feishu.BuildCard(feishu.CardOptions{
		Title:    "飞书桥自检",
		Markdown: "请点击按钮完成回调验证。",
		Buttons:  []feishu.Button{{Label: "完成自检", Value: "setup_selftest", Type: "primary"}},
	})
	if err != nil {
		return result, err
	}
	cardMID, err := client.SendCard(testCtx, msg.ChatID, card)
	if err != nil {
		return result, err
	}
	result.CardSent = true
	result.CardMessageID = cardMID
	fmt.Fprintln(out, "自检：已发送测试卡片，请点击「完成自检」按钮。")
	actionRec, err := waitCardAction(testCtx, inboxStore, owner, cardMID)
	if err != nil {
		return result, err
	}
	doneCard, err := feishu.BuildCard(feishu.CardOptions{Title: "飞书桥自检", Markdown: "自检完成：按钮回调已收到。"})
	if err == nil {
		_, _ = client.EditCard(testCtx, cardMID, doneCard)
	}
	_, _ = inboxStore.MarkDone(actionRec.MessageID, "setup 自检按钮回调已确认")
	result.CallbackOK = true
	stop()
	select {
	case <-runErr:
	case <-time.After(5 * time.Second):
	}
	return result, nil
}

func waitConnected(ctx context.Context, healthPath string, runErr <-chan error) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-runErr:
			if err != nil {
				return fmt.Errorf("临时 listen 启动失败: %w", err)
			}
			return fmt.Errorf("临时 listen 已退出（可能已有实例运行）")
		default:
		}
		if raw, err := os.ReadFile(healthPath); err == nil {
			var h listen.Health
			if json.Unmarshal(raw, &h) == nil && h.WSState == "connected" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("临时 listen 30 秒内未连上飞书长连接")
}

func waitOwnerMessage(ctx context.Context, store *inbox.Store, owner string, started float64) (*inbox.Record, error) {
	for {
		records, err := store.ListNew()
		if err == nil {
			for _, rec := range records {
				if rec.OpenID == owner && rec.ReceivedAt >= started-1 && rec.ChatType == "p2p" {
					return rec, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("等待自检私聊消息超时")
		case <-time.After(time.Second):
		}
	}
}

func waitOutboxSent(ctx context.Context, store *outbox.Store, queueID string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if rec, ok := store.Get(queueID); ok && rec.Status == "sent" && rec.SentMessageID != "" {
			return rec.SentMessageID, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("自检回复发送确认超时 queue_id=%s", queueID)
}

func waitCardAction(ctx context.Context, store *inbox.Store, owner, cardMID string) (*inbox.Record, error) {
	for {
		records, err := store.ListNew()
		if err == nil {
			for _, rec := range records {
				if rec.Kind != "card_action" || rec.OpenID != owner || rec.CardAction == nil {
					continue
				}
				if rec.CardAction.OpenMessageID != cardMID {
					continue
				}
				if v, _ := rec.CardAction.ActionValue["action"].(string); v == "setup_selftest" || rec.CardAction.ActionName != "" {
					return rec, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("等待卡片按钮回调超时")
		case <-time.After(time.Second):
		}
	}
}
