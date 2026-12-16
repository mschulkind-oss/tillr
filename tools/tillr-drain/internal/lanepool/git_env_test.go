package lanepool

import (
	"strings"
	"testing"
)

func envMapOf(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func TestSlotGitSpecScrubsAmbientGitOverridesWithEmptyExtra(t *testing.T) {
	t.Setenv("GIT_DIR", "/ambient/.git")
	t.Setenv("GIT_INDEX_FILE", "/ambient/index")
	env := envMapOf(slotGitSpec("/repo/.tillr/slot", "/repo", nil).Build())
	for _, k := range []string{"GIT_DIR", "GIT_INDEX_FILE"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s leaked into slot git env", k)
		}
	}
	if !strings.Contains(env["GIT_CEILING_DIRECTORIES"], "/repo") {
		t.Errorf("GIT_CEILING_DIRECTORIES = %q, want repo ceiling", env["GIT_CEILING_DIRECTORIES"])
	}
}

func TestSlotGitSpecKeepsIntentionalExtras(t *testing.T) {
	t.Setenv("GIT_DIR", "/ambient/.git")
	env := envMapOf(slotGitSpec("/repo/.tillr/slot", "/repo", []string{"GIT_INDEX_FILE=/tmp/idx", "GIT_OPTIONAL_LOCKS=0"}).Build())
	if env["GIT_INDEX_FILE"] != "/tmp/idx" {
		t.Errorf("GIT_INDEX_FILE = %q, want caller override /tmp/idx", env["GIT_INDEX_FILE"])
	}
	if env["GIT_OPTIONAL_LOCKS"] != "0" {
		t.Errorf("GIT_OPTIONAL_LOCKS = %q, want 0", env["GIT_OPTIONAL_LOCKS"])
	}
	if _, ok := env["GIT_DIR"]; ok {
		t.Errorf("ambient GIT_DIR leaked alongside extras")
	}
}
