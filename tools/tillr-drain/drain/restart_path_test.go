package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A restart adopts a newer tillr-drain installed ahead of the running one on PATH after
// the drain started (for example ~/.yolo/bin/live/tillr-drain after a yolo pack upgrade).
// The candidate is resolved when the restart is settled, through the production restarter.
func TestRestartAdoptsNewerTillrDrainInstalledAheadOnPATH(t *testing.T) {
	running, err := os.ReadFile(mustExecutable(t))
	if err != nil {
		t.Fatal(err)
	}
	h := newRestartHarness(t, nil, func(context.Context, string) error { return nil })
	oldDir, newDir := t.TempDir(), t.TempDir()
	if err := writeForkSafe(filepath.Join(oldDir, "tillr-drain"), running, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", oldDir)
	h.l.cfg.Restart.Executable = filepath.Join(oldDir, "tillr-drain")
	// Production lookup: the harness's injected LookPath would hide the PATH this test sets.
	h.l.cfg.Restart.LookPath = nil

	// The upgrade lands after the drain has started: a different build ahead on PATH.
	if err := writeForkSafe(filepath.Join(newDir, "tillr-drain"), []byte("a newer build"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", newDir+string(os.PathListSeparator)+oldDir)
	var execPath string
	h.l.cfg.Restart.Exec = func(path string, argv, env []string) error {
		execPath = path
		h.execed, h.env = argv, env
		return nil
	}

	h.request(t, 1)
	stop, err := h.l.pass(context.Background(), &LoopResult{})
	if err != nil || stop != StopRestarted {
		t.Fatalf("pass = %q, %v; want %q (the newer PATH build was not adopted)", stop, err, StopRestarted)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(newDir, "tillr-drain"))
	if err != nil {
		t.Fatal(err)
	}
	if execPath != want {
		t.Fatalf("restart re-exec'd %s, want the PATH binary %s", execPath, want)
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}
