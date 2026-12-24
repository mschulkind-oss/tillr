package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// An open drain.heavy-fault owes its tip a proof even inside the heavy_cadence window:
// the fault gave no verdict, so the cadence that spaces successful proofs must not hold
// the alarm open until the interval elapses.
func TestOpenHeavyFaultOnOldTipReprovesAdvancedTip(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	oldTip := heavyCommit(t, root, "old")
	tip := heavyCommit(t, root, "advanced")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recordFixtureLandings(t, s.Path(), tip)
	heavycadence.RecordRun(ctx, root, base, "green", time.Now())
	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}}
	var log strings.Builder
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge", HeavyCadence: testbudgets.HeavyCadencePolicy{IntervalMinutes: 120}},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: &log},
	}
	if err := l.recordHeavyFault(ctx, oldTip, errors.New("no space left on device")); err != nil {
		t.Fatal(err)
	}
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != tip {
		t.Fatalf("green=%s, want advanced tip %s re-proved while old heavy-fault is open; log=%s", got, tip, log.String())
	}
}

func TestOpenHeavyFaultBypassesCadenceAndReproves(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "one")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recordFixtureLandings(t, s.Path(), tip)
	// The last completed proof ran just now at base, so the 120-minute interval is not elapsed.
	heavycadence.RecordRun(ctx, root, base, "green", time.Now())
	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}}
	var log strings.Builder
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge", HeavyCadence: testbudgets.HeavyCadencePolicy{IntervalMinutes: 120}},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: &log},
	}
	if err := l.recordHeavyFault(ctx, tip, errors.New("context canceled")); err != nil {
		t.Fatal(err)
	}
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != tip {
		t.Fatalf("green=%s, want faulted tip %s re-proved inside the cadence window; log=%s", got, tip, log.String())
	}
}
