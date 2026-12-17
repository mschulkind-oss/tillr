package drain

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestReplayFlightKeyIgnoresCheckOrderAndSeparatesHEADs(t *testing.T) {
	a := replayFlightKey("/wt", "abc", []string{"unit", "lint"})
	if a != replayFlightKey("/wt", "abc", []string{"lint", "unit"}) {
		t.Fatal("same check set in another order must share a key")
	}
	if a == replayFlightKey("/wt", "def", []string{"unit", "lint"}) {
		t.Fatal("different HEADs must not share a key")
	}
	if a == replayFlightKey("/other", "abc", []string{"unit", "lint"}) {
		t.Fatal("different worktrees must not share a key")
	}
}

// Duplicate same-HEAD replay triggers coalesce: a duplicate that arrives while the first
// run is in flight joins it, so the judge runs once and both callers get its outcome.
func TestDuplicateReplayTriggersCoalesceOntoOneRun(t *testing.T) {
	key := replayFlightKey("/wt-coalesce", "abc", []string{"unit"})
	joined := make(chan struct{}, 1)
	replayFlights.OnJoin = func(k string) {
		if k == key {
			select {
			case joined <- struct{}{}:
			default:
			}
		}
	}
	defer func() { replayFlights.OnJoin = nil }()

	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	judge := func() (ReplayOutcome, error) {
		if runs.Add(1) == 1 {
			close(started)
		}
		<-release
		return ReplayOutcome{Rev: "abc", Known: true}, nil
	}
	leaderDone := make(chan ReplayOutcome, 1)
	go func() {
		out, _ := replayFlights.Do(context.Background(), key, judge)
		leaderDone <- out
	}()
	<-started
	followerDone := make(chan ReplayOutcome, 1)
	go func() {
		out, _ := replayFlights.Do(context.Background(), key, judge)
		followerDone <- out
	}()
	<-joined
	close(release)
	if out := <-leaderDone; out.Rev != "abc" || !out.Known {
		t.Fatalf("leader outcome = %+v", out)
	}
	if out := <-followerDone; out.Rev != "abc" || !out.Known {
		t.Fatalf("follower outcome = %+v", out)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("judge ran %d times; duplicate same-HEAD replay must coalesce onto one run", got)
	}
}
