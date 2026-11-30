package userenv

import (
	"path/filepath"
	"testing"
)

func TestApplySetsTheContractAndStripsGitSelection(t *testing.T) {
	scratch := t.TempDir()
	env := map[string]string{"TZ": "Asia/Tokyo", "GIT_CEILING_DIRECTORIES": "/keep"}
	for _, k := range GitSelectionVars {
		env[k] = "/outer"
	}
	gotmp := Apply(env, scratch)
	if gotmp != filepath.Join(scratch, "gotmp") || env["GOTMPDIR"] != gotmp || env["TMPDIR"] != scratch || env["YOLO_DURABLE_DIR"] != scratch {
		t.Fatalf("scratch paths wrong: %v", env)
	}
	if env["GIT_CONFIG_NOSYSTEM"] != "1" || env["GIT_CONFIG_GLOBAL"] != filepath.Join(scratch, "gitconfig") || env["TZ"] != "UTC" {
		t.Fatalf("git/tz settings wrong: %v", env)
	}
	if got := filepath.SplitList(env["GIT_CEILING_DIRECTORIES"]); len(got) != 2 || got[0] != "/keep" || got[1] != scratch {
		t.Fatalf("ceiling = %q", env["GIT_CEILING_DIRECTORIES"])
	}
	for _, k := range GitSelectionVars {
		if _, ok := env[k]; ok {
			t.Errorf("%s not stripped", k)
		}
	}
}
