package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// A tip whose proof faulted with no verdict must not be re-proved on every pass while the
// heavy-fault alarm stays open: each pass would start a new attempt that faults again.
func TestOpenHeavyFaultDoesNotRespawnProofPerPass(t *testing.T) {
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
	heavycadence.RecordRun(ctx, root, base, "green", time.Now())
	var judged atomic.Int32
	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		judged.Add(1)
		return nil, errors.New("judge crashed")
	}}
	var log strings.Builder
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge", HeavyCadence: testbudgets.HeavyCadencePolicy{IntervalMinutes: 120}},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: &log},
	}
	if err := l.recordHeavyFault(ctx, tip, errors.New("context canceled")); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 3; pass++ {
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()
	}
	if got := judged.Load(); got != 1 {
		t.Fatalf("judge ran %d times across 3 passes with an open heavy-fault on one tip, want 1; log=%s", got, log.String())
	}
}
