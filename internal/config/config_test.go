package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// All configs in this file are synthetic fixtures written to t.TempDir();
// the real config.yaml is never read.

func writeCfg(t *testing.T, body string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func clearEnv(t *testing.T) {
	t.Helper()
	t.Setenv("FEISHU_APP_ID", "")
	t.Setenv("FEISHU_APP_SECRET", "")
	t.Setenv("FEISHU_DOMAIN", "")
}

const credsYAML = `
feishu:
  app_id: cli_fake
  app_secret: secret_fake
`

func TestLoadDefaultsFromMinimalOldConfig(t *testing.T) {
	clearEnv(t)
	p, dir := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Feishu.Domain != "https://open.feishu.cn" {
		t.Errorf("Domain = %q", cfg.Feishu.Domain)
	}
	wantInbox := filepath.Join(dir, "data", "inbox.jsonl")
	if cfg.Bridge.InboxPath != wantInbox {
		t.Errorf("InboxPath = %q, want %q", cfg.Bridge.InboxPath, wantInbox)
	}
	if cfg.Policy.GroupPolicy != "allowlist" {
		t.Errorf("GroupPolicy = %q", cfg.Policy.GroupPolicy)
	}
	if cfg.Policy.AllowBots != "mentions" {
		t.Errorf("AllowBots = %q", cfg.Policy.AllowBots)
	}
	if len(cfg.Policy.CollectiveNames) != 2 || cfg.Policy.CollectiveNames[0] != "你们几个" || cfg.Policy.CollectiveNames[1] != "大家" {
		t.Errorf("CollectiveNames = %v", cfg.Policy.CollectiveNames)
	}
	if cfg.Policy.ReactionCommands["OK"] != "confirm" || cfg.Policy.ReactionCommands["ThumbsDown"] != "cancel" {
		t.Errorf("ReactionCommands = %v", cfg.Policy.ReactionCommands)
	}
	if cfg.Batch.QuietMS != 3000 || cfg.Batch.MaxMS != 10000 {
		t.Errorf("Batch = %+v", cfg.Batch)
	}
	if cfg.Stream.MinIntervalMS != 1000 || cfg.Stream.MaxUpdates != 200 {
		t.Errorf("Stream = %+v", cfg.Stream)
	}
	if cfg.Stream.WarnAfterSeconds != 600 || cfg.Stream.StuckAfterSeconds != 1200 || cfg.Stream.HeartbeatStaleSeconds != 180 || cfg.Stream.StuckHeartbeatSeconds != 600 || cfg.Stream.WatchIntervalSeconds != 15 {
		t.Errorf("Stream watchdog defaults = %+v", cfg.Stream)
	}
	if cfg.Dedup.WindowHours != 24 {
		t.Errorf("WindowHours = %d", cfg.Dedup.WindowHours)
	}
	if cfg.DataDir() != filepath.Join(dir, "data") {
		t.Errorf("DataDir = %q", cfg.DataDir())
	}
	if !cfg.IsOwner("ou_owner_fake") || cfg.IsOwner("ou_someone_else") {
		t.Errorf("IsOwner mismatch: %v", cfg.Bridge.AllowOpenIDs)
	}
}

func TestLoadOldConfigUnknownFieldsIgnored(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  poll_interval_ms: 5000
  legacy_reaction_mode: true
policy:
  group_policy: open
  some_removed_flag: yes
extra_legacy_section:
  nested: value
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("old config with unknown fields should load: %v", err)
	}
	if cfg.Policy.GroupPolicy != "open" {
		t.Errorf("GroupPolicy = %q", cfg.Policy.GroupPolicy)
	}
}

func TestLoadMissingFile(t *testing.T) {
	clearEnv(t)
	missing := filepath.Join(t.TempDir(), "config.yaml")
	if _, err := Load(missing); err == nil || !strings.Contains(err.Error(), "找不到配置文件") {
		t.Errorf("Load missing file err = %v", err)
	}
	cfg, err := LoadForSetup(missing)
	if err != nil {
		t.Fatalf("LoadForSetup missing file: %v", err)
	}
	if cfg.Dedup.WindowHours != 24 || cfg.Policy.GroupPolicy != "allowlist" {
		t.Errorf("LoadForSetup defaults = %+v", cfg)
	}
	if cfg.Path != missing {
		t.Errorf("Path = %q, want %q", cfg.Path, missing)
	}
}

