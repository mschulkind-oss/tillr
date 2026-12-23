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
	if !reflect.DeepEqual(got.Pool, Pool{}) {
		t.Fatalf("default Pool = %+v, want zero Pool", got.Pool)
	}
	if len(got.Pool.PreservePaths) != 0 || len(got.Pool.Lockfiles) != 0 || len(got.Pool.DepsSyncCmd) != 0 || len(got.Pool.SharedDeps) != 0 {
		t.Fatalf("unexpected non-empty defaults: %+v", got.Pool)
	}
}

func TestPoolParsesValidConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tomlBody := `
[pool]
preserve_paths = ["node_modules/", ".venv", "target", "node_modules"]
lockfiles = ["package-lock.json", "uv.lock"]
deps_sync_cmd = ["npm", "ci"]
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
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

	// ReadPool returns the same config.
	p, err := ReadPool(dir)
	if err != nil {
		t.Fatalf("ReadPool: %v", err)
	}
	if !reflect.DeepEqual(p, got.Pool) {
		t.Fatalf("ReadPool = %+v, want %+v", p, got.Pool)
	}
}

func TestPoolParsesSharedDependencies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tomlBody := `
[[pool.shared_deps]]
path = "node_modules/"
lockfiles = ["package-lock.json"]

[[pool.shared_deps]]
path = "frontend/.venv"
lockfiles = ["frontend/pyproject.toml", "frontend/uv.lock"]
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPool(dir)
	if err != nil {
		t.Fatalf("ReadPool: %v", err)
	}
	want := []SharedDependency{
		{Path: "node_modules", Lockfiles: []string{"package-lock.json"}},
		{Path: "frontend/.venv", Lockfiles: []string{"frontend/pyproject.toml", "frontend/uv.lock"}},
	}
	if !reflect.DeepEqual(got.SharedDeps, want) {
		t.Fatalf("SharedDeps = %#v, want %#v", got.SharedDeps, want)
	}
}

func TestPoolDepsSyncCmdShellString(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tomlBody := `
[pool]
deps_sync_cmd = "npm ci && uv sync"
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := ReadPool(dir)
	if err != nil {
		t.Fatalf("ReadPool: %v", err)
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
			name:    "retired enabled key",
			toml:    "[pool]\nenabled = true\n",
			wantErr: "pool.enabled",
		},
		{
			name:    "retired tier2_dir key",
			toml:    "[pool]\ntier2_dir = \"/work/tillr-scratch\"\n",
			wantErr: "pool.tier2_dir",
		},
		{
			name:    "bad deps_sync_cmd type",
			toml:    "[pool]\ndeps_sync_cmd = 123\n",
			wantErr: "pool.deps_sync_cmd",
		},
		{
			name:    "shared dependency path NUL",
			toml:    "[[pool.shared_deps]]\npath = \"node\\u0000_modules\"\nlockfiles = [\"package-lock.json\"]\n",
			wantErr: "pool.shared_deps[0].path",
		},
		{
			name:    "shared dependency missing lockfiles",
			toml:    "[[pool.shared_deps]]\npath = \"node_modules\"\n",
			wantErr: "pool.shared_deps[0]",
		},
		{
			name:    "shared dependency duplicate path",
			toml:    "[[pool.shared_deps]]\npath = \"node_modules\"\nlockfiles = [\"package-lock.json\"]\n[[pool.shared_deps]]\npath = \"node_modules/\"\nlockfiles = [\"npm-shrinkwrap.json\"]\n",
			wantErr: "duplicate shared dependency path",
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

func TestPoolStartupLineOmitsRetiredKeys(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if line := mustRead(t, dir).StartupLine(); strings.Contains(line, "pool.") {
		t.Fatalf("StartupLine with no [pool] mentions pool: %s", line)
	}
	tomlBody := `
[pool]
preserve_paths = ["node_modules"]
lockfiles = ["uv.lock"]
deps_sync_cmd = ["uv", "sync"]
shared_deps = []
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	line := mustRead(t, dir).StartupLine()
	if strings.Contains(line, "pool.enabled") || strings.Contains(line, "pool.tier2_dir") {
		t.Fatalf("StartupLine still names retired pool keys: %s", line)
	}
	if !strings.Contains(line, "pool.preserve_paths=1 pool.lockfiles=1 pool.deps_sync_cmd=2 pool.shared_deps=0") {
		t.Fatalf("StartupLine missing live pool counts: %s", line)
	}
}

func mustRead(t *testing.T, dir string) Settings {
	t.Helper()
	s, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return s
}
