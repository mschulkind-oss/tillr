package restart

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPathCandidateWithResolvesPATHAtCallTime(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(dir, "cellar", "tillr-drain")
	live := filepath.Join(dir, "live", "tillr-drain")
	var found string
	lookPath := func(name string) (string, error) {
		if name != "tillr-drain" {
			t.Fatalf("looked up %q, want tillr-drain", name)
		}
		if found == "" {
			return "", os.ErrNotExist
		}
		return found, nil
	}
	candidate := PathCandidateWith(fallback, lookPath, func(string) string { return "" })
	if got, err := candidate(context.Background()); err != nil || got != fallback {
		t.Fatalf("candidate with no PATH hit = %q, %v; want fallback %q", got, err, fallback)
	}
	found = live
	if got, err := candidate(context.Background()); err != nil || got != live {
		t.Fatalf("candidate after install = %q, %v; want PATH binary %q", got, err, live)
	}
}

// A launcher naming the running build must not override a tillr-drain found on PATH: the
// PATH binary is the one a restart adopts.
func TestPathCandidateWithPATHOverridesLauncher(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(dir, "current-build")
	if err := os.WriteFile(current, []byte("build"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "launcher")
	script := "#!/bin/sh\necho " + current + "\n"
	if err := os.WriteFile(launcher, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "live", "tillr-drain")
	lookPath := func(string) (string, error) { return live, nil }
	getEnv := func(key string) string {
		if key == LauncherEnv {
			return launcher
		}
		return ""
	}
	got, err := PathCandidateWith(current, lookPath, getEnv)(context.Background())
	if err != nil || got != live {
		t.Fatalf("candidate = %q, %v; want the PATH binary %q, not the launcher's %q", got, err, live, current)
	}
}

// With no tillr-drain on PATH, the launcher still names the build a restart runs.
func TestPathCandidateWithFallsBackToLauncherWithoutPATH(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(dir, "current-build")
	if err := os.WriteFile(current, []byte("build"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "launcher")
	script := "#!/bin/sh\necho " + current + "\n"
	if err := os.WriteFile(launcher, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	lookPath := func(string) (string, error) { return "", os.ErrNotExist }
	getEnv := func(key string) string {
		if key == LauncherEnv {
			return launcher
		}
		return ""
	}
	got, err := PathCandidateWith(filepath.Join(dir, "fallback"), lookPath, getEnv)(context.Background())
	if err != nil || got != current {
		t.Fatalf("launcher candidate = %q, %v; want the launcher's %q", got, err, current)
	}
}
