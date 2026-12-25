package gatespans

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeavyFlightCoalescesSameHEADDuplicates(t *testing.T) {
	t.Parallel()
	g := newHeavyFlightGroup()
	key := heavyFlightKey{dir: "/wt", rev: "abc", only: "unit"}
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	judge := func() ([]HeavyCheck, error) {
		if runs.Add(1) == 1 {
			close(started)
		}
		<-release
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}

	type out struct {
		checks []HeavyCheck
		err    error
	}
	joined := make(chan struct{}, 2)
	g.OnJoin = func(heavyFlightKey) { joined <- struct{}{} }
	results := make(chan out, 3)
	go func() {
		c, err := g.Do(context.Background(), key, judge)
		results <- out{c, err}
	}()
	<-started
	for i := 0; i < 2; i++ {
		go func() {
			c, err := g.Do(context.Background(), key, judge)
			results <- out{c, err}
		}()
	}
	// Release the leader only once both duplicates are waiting on its run.
	for i := 0; i < 2; i++ {
		waitFor(t, joined, "duplicate heavy-tree trigger to join the in-flight run")
	}
	close(release)
	for i := 0; i < 3; i++ {
		r := <-results
		if r.err != nil || len(r.checks) != 1 || r.checks[0].CheckID != "unit" || r.checks[0].Result != "pass" {
			t.Fatalf("duplicate %d = %+v, %v; want the shared passing unit check", i, r.checks, r.err)
		}
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("same-HEAD heavy-tree runs = %d, want 1 (duplicates must coalesce)", got)
	}
}

func TestHeavyFlightSeparatesDifferentHEADsAndChecks(t *testing.T) {
	t.Parallel()
	g := newHeavyFlightGroup()
	var runs atomic.Int32
	judge := func() ([]HeavyCheck, error) {
		runs.Add(1)
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}
	for _, key := range []heavyFlightKey{
		{dir: "/wt", rev: "old", only: "unit"},
		{dir: "/wt", rev: "new", only: "unit"},
		{dir: "/wt", rev: "new", only: "lint"},
		{dir: "/wt", rev: "new", only: ""},
	} {
		if _, err := g.Do(context.Background(), key, judge); err != nil {
			t.Fatal(err)
		}
	}
	if got := runs.Load(); got != 4 {
		t.Fatalf("runs for four distinct keys = %d, want 4", got)
	}
}

// A whole-tree judgement recurses into one judgement per check. The two keys differ, so the
// child never joins its own parent: the parent must not wait on itself.
func TestHeavyFlightWholeTreeAndCheckKeysDoNotJoinEachOther(t *testing.T) {
	t.Parallel()
	g := newHeavyFlightGroup()
	whole := heavyFlightKey{dir: "/wt", rev: "abc", only: ""}
	child := heavyFlightKey{dir: "/wt", rev: "abc", only: "unit"}
	var childRuns atomic.Int32
	res, err := g.Do(context.Background(), whole, func() ([]HeavyCheck, error) {
		inner, err := g.Do(context.Background(), child, func() ([]HeavyCheck, error) {
			childRuns.Add(1)
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		})
		return inner, err
	})
	if err != nil || len(res) != 1 || childRuns.Load() != 1 {
		t.Fatalf("whole-tree run = %+v, %v with %d child runs; want the child's single verdict", res, err, childRuns.Load())
	}
}

func TestHeavyFlightFollowersRecoverFromFailedLeaderWithOneRun(t *testing.T) {
	t.Parallel()
	g := newHeavyFlightGroup()
	key := heavyFlightKey{dir: "/wt", rev: "abc", only: "unit"}
	started := make(chan struct{})
	release := make(chan struct{})
	const followers = 3
	joined := make(chan struct{}, 16)
	g.OnJoin = func(heavyFlightKey) { joined <- struct{}{} }
	leaderErr := errors.New("leader cancelled")
	go func() {
		_, _ = g.Do(context.Background(), key, func() ([]HeavyCheck, error) {
			close(started)
			<-release
			return nil, leaderErr
		})
	}()
	<-started
	var fresh atomic.Int32
	freshStarted := make(chan struct{})
	freshRelease := make(chan struct{})
	type out struct {
		checks []HeavyCheck
		err    error
	}
	results := make(chan out, followers)
	var wg sync.WaitGroup
	for i := 0; i < followers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := g.Do(context.Background(), key, func() ([]HeavyCheck, error) {
				if fresh.Add(1) == 1 {
					close(freshStarted)
				}
				<-freshRelease
				return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
			})
			results <- out{c, err}
		}()
	}
	// The followers join the failing run, which then fails; each re-enters the group. The
	// fresh run is held until every re-entering follower has joined it, so none can finish
	// early and send a later follower into a second run.
	for i := 0; i < followers; i++ {
		waitFor(t, joined, "follower to join the failing run")
	}
	close(release)
	waitFor(t, freshStarted, "fresh run after leader failure")
	for i := 0; i < followers-1; i++ {
		waitFor(t, joined, "follower to re-enter the fresh run")
	}
	close(freshRelease)
	wg.Wait()
	close(results)
	for r := range results {
		if r.err != nil || len(r.checks) != 1 || r.checks[0].Result != "pass" {
			t.Fatalf("follower after leader failure = %+v, %v; want the shared fresh verdict", r.checks, r.err)
		}
	}
	if got := fresh.Load(); got != 1 {
		t.Fatalf("fresh runs after leader failure = %d, want 1 (followers must re-enter the flight, not each judge)", got)
	}
}

// waitFor blocks until ch delivers, failing the test only after a generous guard.
func waitFor[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Minute):
		t.Fatalf("timed out waiting for %s", what)
	}
}
