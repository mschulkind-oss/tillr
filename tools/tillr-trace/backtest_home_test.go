package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStageAndScrubTempHome(t *testing.T) {
	srcHome := t.TempDir()
	realCred := filepath.Join(srcHome, "real-auth.json")
	if err := os.WriteFile(realCred, []byte(`{"token":"secret"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	piDir := filepath.Join(srcHome, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlinked credential must be dereferenced as a regular 0600 file.
	if err := os.Symlink(realCred, filepath.Join(piDir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	// Session history must never be copied.
	sessDir := filepath.Join(piDir, "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "old.jsonl"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	runHome := filepath.Join(t.TempDir(), "run-home")
	staged, env, err := stageTempHome(runHome, srcHome, harnessCredentialFiles("pi"))
	if err != nil {
		t.Fatalf("stageTempHome: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged = %v, want 1 file", staged)
	}
	info, err := os.Lstat(staged[0])
	if err != nil {
		t.Fatalf("lstat staged: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("staged credential must not be a symlink")
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("staged perm = %o, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(runHome, ".pi", "agent", "sessions")); !os.IsNotExist(err) {
		t.Fatalf("session history should not be copied into runHome")
	}
	if !slices.Contains(env, "HOME="+runHome) {
		t.Fatalf("env missing HOME=%s", runHome)
	}
	for _, k := range []string{"XDG_CONFIG_HOME=", "XDG_DATA_HOME=", "XDG_STATE_HOME=", "XDG_CACHE_HOME="} {
		found := false
		for _, kv := range env {
			if strings.HasPrefix(kv, k) && strings.Contains(kv, runHome) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("env missing %s under %s", k, runHome)
		}
	}

	if err := scrubTempHome(runHome, staged); err != nil {
		t.Fatalf("scrubTempHome: %v", err)
	}
	if _, err := os.Stat(staged[0]); !os.IsNotExist(err) {
		t.Fatalf("staged credential %s still exists after scrub", staged[0])
	}
}

func TestStageTempHomeRejectsTraversal(t *testing.T) {
	if _, _, err := stageTempHome(t.TempDir(), t.TempDir(), []string{"../escape"}); err == nil {
		t.Fatal("expected traversal path error")
	}
	if _, _, err := stageTempHome(t.TempDir(), t.TempDir(), []string{"/abs/path"}); err == nil {
		t.Fatal("expected absolute path error")
	}
}

func TestStageTempHomeCopiesYoloAgentEnv(t *testing.T) {
	srcHome := t.TempDir()
	envDir := filepath.Join(srcHome, ".config", "yolo-agent-env")
	providerDir := filepath.Join(envDir, "provider-keys")
	if err := os.MkdirAll(providerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	piEnv := filepath.Join(envDir, "pi.sh")
	if err := os.WriteFile(piEnv, []byte("export FOO=bar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	providerEnv := filepath.Join(providerDir, "pi.sh")
	if err := os.WriteFile(providerEnv, []byte("export OPENROUTER_API_KEY=dummy\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runHome := filepath.Join(t.TempDir(), "run-home")
	staged, _, err := stageTempHome(runHome, srcHome, harnessCredentialFiles("pi"))
	if err != nil {
		t.Fatalf("stageTempHome: %v", err)
	}
	if len(staged) != 2 {
		t.Fatalf("staged = %v, want 2 files", staged)
	}
	for _, rel := range []string{
		filepath.Join(".config", "yolo-agent-env", "pi.sh"),
		filepath.Join(".config", "yolo-agent-env", "provider-keys", "pi.sh"),
	} {
		dst := filepath.Join(runHome, rel)
		info, err := os.Stat(dst)
		if err != nil {
			t.Fatalf("stat %s: %v", dst, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm = %o, want 0600", dst, info.Mode().Perm())
		}
	}

	if err := scrubTempHome(runHome, staged); err != nil {
		t.Fatalf("scrubTempHome: %v", err)
	}
	for _, p := range staged {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("staged env file %s still exists after scrub", p)
		}
	}
}
