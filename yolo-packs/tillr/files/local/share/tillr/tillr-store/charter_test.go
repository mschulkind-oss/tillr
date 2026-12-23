package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestInitAndDefinitionCharterFlag(t *testing.T) {
	charterRoot := t.TempDir()
	bundleDir := filepath.Join(charterRoot, "ext-charter")
	if err := os.MkdirAll(filepath.Join(bundleDir, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	defJSON := `{"definition":"ext-charter","version":1,"states":["queued","blocked","closed","published"],"ready":"queued","blocked":"blocked","closed":"closed","finished":["published","closed"],"transitions":[{"from":"queued","to":"published"}],"prerequisites":[],"completes":"hook","brief_template":"brief.md","hooks":{"argv":["./hook.sh"],"names":["complete-item"]}}`
	if err := os.WriteFile(filepath.Join(bundleDir, "definition.json"), []byte(defJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_CHARTER_PATH", charterRoot)

	// Mutual exclusion with --definition.
	storePath := filepath.Join(t.TempDir(), "state.db")
	if _, code := initFace([]string{"--store", storePath, "--definition", "git-lean", "--charter", "ext-charter"}); code != record.ExitUsage {
		t.Fatalf("expected ExitUsage when both --definition and --charter passed, got %d", code)
	}

	// init --charter <name> resolves via TILLR_CHARTER_PATH and records definition.
	if _, code := initFace([]string{"--store", storePath, "--charter", "ext-charter"}); code != record.ExitOK {
		t.Fatalf("init --charter ext-charter failed with code %d", code)
	}
	env, code := definitionFace([]string{"--store", storePath})
	if code != record.ExitOK {
		t.Fatalf("definition read failed with code %d", code)
	}
	if string(env.Payload) == "" || !containsString(string(env.Payload), `"charter":"ext-charter"`) {
		t.Fatalf("unexpected charter payload: %s", env.Payload)
	}
	if env.Kind != "store.charter" {
		t.Fatalf("definition alias kind = %q", env.Kind)
	}
	preferred, code := charterFace([]string{"--store", storePath})
	if code != record.ExitOK || preferred.Kind != "store.charter" {
		t.Fatalf("charter face = kind %q, code %d", preferred.Kind, code)
	}

	// init --charter <dir-path> also works.
	storePath2 := filepath.Join(t.TempDir(), "state2.db")
	if _, code := initFace([]string{"--store", storePath2, "--charter", bundleDir}); code != record.ExitOK {
		t.Fatalf("init --charter <bundleDir> failed with code %d", code)
	}
}

func containsString(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