func TestLoadRequiresCredentialsUnlessSetup(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, `
feishu:
  app_id: cli_fake
bridge:
  allow_open_ids: ["ou_owner_fake"]
`)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "缺少飞书凭证") {
		t.Errorf("Load without secret err = %v", err)
	}
	if _, err := LoadForSetup(p); err != nil {
		t.Errorf("LoadForSetup without secret: %v", err)
	}
}

func TestEnvOverridesCredentialsAndDomain(t *testing.T) {
	clearEnv(t)
	t.Setenv("FEISHU_APP_SECRET", "env_secret_fake")
	t.Setenv("FEISHU_DOMAIN", "https://open.larksuite.com/")
	p, _ := writeCfg(t, `
feishu:
  app_id: cli_fake
  app_secret: file_secret_fake
  domain: https://example.invalid
bridge:
  allow_open_ids: ["ou_owner_fake"]
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Feishu.AppSecret != "env_secret_fake" {
		t.Errorf("AppSecret = %q, env should win", cfg.Feishu.AppSecret)
	}
	if cfg.Feishu.Domain != "https://open.larksuite.com" {
		t.Errorf("Domain = %q, want env value with trailing slash trimmed", cfg.Feishu.Domain)
	}
}

func TestNormalizeAllowOpenIDsDedupesAndTrims(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: [" ou_a ", "ou_b", "ou_a", "", "  ", "ou_b"]
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Bridge.AllowOpenIDs) != 2 || cfg.Bridge.AllowOpenIDs[0] != "ou_a" || cfg.Bridge.AllowOpenIDs[1] != "ou_b" {
		t.Errorf("AllowOpenIDs = %v", cfg.Bridge.AllowOpenIDs)
	}
}

func TestPeerRulesNormalizedAndSelfDerived(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  peer_rules:
    - open_id: " ou_peer_fake "
      chat_id: oc_group_fake
      mention_open_id: ou_self_fake
      mention_name: 小满
      name: 阿恬
    - open_id: ou_incomplete_fake
      chat_id: oc_group_fake
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Bridge.PeerRules) != 1 {
		t.Fatalf("PeerRules = %+v, want incomplete rule dropped", cfg.Bridge.PeerRules)
	}
	if cfg.Bridge.PeerRules[0].OpenID != "ou_peer_fake" {
		t.Errorf("rule OpenID not trimmed: %q", cfg.Bridge.PeerRules[0].OpenID)
	}
	if cfg.Bridge.SelfOpenID != "ou_self_fake" {
		t.Errorf("SelfOpenID = %q, want derived from first peer rule", cfg.Bridge.SelfOpenID)
	}
	if cfg.Bridge.SelfName != "小满" {
		t.Errorf("SelfName = %q, want derived from first peer rule", cfg.Bridge.SelfName)
	}
}

// KNOWN LIMITATION (pinned): a peer rule that only sets mention_name (no
// mention_open_id) is dropped by normalize, even though policy.PeerRuleMatch
// has a name-matching path. Name-only peer rules therefore never take effect.
func TestPeerRuleWithOnlyMentionNameIsKept(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  peer_rules:
    - open_id: ou_peer_fake
      chat_id: oc_group_fake
      mention_name: 小满
      name: 阿恬
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Bridge.PeerRules) != 1 || cfg.Bridge.PeerRules[0].MentionName != "小满" {
		t.Errorf("PeerRules = %+v, want name-only rule kept", cfg.Bridge.PeerRules)
	}
}

func TestExplicitSelfWinsOverPeerRuleDerivation(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  self_open_id: ou_explicit_self
  self_name: 显式名
  peer_rules:
    - open_id: ou_peer_fake
      chat_id: oc_group_fake
      mention_open_id: ou_self_fake
      mention_name: 小满
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bridge.SelfOpenID != "ou_explicit_self" || cfg.Bridge.SelfName != "显式名" {
		t.Errorf("Self = %q/%q", cfg.Bridge.SelfOpenID, cfg.Bridge.SelfName)
	}
}

func TestPolicyValidation(t *testing.T) {
	clearEnv(t)
	cases := []struct {
		name    string
		yaml    string
		wantErr string
		check   func(*Config) bool
	}{
		{"group open uppercase", "policy:\n  group_policy: OPEN\n", "", func(c *Config) bool { return c.Policy.GroupPolicy == "open" }},
		{"group bogus", "policy:\n  group_policy: bogus\n", "group_policy", nil},
		{"bots none", "policy:\n  allow_bots: none\n", "", func(c *Config) bool { return c.Policy.AllowBots == "none" }},
		{"bots bogus", "policy:\n  allow_bots: sometimes\n", "allow_bots", nil},
		{"bots case", "policy:\n  allow_bots: Mentions\n", "", func(c *Config) bool { return c.Policy.AllowBots == "mentions" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := writeCfg(t, credsYAML+"bridge:\n  allow_open_ids: [\"ou_owner_fake\"]\n"+tc.yaml)
			cfg, err := Load(p)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.check != nil && !tc.check(cfg) {
				t.Errorf("check failed: %+v", cfg.Policy)
			}
		})
	}
}

func TestNumericClamps(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
batch:
  quiet_ms: 5000
  max_ms: 1000
stream:
  min_interval_ms: 100
  max_updates: 0
dedup:
  window_hours: -3
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Batch.QuietMS != 5000 || cfg.Batch.MaxMS != 5000 {
		t.Errorf("Batch = %+v, want max raised to quiet", cfg.Batch)
	}
	if cfg.Stream.MinIntervalMS != 1000 {
		t.Errorf("MinIntervalMS = %d, want 100 clamped to 1000", cfg.Stream.MinIntervalMS)
	}
	if cfg.Stream.MaxUpdates != 200 {
		t.Errorf("MaxUpdates = %d", cfg.Stream.MaxUpdates)
	}
	if cfg.Dedup.WindowHours != 24 {
		t.Errorf("WindowHours = %d", cfg.Dedup.WindowHours)
	}
}

func TestStreamMinIntervalBoundary(t *testing.T) {
	clearEnv(t)
	for in, want := range map[int]int{199: 1000, 200: 200, 250: 250} {
		p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
stream:
  min_interval_ms: `+itoa(in)+`
`)
		cfg, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Stream.MinIntervalMS != want {
			t.Errorf("min_interval_ms %d -> %d, want %d", in, cfg.Stream.MinIntervalMS, want)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

// KNOWN LIMITATION (pinned): collective_names: [] cannot disable collective
// wake-up; normalize restores the defaults whenever the list is empty.
func TestCollectiveNamesEmptyDisablesCollective(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
policy:
  collective_names: []
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Policy.CollectiveNames) != 0 {
		t.Errorf("CollectiveNames = %v, want empty disables collective", cfg.Policy.CollectiveNames)
	}
}

func TestCollectiveNamesCustomPreserved(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
policy:
  collective_names: ["各位", "团队"]
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Policy.CollectiveNames) != 2 || cfg.Policy.CollectiveNames[0] != "各位" {
		t.Errorf("CollectiveNames = %v", cfg.Policy.CollectiveNames)
	}
}

