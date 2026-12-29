package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type PeerRule struct {
	OpenID string `yaml:"open_id" json:"open_id"`
	// AppID is the peer bot's application id (cli_...). History/backfill
	// APIs report other bots' senders by app_id with an empty open_bot_id,
	// while realtime events carry the open_id; without this mapping a peer
	// message recovered by backfill never matches OpenID. Optional but
	// required for peer acceptance on the backfill path.
	AppID         string `yaml:"app_id,omitempty" json:"app_id,omitempty"`
	ChatID        string `yaml:"chat_id" json:"chat_id"`
	MentionOpenID string `yaml:"mention_open_id" json:"mention_open_id"`
	Name          string `yaml:"name,omitempty" json:"name,omitempty"`
	MentionName   string `yaml:"mention_name,omitempty" json:"mention_name,omitempty"`
}

type Feishu struct {
	AppID     string `yaml:"app_id"`
	AppSecret string `yaml:"app_secret"`
	Domain    string `yaml:"domain,omitempty"`
}

type Bridge struct {
	InboxPath    string     `yaml:"inbox_path"`
	DataDir      string     `yaml:"data_dir,omitempty"`
	AllowOpenIDs []string   `yaml:"allow_open_ids"`
	PeerRules    []PeerRule `yaml:"peer_rules"`
	SelfOpenID   string     `yaml:"self_open_id,omitempty"`
	SelfName     string     `yaml:"self_name,omitempty"`
	// BackfillIntervalSeconds is the periodic history-backfill cadence
	// while connected (0 disables). Realtime events occasionally never
	// arrive even on a healthy connection (observed 2026-12-27: peer
	// messages only recovered by backfill), so reconnect-only backfill
	// is not enough. Default 60 when unset; set explicitly to 0 to
	// disable, negative is treated as 0. Distinguishing unset from 0
	// needs a pointer because 0 is a meaningful explicit value.
	BackfillIntervalSeconds *int `yaml:"backfill_interval_seconds,omitempty"`
}

// BackfillInterval returns the effective periodic-backfill interval in
// seconds: 60 by default, 0 when explicitly disabled.
func (b Bridge) BackfillInterval() int {
	if b.BackfillIntervalSeconds == nil {
		return 60
	}
	if *b.BackfillIntervalSeconds < 0 {
		return 0
	}
	return *b.BackfillIntervalSeconds
}

type Policy struct {
	GroupPolicy      string            `yaml:"group_policy"`
	AllowBots        string            `yaml:"allow_bots"`
	CollectiveNames  []string          `yaml:"collective_names"`
	ReactionCommands map[string]string `yaml:"reaction_commands"`
}

type Batch struct {
	QuietMS int `yaml:"quiet_ms"`
	MaxMS   int `yaml:"max_ms"`
}

type Stream struct {
	MinIntervalMS int `yaml:"min_interval_ms"`
	MaxUpdates    int `yaml:"max_updates"`

	// Stuck detection (progress watchdog).
	WarnAfterSeconds      int    `yaml:"warn_after_seconds"`
	StuckAfterSeconds     int    `yaml:"stuck_after_seconds"`
	HeartbeatStaleSeconds int    `yaml:"heartbeat_stale_seconds"`
	StuckHeartbeatSeconds int    `yaml:"stuck_heartbeat_seconds"`
	WatchIntervalSeconds  int    `yaml:"watch_interval_seconds"`
	StuckAlertChat        string `yaml:"stuck_alert_chat"`
}

type Dedup struct {
	WindowHours int `yaml:"window_hours"`
}

type Config struct {
	Feishu Feishu `yaml:"feishu"`
	Bridge Bridge `yaml:"bridge"`
	Policy Policy `yaml:"policy"`
	Batch  Batch  `yaml:"batch"`
	Stream Stream `yaml:"stream"`
	Dedup  Dedup  `yaml:"dedup"`

	Path string `yaml:"-"`
}

func defaults() Config {
	return Config{
		Feishu: Feishu{Domain: "https://open.feishu.cn"},
		Bridge: Bridge{InboxPath: "./data/inbox.jsonl"},
		Policy: Policy{
			GroupPolicy:      "allowlist",
			AllowBots:        "mentions",
			CollectiveNames:  []string{"你们几个", "大家"},
			ReactionCommands: map[string]string{"OK": "confirm", "ThumbsDown": "cancel"},
		},
		Batch: Batch{QuietMS: 3000, MaxMS: 10000},
		// Stuck defaults match agent reality (2026-12-17): a worker
		// blocked in a long tool/subagent/browser call cannot emit
		// progress or heartbeat, so 5m/10m false-alarmed twice in one
		// evening. Warn (card note only) at 10m, stuck (alert) at 20m;
		// waiting phases scale or exempt in streamstate.Evaluate.
		Stream: Stream{MinIntervalMS: 1000, MaxUpdates: 200, WarnAfterSeconds: 600, StuckAfterSeconds: 1200, HeartbeatStaleSeconds: 180, StuckHeartbeatSeconds: 600, WatchIntervalSeconds: 15},
		Dedup:  Dedup{WindowHours: 24},
	}
}

