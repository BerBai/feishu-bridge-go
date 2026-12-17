package policy

import (
	"os"
	"strings"
	"testing"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
)

// TestOfflineReplayAgainstPythonDesignatedLogic is an opt-in migration check.
// Set FEISHU_REPLAY_CONFIG to a real bridge config to replay its inbox through
// the Go policy layer and compare automatic-Get decisions with the Python
// bridge's designated-responder truth table. The test logs aggregate counts
// only; it never prints message text or identifiers.
func TestOfflineReplayAgainstPythonDesignatedLogic(t *testing.T) {
	configPath := os.Getenv("FEISHU_REPLAY_CONFIG")
	if configPath == "" {
		t.Skip("FEISHU_REPLAY_CONFIG not set")
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	store := inbox.New(cfg.Bridge.InboxPath, nil)
	all := replayAllRecords(t, cfg.Bridge.InboxPath)
	ev := New(cfg, store.ParentAuthor, nil)
	var accepted, rejected, agree, goOnly, pyOnly int
	reasons := map[string]int{}
	for _, rec := range all {
		dec := ev.Evaluate(rec)
		if !dec.Accept {
			rejected++
			reasons["reject:"+dec.Reason]++
			continue
		}
		accepted++
		py := pythonDesignated(cfg, rec)
		switch {
		case dec.Features.AutoGet == py:
			agree++
		case dec.Features.AutoGet && !py:
			goOnly++
			reasons["go_only:"+dec.Features.DesignatedReason]++
		default:
			pyOnly++
			reasons["py_only:"+dec.Features.DesignatedReason]++
		}
	}
	t.Logf("replay records=%d accepted=%d rejected=%d agree=%d go_only=%d py_only=%d reasons=%v", len(all), accepted, rejected, agree, goOnly, pyOnly, reasons)
	if rejected > 0 {
		t.Fatalf("replay rejected %d records already accepted by Python inbox", rejected)
	}
}

func replayAllRecords(t *testing.T, path string) []*inbox.Record {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []*inbox.Record
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec inbox.Record
		if err := rec.UnmarshalJSON([]byte(line)); err == nil && rec.MessageID != "" {
			cp := rec
			out = append(out, &cp)
		}
	}
	return out
}

func pythonDesignated(cfg *config.Config, rec *inbox.Record) bool {
	if rec.ChatType != "group" {
		return true
	}
	if PeerRuleMatch(cfg, rec) != nil {
		return true
	}
	if len(rec.Mentions) > 0 {
		for _, m := range rec.Mentions {
			if m.OpenID != "" && m.OpenID == cfg.Bridge.SelfOpenID {
				return true
			}
			if m.OpenID == "" && m.Name == cfg.Bridge.SelfName {
				return true
			}
		}
		return false
	}
	return cfg.Bridge.SelfName != "" && strings.Contains(rec.Text, cfg.Bridge.SelfName)
}
