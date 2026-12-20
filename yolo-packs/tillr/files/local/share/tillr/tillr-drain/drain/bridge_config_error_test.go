package drain_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

// TestLoopReportsBridgeConfigurationErrorNamingBothFiles declares one bridge name in both
// the tracked .tillr.toml and the local overlay. The settings reader refuses the duplicate;
// the loop must report that diagnostic at startup, naming the bridge and both files, rather
// than discarding it and running with no bridge.
func TestLoopReportsBridgeConfigurationErrorNamingBothFiles(t *testing.T) {
	stubPath := stub(t, "adapter", "exit 0")
	f := newLoopFixture(t, stubPath)
	if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte("\n"+bridgeBlock()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".tillr", "local.toml"), []byte(bridgeBlock()), 0o644); err != nil {
		t.Fatal(err)
	}

	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	var report strings.Builder
	loop, err := drain.NewLoop(drain.LoopConfig{
		ExitWhenDrained: true,
		Root:            f.root,
		Store:           f.store,
		LaneRoot:        f.laneRoot,
		Lanes:           []string{"lane-1"},
		Policy:          f.policy,
		Steps:           &evidenceProcessSteps{steps},
		Stage:           &passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"base.txt"}},
		Now:             steps.Now,
		Report:          &report,
	})
	if err != nil {
		t.Fatalf("building the loop failed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := loop.Run(ctx); err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	out := report.String()
	if !strings.Contains(out, "ticket bridge configuration") || !strings.Contains(out, `"fb"`) ||
		!strings.Contains(out, "local.toml") || !strings.Contains(out, ".tillr.toml") {
		t.Fatalf("the loop did not report the duplicate bridge naming the bridge and both files:\n%s", out)
	}
}
