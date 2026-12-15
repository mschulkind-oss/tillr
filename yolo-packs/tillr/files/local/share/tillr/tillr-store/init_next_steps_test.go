package main_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// A created store says what to run next on stderr; its JSON record on stdout is unchanged.
func TestInitNextStepsHintNamesTheStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	code, out, stderr := runStderr(t, "init", "--store", path)
	if code != 0 {
		t.Fatalf("init exited %d: %s%s", code, out, stderr)
	}
	for _, want := range []string{"next: tillr-item sync --store " + path, "tillr-item idea --store " + path} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("init stderr missing %q:\n%s", want, stderr)
		}
	}
	if !strings.Contains(string(out), `"action":"init"`) {
		t.Fatalf("init stdout is not the store record:\n%s", out)
	}
}

// A refused init created nothing, so it names no next step.
func TestInitNextStepsHintAbsentOnRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	if code, out := run(t, "init", "--store", path); code != 0 {
		t.Fatalf("init exited %d: %s", code, out)
	}
	code, out, stderr := runStderr(t, "init", "--store", path, "--fixture")
	if code == 0 {
		t.Fatalf("init --fixture on a live store exited 0: %s", out)
	}
	if strings.Contains(stderr, "next:") {
		t.Fatalf("refused init printed a next step:\n%s", stderr)
	}
}