func TestReactionCommandsCustomReplacesDefaults(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
policy:
  reaction_commands:
    FIRE: hype
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.ReactionCommands["FIRE"] != "hype" {
		t.Errorf("ReactionCommands = %v, want FIRE:hype present", cfg.Policy.ReactionCommands)
	}
	if _, ok := cfg.Policy.ReactionCommands["OK"]; ok {
		t.Errorf("ReactionCommands = %v, want custom map to replace defaults", cfg.Policy.ReactionCommands)
	}
}

func TestDataDirOwnsDefaultInboxOnly(t *testing.T) {
	clearEnv(t)
	// Explicit data_dir + default inbox -> inbox moves under data_dir.
	p, dir := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  data_dir: ./state
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir() != filepath.Join(dir, "state") {
		t.Errorf("DataDir = %q", cfg.DataDir())
	}
	if cfg.Bridge.InboxPath != filepath.Join(dir, "state", "inbox.jsonl") {
		t.Errorf("InboxPath = %q, want under data_dir", cfg.Bridge.InboxPath)
	}

	// Explicit data_dir + custom inbox -> custom inbox stays authoritative.
	p2, dir2 := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  data_dir: ./state
  inbox_path: ./custom/in.jsonl
`)
	cfg2, err := Load(p2)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Bridge.InboxPath != filepath.Join(dir2, "custom", "in.jsonl") {
		t.Errorf("InboxPath = %q, want custom path kept", cfg2.Bridge.InboxPath)
	}
	if cfg2.OutboxPath() != filepath.Join(dir2, "state", "outbox.jsonl") {
		t.Errorf("OutboxPath = %q, want under data_dir", cfg2.OutboxPath())
	}
}

func TestDerivedPaths(t *testing.T) {
	clearEnv(t)
	p, dir := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "data")
	wants := map[string]string{
		"OutboxPath":          filepath.Join(data, "outbox.jsonl"),
		"DedupPath":           filepath.Join(data, "dedup.log"),
		"HealthPath":          filepath.Join(data, "health.json"),
		"TokenCachePath":      filepath.Join(data, "token_cache.json"),
		"StreamStatePath":     filepath.Join(data, "streams.json"),
		"PolicyStatePath":     filepath.Join(data, "policy_state.json"),
		"UsagePath":           filepath.Join(data, "api_usage.json"),
		"HookStatePath":       filepath.Join(data, "hook_state.json"),
		"WatchdogLastRunPath": filepath.Join(data, "watchdog_last_run"),
	}
	got := map[string]string{
		"OutboxPath": cfg.OutboxPath(), "DedupPath": cfg.DedupPath(),
		"HealthPath": cfg.HealthPath(), "TokenCachePath": cfg.TokenCachePath(),
		"StreamStatePath": cfg.StreamStatePath(), "PolicyStatePath": cfg.PolicyStatePath(),
		"UsagePath": cfg.UsagePath(), "HookStatePath": cfg.HookStatePath(), "WatchdogLastRunPath": cfg.WatchdogLastRunPath(),
	}
	for k, want := range wants {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

func TestAbsoluteInboxPathPreserved(t *testing.T) {
	clearEnv(t)
	abs := filepath.Join(t.TempDir(), "elsewhere", "inbox.jsonl")
	p, _ := writeCfg(t, credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
  inbox_path: `+abs+`
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bridge.InboxPath != abs {
		t.Errorf("InboxPath = %q, want %q", cfg.Bridge.InboxPath, abs)
	}
	if cfg.DataDir() != filepath.Dir(abs) {
		t.Errorf("DataDir = %q, want inbox dir", cfg.DataDir())
	}
}

func TestDomainTrailingSlashTrimmed(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, `
feishu:
  app_id: cli_fake
  app_secret: secret_fake
  domain: "https://open.feishu.cn///"
bridge:
  allow_open_ids: ["ou_owner_fake"]
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Feishu.Domain != "https://open.feishu.cn" {
		t.Errorf("Domain = %q", cfg.Feishu.Domain)
	}
}

