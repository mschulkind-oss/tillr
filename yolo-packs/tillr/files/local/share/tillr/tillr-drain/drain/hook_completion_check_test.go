package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The loop's startup check for complete-item needs an item binary, and never runs it: the
// state face's flags are tillr-item's contract (faces/state.json), not a help text the
// drain reads (RI-26). The stub exits 99 on any call, so a probe would fail the check.
func TestCompletionRequiresItemBinaryAtStartupWithoutProbingIt(t *testing.T) {
	t.Parallel()
	hooks, log := hookStub(t, []string{"complete-item"}, "")
	bin := filepath.Join(filepath.Dir(log), "item")
	writeForkFile(t, bin, "#!/bin/sh\necho \"probed: $*\" >&2\nexit 99\n")
	if err := os.Chmod(bin, 0755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: filepath.Dir(log), ItemBin: bin}
	steps.ConfigureHooks(hooks, nil)
	if err := steps.CheckPrograms(context.Background(), nil); err != nil {
		t.Fatalf("a present item binary must pass startup without being run: %v", err)
	}
	steps = &ProcessSteps{Root: filepath.Dir(log)}
	steps.ConfigureHooks(hooks, nil)
	err := steps.CheckPrograms(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "requires an item binary") {
		t.Fatalf("no item binary: %v", err)
	}
}
