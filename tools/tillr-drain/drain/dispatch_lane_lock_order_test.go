package drain

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A staging refusal holds laneMu while it waits for the store writer to record its event, so
// a dispatch that asks for laneMu with its own write open waits for the refusal while the
// refusal waits for it. Each case starts that refusal inside the open dispatch write, before
// the statement that used to take the lock, and requires both to finish.
func TestDispatchWriteNeverWaitsForAConcurrentLaneRefusal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture func(*testing.T) (refusalLoopFixture, *Loop, plannedApplication)
	}{
		{"parallel readers", func(t *testing.T) (refusalLoopFixture, *Loop, plannedApplication) {
			f, l, _ := parallelFixture(t)
			p := mustPlan(t, l)[0]
			if p.decision.NodeIndex != 0 || p.decision.Workflow.Stages[0].Access != "read_only" {
				t.Fatalf("planned node = %+v, want the first parallel reader", p.decision)
			}
			return f, l, p
		}},
		{"continued item", func(t *testing.T) (refusalLoopFixture, *Loop, plannedApplication) {
			f, l, _ := singleItemRestartGraphFixture(t)
			result := &LoopResult{}
			// One pass runs the first node and one settles it.
			graphPass(t, l, result)
			graphPass(t, l, result)
			p := mustPlan(t, l)[0]
			if work := pendingForTest(t, f, "item-a"); p.decision.NodeIndex == 0 || !work.Ready {
				t.Fatalf("planned node %d with ready=%v, want a ready later node", p.decision.NodeIndex, work.Ready)
			}
			return f, l, p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, p := tc.fixture(t)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			// The deadline is what frees the refusal when the two do deadlock: its write
			// gives up, laneMu is released, and the case fails instead of hanging.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			refused := make(chan error, 1)
			started := false
			now := l.cfg.Now
			l.cfg.Now = func() time.Time {
				if !started && insideDispatchWrite() {
					started = true
					locked := make(chan struct{})
					go func() {
						l.laneMu.Lock()
						defer l.laneMu.Unlock()
						close(locked)
						refusal := laneRefusalf("lane-2", ReasonLaneUnlandedChange, "land it", "an unlanded change")
						_, err := l.recordLaneRefusal(ctx, asLaneRefusal(refusal))
						refused <- err
					}()
					<-locked
				}
				return now()
			}
			applied, _, err := l.applyPlan(context.Background(), p, base, now())
			if !started {
				t.Fatal("the dispatch write never reached the point where the refusal starts")
			}
			if rerr := <-refused; rerr != nil {
				t.Fatalf("the refusal could not record its event while the dispatch write waited for laneMu: %v", rerr)
			}
			if err != nil || !applied {
				t.Fatalf("applyPlan = %v, %v; want the dispatch claimed", applied, err)
			}
			if n := laneEvents(t, f, laneRefusedKind, "lane-2"); n != 1 {
				t.Fatalf("recorded %d lane refusals, want one", n)
			}
		})
	}
}

// insideDispatchWrite reports whether the caller runs under applyPlan's open store write.
func insideDispatchWrite() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	dispatch, write := false, false
	for {
		frame, more := frames.Next()
		dispatch = dispatch || strings.Contains(frame.Function, "applyPlanRecorded")
		write = write || strings.HasSuffix(frame.Function, "runhistory.WriteGatheredFromWithGate.func1")
		if !more {
			return dispatch && write
		}
	}
}
