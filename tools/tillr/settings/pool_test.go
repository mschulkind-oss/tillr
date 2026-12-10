package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPoolDefaultsWhenOmitted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	got, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !got.Pool.Enabled || got.Pool.EnabledSet {
		t.Fatalf("default Pool.Enabled = %v (set=%v), want true (set=false)", got.Pool.Enabled, got.Pool.EnabledSet)
	}
	if len(got.Pool.PreservePaths) != 0 || len(got.Pool.Lockfiles) != 0 || len(got.Pool.DepsSyncCmd) != 0 || got.Pool.Tier2Dir != "" {
		t.Fatalf("unexpected non-empty defaults: %+v", got.Pool)
	}
}

func TestPoolParsesValidConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tomlBody := `
[pool]
enabled = true
preserve_paths = ["node_modules/", ".venv", "target", "node_modules"]
lockfiles = ["package-lock.json", "uv.lock"]
deps_sync_cmd = ["npm", "ci"]
tier2_dir = "/work/tillr-scratch"
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !got.Pool.Enabled || !got.Pool.EnabledSet {
		t.Fatalf("Pool.Enabled = %v (set=%v), want true (set=true)", got.Pool.Enabled, got.Pool.EnabledSet)
	}
	wantPreserve := []string{"node_modules", ".venv", "target"}
	if !reflect.DeepEqual(got.Pool.PreservePaths, wantPreserve) {
		t.Fatalf("PreservePaths = %v, want %v", got.Pool.PreservePaths, wantPreserve)
	}
	wantLockfiles := []string{"package-lock.json", "uv.lock"}
	if !reflect.DeepEqual(got.Pool.Lockfiles, wantLockfiles) {
		t.Fatalf("Lockfiles = %v, want %v", got.Pool.Lockfiles, wantLockfiles)
	}
	wantCmd := []string{"npm", "ci"}
	if !reflect.DeepEqual(got.Pool.DepsSyncCmd, wantCmd) {
		t.Fatalf("DepsSyncCmd = %v, want %v", got.Pool.DepsSyncCmd, wantCmd)
	}
	if got.Pool.Tier2Dir != "/work/tillr-scratch" {
		t.Fatalf("Tier2Dir = %q, want /work/tillr-scratch", got.Pool.Tier2Dir)
	}

	// ReadPool returns the same config.
	p, err := ReadPool(dir)
	if err != nil {
		t.Fatalf("ReadPool: %v", err)
	}
	if !reflect.DeepEqual(p, got.Pool) {
		t.Fatalf("ReadPool = %+v, want %+v", p, got.Pool)
	}
}

func TestPoolDepsSyncCmdShellString(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tomlBody := `
[pool]
enabled = false
deps_sync_cmd = "npm ci && uv sync"
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadPool(dir)
	if err != nil {
		t.Fatalf("ReadPool: %v", err)
	}
	if p.Enabled || !p.EnabledSet {
		t.Fatalf("Pool.Enabled = %v (set=%v), want false (set=true)", p.Enabled, p.EnabledSet)
	}
	want := []string{"sh", "-c", "npm ci && uv sync"}
	if !reflect.DeepEqual(p.DepsSyncCmd, want) {
		t.Fatalf("DepsSyncCmd = %v, want %v", p.DepsSyncCmd, want)
	}
}

func TestPoolRejectsInvalidConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name:    "unknown key",
			toml:    "[pool]\nunknown = 1\n",
			wantErr: "pool.unknown",
		},
		{
			name:    "escape preserve path",
			toml:    "[pool]\npreserve_paths = [\"../escape\"]\n",
			wantErr: "pool.preserve_paths[0]",
		},
		{
			name:    "dotgit preserve path",
			toml:    "[pool]\npreserve_paths = [\".git\"]\n",
			wantErr: "pool.preserve_paths[0]",
		},
		{
			name:    "bad enabled type",
			toml:    "[pool]\nenabled = \"yes\"\n",
			wantErr: "pool.enabled",
		},
		{
			name:    "bad deps_sync_cmd type",
			toml:    "[pool]\ndeps_sync_cmd = 123\n",
			wantErr: "pool.deps_sync_cmd",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tc.toml), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Read(dir)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Read err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
