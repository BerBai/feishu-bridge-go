package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScriptVersion(t *testing.T) {
	if v := scriptVersion("#!/usr/bin/env bash\n# bridge-watchdog-version: 2\nset -u\n"); v != 2 {
		t.Errorf("watchdog marker = %d, want 2", v)
	}
	if v := scriptVersion("# bridge-run-listen-version: 3\n"); v != 3 {
		t.Errorf("run-listen marker = %d, want 3", v)
	}
	if v := scriptVersion("#!/usr/bin/env bash\nset -u\n"); v != 0 {
		t.Errorf("no marker = %d, want 0", v)
	}
}

// The shipped scripts must carry the expected marker, otherwise every
// doctor run warns about the repo's own copy.
func TestShippedScriptsCarryExpectedVersion(t *testing.T) {
	for _, name := range []string{"listen-watchdog.sh", "run_listen.sh"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if v := scriptVersion(string(raw)); v != expectedScriptVersion {
			t.Errorf("scripts/%s version = %d, want %d", name, v, expectedScriptVersion)
		}
	}
}

func TestMissingScopes(t *testing.T) {
	missing := missingScopes(
		[]string{"im:message", "im:chat:readonly", "im:chat.members:read"},
		[]string{"im:message", "im:message.group_msg"},
	)
	if len(missing) != 2 || missing[0] != "im:chat:readonly" || missing[1] != "im:chat.members:read" {
		t.Fatalf("missing = %v", missing)
	}
	if m := missingScopes([]string{"a"}, []string{"a", "b"}); len(m) != 0 {
		t.Fatalf("missing = %v, want none", m)
	}
}
