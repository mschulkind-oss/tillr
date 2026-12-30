package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHeavyUnknownDetailIncludesCheckAndRunDetail(t *testing.T) {
	t.Parallel()

	run := HeavyRun{
		Result: "unknown",
		Detail: "killed by SIGTERM",
		Checks: []HeavyCheck{
			{CheckID: "fast-pass", Result: "pass", DurationMS: 100},
			{CheckID: "browser-readonly", Result: "timed-out", DurationMS: 600000, Detail: "exceeded timeout_ms"},
		},
	}
	got := heavyUnknownDetail(run)
	for _, want := range []string{"killed by SIGTERM", "browser-readonly", "timed-out", "600000ms", "exceeded timeout_ms"} {
		if !strings.Contains(got, want) {
			t.Fatalf("heavyUnknownDetail = %q, missing %q", got, want)
		}
	}
	if strings.Contains(got, "fast-pass") {
		t.Fatalf("heavyUnknownDetail = %q, should not include passing check", got)
	}
	if bare := heavyUnknownDetail(HeavyRun{Result: "unknown"}); bare != "heavy proof ended unknown without a verdict" {
		t.Fatalf("bare heavyUnknownDetail = %q", bare)
	}
}

func TestSettleTrunkAlreadyRedDecouplesHeavyTreeChecks(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f, l := passFixture(t, "item-ordinary")
	checksDir := filepath.Join(f.root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "browser-authoring.json"), []byte(`{"id":"browser-authoring","scope":"tree","tier":"heavy","timeout_ms":300000,"reads":["frontend/"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "frontend"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "frontend", "app.ts"), []byte("export const x = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "tools/gate/checks/browser-authoring.json", "frontend/app.ts")
	runGit(t, f.root, "commit", "-m", "add heavy check")
	baseSHA := strings.TrimSpace(runGitOut(t, f.root, "rev-parse", "HEAD"))

	l.cfg.Steps = &ProcessSteps{
		Root:          f.root,
		Store:         f.storePath,
		LaneRoot:      f.laneRoot,
		ReplayProgram: executable(t, "echo 'browser-authoring: fail' >&2\nexit 1\n"),
		Now:           time.Now,
	}
	l.gatePolicy.LandingStrategy = "after-merge"
	l.gatePolicy.LaneBase = "tip"
	l.gatePolicy.HeavyCadence.DecoupleTrunk = true

	c := Candidate{
		ItemID:                "item-ordinary",
		LaneID:                "lane-1",
		RunID:                 "run-1",
		BaseSHA:               baseSHA,
		HeadSHA:               baseSHA,
		CandidateChangedPaths: []string{"frontend/app.ts"},
	}
	gate := GateOutcome{
		Outcome:               GateFailed,
		FailingChecks:         []string{"browser-authoring"},
		CandidateChangedPaths: []string{"frontend/app.ts"},
	}
	out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
	if err != nil {
		t.Fatalf("settleTrunkAlreadyRed: %v", err)
	}
	if held || out != GatePassedInherited {
		t.Fatalf("settleTrunkAlreadyRed = (%q, held=%v), want (%q, false)", out, held, GatePassedInherited)
	}
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var fixerCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&fixerCount)
	}); err != nil {
		t.Fatal(err)
	}
	if fixerCount != 0 {
		t.Fatalf("expected no trunk fixer filed, got %d", fixerCount)
	}
}

func TestIsCandidateOwnedLogPath(t *testing.T) {
	t.Parallel()

	c := Candidate{
		ItemID:   "item-cand-1",
		RunID:    "run-cand-1",
		Worktree: "/repo/.tillr/items/item-cand-1/worktree",
	}
	if !isCandidateOwnedLogPath("/repo/.tillr/loop/run-cand-1/logs/00-check.log", "/repo", c) {
		t.Fatal("expected candidate run log path to be detected")
	}
	if !isCandidateOwnedLogPath("/repo/.tillr/items/item-cand-1/worktree/err.log", "/repo", c) {
		t.Fatal("expected candidate worktree log path to be detected")
	}
	if isCandidateOwnedLogPath("/repo/.tillr/items/.rolling/logs/abc/00-check.log", "/repo", c) {
		t.Fatal("rolling log path must not be classified as candidate-owned")
	}
}

func TestHeavyVerdictClearsRollingUnknownAlarm(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	l.recordAlarmEvent(ctx, alarms.RollingUnknown, "rolling", "rolling",
		alarms.RollingUnknownKind, alarms.RollingUnknownClearedKind, "old unknown", nil)

	if got := activeAlarmKinds(t, f.storePath); func() bool { _, ok := got[alarms.RollingUnknown]; return !ok }() {
		t.Fatalf("expected rolling-unknown alarm to be active, got %+v", got)
	}

	l.clearAlarmEvent(ctx, "rolling", "rolling", alarms.RollingUnknownKind, alarms.RollingUnknownClearedKind)

	if got := activeAlarmKinds(t, f.storePath); func() bool { _, ok := got[alarms.RollingUnknown]; return ok }() {
		t.Fatalf("rolling-unknown alarm should have cleared, got %+v", got)
	}
}
