package gatespans

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFocusedGoReplayAcceptsStandaloneModule(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/standalone\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "standalone_test.go"), []byte("package standalone\nimport \"testing\"\nfunc TestSelected(t *testing.T) {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	heavyStepTmpRoot(t)
	ctx := context.WithValue(t.Context(), HeavyUnownedKey{}, true)
	checks, err := JudgeHeavyGo(ctx, HeavyJudgeConfig{LaneRoot: t.TempDir()}, dir, "go-test:.:example.com/standalone:TestSelected")
	if err != nil || len(checks) != 1 || checks[0].Result != "pass" {
		t.Fatalf("standalone focused replay = %+v, err = %v", checks, err)
	}
}

func TestFocusedGoReplayCancelledAtSlotBeforeScratchAllocation(t *testing.T) {
	t.Parallel()
	dir, _ := initGatespansGitRepo(t)
	// A queued replay must observe cancellation before allocating even its disk scratch.
	// Making the scratch parent a file also prevents the unfixed path from creating /tmp scratch.
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, release, err := acquireRollingGateSlot(t.Context(), "", t.TempDir(), "held", "rev", false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := JudgeHeavyGo(ctx, HeavyJudgeConfig{LaneRoot: parent}, dir, "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/sub:TestSelected")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("focused replay bypassed held slot: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued focused replay error = %v, want context.Canceled before scratch allocation", err)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("queued focused replay did not observe cancellation")
	}
}