func Load(path string) (*Config, error) { return load(path, true) }

// LoadForSetup tolerates a missing file and missing credentials.
func LoadForSetup(path string) (*Config, error) { return load(path, false) }

func load(path string, requireCredentials bool) (*Config, error) {
	if path == "" {
		path = "config.yaml"
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	cfg := defaults()
	// Let explicit YAML values replace (not merge with) these defaults. In
	// particular, reaction_commands:{} disables shortcuts and
	// collective_names:[] disables collective-name detection.
	cfg.Policy.ReactionCommands = nil
	cfg.Policy.CollectiveNames = nil
	cfg.Path = abs
	raw, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) && !requireCredentials {
			applyEnv(&cfg)
			return &cfg, cfg.normalize()
		}
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("找不到配置文件 %s，请先运行 bridge setup 或复制 config.example.yaml", path)
		}
		return nil, err
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	applyEnv(&cfg)
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	if requireCredentials && (cfg.Feishu.AppID == "" || cfg.Feishu.AppSecret == "") {
		return nil, fmt.Errorf("缺少飞书凭证：请在 config.yaml 或环境变量中提供 app_id / app_secret")
	}
	return &cfg, nil
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("FEISHU_APP_ID")); v != "" {
		cfg.Feishu.AppID = v
	}
	if v := strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET")); v != "" {
		cfg.Feishu.AppSecret = v
	}
	if v := strings.TrimSpace(os.Getenv("FEISHU_DOMAIN")); v != "" {
		cfg.Feishu.Domain = v
	}
}