func TestLoadBadYAML(t *testing.T) {
	clearEnv(t)
	p, _ := writeCfg(t, "feishu: [unclosed\n")
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "解析配置失败") {
		t.Errorf("err = %v", err)
	}
}

func TestLoadEmptyPathDefaultsToConfigYAML(t *testing.T) {
	clearEnv(t)
	// Load("") resolves config.yaml relative to CWD; run inside a temp dir
	// so no real config is touched.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(credsYAML+`
bridge:
  allow_open_ids: ["ou_owner_fake"]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bridge.InboxPath != filepath.Join(dir, "data", "inbox.jsonl") {
		t.Errorf("InboxPath = %q", cfg.Bridge.InboxPath)
	}
}

func TestBackfillIntervalDefaultAndExplicitZero(t *testing.T) {
	var b Bridge
	if got := b.BackfillInterval(); got != 60 {
		t.Fatalf("unset 应默认 60, got %d", got)
	}
	zero := 0
	b.BackfillIntervalSeconds = &zero
	if got := b.BackfillInterval(); got != 0 {
		t.Fatalf("显式 0 应关闭, got %d", got)
	}
	neg := -5
	b.BackfillIntervalSeconds = &neg
	if got := b.BackfillInterval(); got != 0 {
		t.Fatalf("负数应按关闭处理, got %d", got)
	}
}
