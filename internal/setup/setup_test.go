package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/larksuite/oapi-sdk-go/v3/scene/registration"

	"github.com/BerBai/feishu-bridge-go/internal/config"
)

func TestBuildAddons(t *testing.T) {
	addons := BuildAddons(false)
	if addons.Preset == nil || *addons.Preset {
		t.Fatalf("Preset = %v, want false pointer", addons.Preset)
	}
	wantScopes := []string{"im:message", "im:message:send_as_bot", "im:message.p2p_msg:readonly", "im:message.group_at_msg:readonly", "im:message.group_at_msg.include_bot:readonly", "im:chat:readonly", "im:chat.members:read", "im:resource", "im:message.reactions:read", "im:message:update", "docx:document:readonly", "wiki:wiki:readonly", "sheets:spreadsheet:readonly", "bitable:app:readonly"}
	if strings.Join(addons.Scopes.Tenant, ",") != strings.Join(wantScopes, ",") {
		t.Fatalf("scopes = %v", addons.Scopes.Tenant)
	}
	// Manual remediation must list every base scope (single source).
	remediation := ManualRemediation()
	for _, scope := range BaseScopes {
		if !strings.Contains(remediation, scope) {
			t.Fatalf("ManualRemediation missing scope %s: %s", scope, remediation)
		}
	}
	if len(addons.Events.Items.Tenant) != 3 || addons.Callbacks.Items[0] != "card.action.trigger" {
		t.Fatalf("events/callbacks = %+v %+v", addons.Events, addons.Callbacks)
	}
	withGroup := BuildAddons(true)
	if withGroup.Scopes.Tenant[len(withGroup.Scopes.Tenant)-1] != "im:message.group_msg" {
		t.Fatalf("group scope missing: %v", withGroup.Scopes.Tenant)
	}
}

func TestWriteMergedConfigPreservesPeerRulesAndLocksOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	initial := "feishu:\n  app_id: cli_old\n  app_secret: old-secret\nbridge:\n  inbox_path: ./data/inbox.jsonl\n  allow_open_ids: [ou_old]\n  peer_rules:\n    - name: Peer\n      open_id: ou_peer\n      chat_id: oc_group\n      mention_open_id: ou_bot\n      mention_name: 小满\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := &registration.RegisterAppResult{ClientID: "cli_new", ClientSecret: "new-secret"}
	backup, err := writeMergedConfig(path, reg, "ou_owner", false, "https://open.feishu.cn", "小满", true)
	if err != nil {
		t.Fatal(err)
	}
	if backup == "" {
		t.Fatal("backup path empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %04o", info.Mode().Perm())
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Feishu.AppID != "cli_new" || len(cfg.Bridge.AllowOpenIDs) != 1 || cfg.Bridge.AllowOpenIDs[0] != "ou_owner" {
		t.Fatalf("merged cfg = %+v", cfg)
	}
	if len(cfg.Bridge.PeerRules) != 1 || cfg.Bridge.PeerRules[0].OpenID != "ou_peer" {
		t.Fatalf("peer rules not preserved: %+v", cfg.Bridge.PeerRules)
	}
	if cfg.Policy.GroupPolicy != "allowlist" || cfg.Batch.QuietMS != 3000 || cfg.Stream.MaxUpdates != 200 {
		t.Fatalf("defaults missing: %+v %+v %+v", cfg.Policy, cfg.Batch, cfg.Stream)
	}
}