func (c *Config) normalize() error {
	c.Feishu.AppID = strings.TrimSpace(c.Feishu.AppID)
	c.Feishu.AppSecret = strings.TrimSpace(c.Feishu.AppSecret)
	c.Feishu.Domain = strings.TrimRight(strings.TrimSpace(c.Feishu.Domain), "/")
	if c.Feishu.Domain == "" {
		c.Feishu.Domain = "https://open.feishu.cn"
	}
	c.Bridge.InboxPath = strings.TrimSpace(c.Bridge.InboxPath)
	if c.Bridge.InboxPath == "" {
		c.Bridge.InboxPath = "./data/inbox.jsonl"
	}
	if !filepath.IsAbs(c.Bridge.InboxPath) {
		c.Bridge.InboxPath = filepath.Join(filepath.Dir(c.Path), c.Bridge.InboxPath)
	}
	c.Bridge.InboxPath = filepath.Clean(c.Bridge.InboxPath)
	if strings.TrimSpace(c.Bridge.DataDir) != "" {
		dd := strings.TrimSpace(c.Bridge.DataDir)
		if !filepath.IsAbs(dd) {
			dd = filepath.Join(filepath.Dir(c.Path), dd)
		}
		c.Bridge.DataDir = filepath.Clean(dd)
		// An explicit data_dir owns the default inbox location only when the
		// inbox still points at the built-in default. A deliberately custom
		// inbox_path remains authoritative for compatibility.
		defaultInbox := filepath.Join(filepath.Dir(c.Path), "data", "inbox.jsonl")
		if c.Bridge.InboxPath == defaultInbox {
			c.Bridge.InboxPath = filepath.Join(c.Bridge.DataDir, "inbox.jsonl")
		}
	}
	allow := c.Bridge.AllowOpenIDs[:0]
	seen := map[string]bool{}
	for _, id := range c.Bridge.AllowOpenIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			allow = append(allow, id)
			seen[id] = true
		}
	}
	c.Bridge.AllowOpenIDs = allow
	rules := c.Bridge.PeerRules[:0]
	for _, r := range c.Bridge.PeerRules {
		r.OpenID = strings.TrimSpace(r.OpenID)
		r.AppID = strings.TrimSpace(r.AppID)
		r.ChatID = strings.TrimSpace(r.ChatID)
		r.MentionOpenID = strings.TrimSpace(r.MentionOpenID)
		r.Name = strings.TrimSpace(r.Name)
		r.MentionName = strings.TrimSpace(r.MentionName)
		if r.OpenID != "" && r.ChatID != "" && (r.MentionOpenID != "" || r.MentionName != "") {
			rules = append(rules, r)
		}
	}
	c.Bridge.PeerRules = rules
	c.Bridge.SelfOpenID = strings.TrimSpace(c.Bridge.SelfOpenID)
	c.Bridge.SelfName = strings.TrimSpace(c.Bridge.SelfName)
	if c.Bridge.SelfOpenID == "" && len(c.Bridge.PeerRules) > 0 {
		c.Bridge.SelfOpenID = c.Bridge.PeerRules[0].MentionOpenID
	}
	if c.Bridge.SelfName == "" && len(c.Bridge.PeerRules) > 0 {
		c.Bridge.SelfName = c.Bridge.PeerRules[0].MentionName
	}
	c.Policy.GroupPolicy = strings.ToLower(strings.TrimSpace(c.Policy.GroupPolicy))
	if c.Policy.GroupPolicy == "" {
		c.Policy.GroupPolicy = "allowlist"
	}
	if c.Policy.GroupPolicy != "allowlist" && c.Policy.GroupPolicy != "open" {
		return fmt.Errorf("policy.group_policy 只能是 allowlist/open")
	}
	c.Policy.AllowBots = strings.ToLower(strings.TrimSpace(c.Policy.AllowBots))
	if c.Policy.AllowBots == "" {
		c.Policy.AllowBots = "mentions"
	}
	if c.Policy.AllowBots != "none" && c.Policy.AllowBots != "mentions" {
		return fmt.Errorf("policy.allow_bots 只能是 none/mentions")
	}
	if c.Policy.CollectiveNames == nil {
		c.Policy.CollectiveNames = []string{"你们几个", "大家"}
	}
	if c.Policy.ReactionCommands == nil {
		c.Policy.ReactionCommands = map[string]string{"OK": "confirm", "ThumbsDown": "cancel"}
	}
	if c.Batch.QuietMS <= 0 {
		c.Batch.QuietMS = 3000
	}
	if c.Batch.MaxMS < c.Batch.QuietMS {
		c.Batch.MaxMS = c.Batch.QuietMS
	}
	if c.Stream.MinIntervalMS < 200 {
		c.Stream.MinIntervalMS = 1000
	}
	if c.Stream.MaxUpdates <= 0 {
		c.Stream.MaxUpdates = 200
	}
	if c.Stream.WarnAfterSeconds <= 0 {
		c.Stream.WarnAfterSeconds = 600
	}
	if c.Stream.StuckAfterSeconds <= c.Stream.WarnAfterSeconds {
		c.Stream.StuckAfterSeconds = c.Stream.WarnAfterSeconds * 2
	}
	if c.Stream.HeartbeatStaleSeconds <= 0 {
		c.Stream.HeartbeatStaleSeconds = 180
	}
	if c.Stream.StuckHeartbeatSeconds <= c.Stream.HeartbeatStaleSeconds {
		c.Stream.StuckHeartbeatSeconds = c.Stream.HeartbeatStaleSeconds * 2
		if c.Stream.StuckHeartbeatSeconds < 600 {
			c.Stream.StuckHeartbeatSeconds = 600
		}
	}
	if c.Stream.WatchIntervalSeconds <= 0 {
		c.Stream.WatchIntervalSeconds = 15
	}
	c.Stream.StuckAlertChat = strings.TrimSpace(c.Stream.StuckAlertChat)
	if c.Dedup.WindowHours <= 0 {
		c.Dedup.WindowHours = 24
	}
	return nil
}

func (c *Config) DataDir() string {
	if c.Bridge.DataDir != "" {
		return c.Bridge.DataDir
	}
	return filepath.Dir(c.Bridge.InboxPath)
}

func (c *Config) OutboxPath() string { return filepath.Join(c.DataDir(), "outbox.jsonl") }
func (c *Config) DedupPath() string  { return filepath.Join(c.DataDir(), "dedup.log") }
func (c *Config) HealthPath() string { return filepath.Join(c.DataDir(), "health.json") }
func (c *Config) TokenCachePath() string {
	return filepath.Join(c.DataDir(), "token_cache.json")
}
func (c *Config) StreamStatePath() string {
	return filepath.Join(c.DataDir(), "streams.json")
}
func (c *Config) PolicyStatePath() string {
	return filepath.Join(c.DataDir(), "policy_state.json")
}
func (c *Config) UsagePath() string { return filepath.Join(c.DataDir(), "api_usage.json") }
func (c *Config) HookStatePath() string {
	return filepath.Join(c.DataDir(), "hook_state.json")
}

// WatchdogLastRunPath is the heartbeat file scripts/listen-watchdog.sh
// rewrites every round (unix seconds). Doctor reads it to distinguish
// "watchdog script never actually ran" (e.g. a scheduler checker judged
// the round a no-op and skipped the script body — 2026-12-29 drift
// repull never fired) from "ran but chose not to act".
func (c *Config) WatchdogLastRunPath() string {
	return filepath.Join(c.DataDir(), "watchdog_last_run")
}

func (c *Config) IsOwner(openID string) bool {
	for _, id := range c.Bridge.AllowOpenIDs {
		if id == openID {
			return true
		}
	}
	return false
}
