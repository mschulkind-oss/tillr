package userenv

import (
	"path/filepath"
	"testing"
)

func TestApplySetsTheContractAndStripsGitSelection(t *testing.T) {
	scratch := t.TempDir()
	env := map[string]string{
		"TZ":                      "Asia/Tokyo",
		"GIT_CEILING_DIRECTORIES": "/keep",
		"GIT_CONFIG_KEY_0":        "maintenance.auto",
		"GIT_CONFIG_VALUE_0":      "false",
		"GIT_CONFIG_KEY_1":        "gc.auto",
		"GIT_CONFIG_VALUE_1":      "0",
	}
	for _, k := range GitSelectionVars {
		env[k] = "/outer"
	}
	for _, k := range GitConfigOverrideVars {
		env[k] = "outer"
	}
	gotmp := Apply(env, scratch)
	if gotmp != filepath.Join(scratch, "gotmp") || env["GOTMPDIR"] != gotmp || env["TMPDIR"] != scratch || env["YOLO_DURABLE_DIR"] != scratch || env["TILLR_NOTIFY_DIR"] != filepath.Join(scratch, "n") {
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
	for _, k := range append(GitConfigOverrideVars, "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1") {
		if _, ok := env[k]; ok {
			t.Errorf("%s not stripped", k)
		}
	}
}
