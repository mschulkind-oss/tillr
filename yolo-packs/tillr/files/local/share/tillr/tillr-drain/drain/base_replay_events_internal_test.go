package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

type gatedReplayStep struct {
	started chan string
	release map[string]chan struct{}
}

func (g gatedReplayStep) Replay(_ context.Context, candidate Candidate, rev string, _ []string) (ReplayOutcome, error) {
	g.started <- candidate.RunID
	<-g.release[candidate.RunID]
	return ReplayOutcome{Rev: rev, Known: true}, nil
}

func TestRunReplayTracksActiveReplaysAcrossConcurrentCallsAndUnknownReplay(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	loop := &Loop{
		cfg: LoopConfig{
			Store:  storePath,
			Report: io.Discard,
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				now = now.Add(time.Second)
				return now
			},
		},
	}

	// unknownReplay touches neither activeBaseReplays nor the store.
	if _, err := loop.runReplay(ctx, unknownReplay{}, Candidate{ItemID: "item-u", RunID: "run-u"}, "sha-u", []string{"unit"}); err != nil {
		t.Fatalf("unknownReplay: %v", err)
	}
	if loop.activeBaseReplays != 0 {
		t.Fatalf("activeBaseReplays after unknownReplay = %d, want 0", loop.activeBaseReplays)
	}

	// Overlapping sequence: start(R1), start(R2), end(R2), start(R3), end(R1), end(R3).
	step := gatedReplayStep{
		started: make(chan string, 3),
		release: map[string]chan struct{}{
			"run-1": make(chan struct{}),
			"run-2": make(chan struct{}),
			"run-3": make(chan struct{}),
		},
	}

	done := map[string]chan struct{}{
		"run-1": make(chan struct{}),
		"run-2": make(chan struct{}),
		"run-3": make(chan struct{}),
	}
	launch := func(runID, itemID, sha, check string) {
		go func() {
			defer close(done[runID])
			if _, err := loop.runReplay(ctx, step, Candidate{ItemID: itemID, RunID: runID}, sha, []string{check}); err != nil {
				t.Errorf("runReplay(%s): %v", runID, err)
			}
		}()
		got := <-step.started
		if got != runID {
			t.Fatalf("started %q, want %q", got, runID)
		}
	}

	launch("run-1", "item-1", "sha-1", "unit")
	launch("run-2", "item-2", "sha-1", "lint")

	close(step.release["run-2"])
	<-done["run-2"]

	launch("run-3", "item-3", "sha-2", "unit")

	close(step.release["run-1"])
	<-done["run-1"]

	close(step.release["run-3"])
	<-done["run-3"]

	if loop.activeBaseReplays != 0 {
		t.Fatalf("final activeBaseReplays = %d, want 0", loop.activeBaseReplays)
	}

	st, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()

	events, err := st.Events(ctx, 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}

	type transition struct {
		kind          string
		runID         string
		activeReplays int
	}
	var got []transition
	for _, ev := range events {
		if ev.Kind != BaseReplayStartedKind && ev.Kind != BaseReplayEndedKind {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal(ev.Payload, &raw); err != nil {
			t.Fatalf("unmarshal %s: %v", ev.Kind, err)
		}
		v, ok := raw["active_replays"]
		if !ok {
			t.Fatalf("%s missing explicit active_replays key: %s", ev.Kind, string(ev.Payload))
		}
		runID, _ := raw["run_id"].(string)
		got = append(got, transition{
			kind:          ev.Kind,
			runID:         runID,
			activeReplays: int(v.(float64)),
		})
	}

	want := []transition{
		{kind: BaseReplayStartedKind, runID: "run-1", activeReplays: 1},
		{kind: BaseReplayStartedKind, runID: "run-2", activeReplays: 2},
		{kind: BaseReplayEndedKind, runID: "run-2", activeReplays: 1},
		{kind: BaseReplayStartedKind, runID: "run-3", activeReplays: 2},
		{kind: BaseReplayEndedKind, runID: "run-1", activeReplays: 1},
		{kind: BaseReplayEndedKind, runID: "run-3", activeReplays: 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("transitions =\n%#v\nwant\n%#v", got, want)
	}
}

type singleFlightReplayStep struct {
	calls   atomic.Int32
	started chan string
	release chan struct{}
	ctxDone chan struct{}
	outcome ReplayOutcome
	err     error
}

func (s *singleFlightReplayStep) Replay(ctx context.Context, candidate Candidate, rev string, _ []string) (ReplayOutcome, error) {
	s.calls.Add(1)
	if s.started != nil {
		s.started <- candidate.RunID
	}
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			if s.ctxDone != nil {
				close(s.ctxDone)
			}
			return ReplayOutcome{Rev: rev, Known: false}, ctx.Err()
		}
	}
	out := s.outcome
	if out.Rev == "" {
		out.Rev = rev
	}
	return out, s.err
}

func newTestReplayLoop(t *testing.T) (*Loop, string) {
	t.Helper()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	now := time.Date(2026, 12, 5, 16, 6, 0, 0, time.UTC)
	var clockMu sync.Mutex
	loop := &Loop{
		cfg: LoopConfig{
			Store:  storePath,
			Report: io.Discard,
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				now = now.Add(time.Second)
				return now
			},
		},
	}
	return loop, storePath
}

func waitForFlightRefs(t *testing.T, loop *Loop, key baseReplayFlightKey, want int) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for {
		loop.baseReplayMu.Lock()
		f := loop.baseReplayFlights[key]
		refs := 0
		if f != nil {
			refs = f.refs
		}
		loop.baseReplayMu.Unlock()
		if refs == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for flight %+v refs=%d, want %d", key, refs, want)
		}
		runtime.Gosched()
	}
}

func waitForActiveReplaysZero(t *testing.T, loop *Loop) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for {
		loop.baseReplayMu.Lock()
		active := loop.activeBaseReplays
		loop.baseReplayMu.Unlock()
		if active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("activeBaseReplays = %d, want 0", active)
		}
		runtime.Gosched()
	}
}

func TestRunReplaySingleFlightDeduplicatesSameBaseAndCheck(t *testing.T) {
	ctx := context.Background()
	loop, storePath := newTestReplayLoop(t)

	wantOut := ReplayOutcome{
		Rev:       "base-1",
		Red:       []string{"unit"},
		Known:     true,
		CheckLogs: map[string]string{"unit": "/tmp/replay-unit.log"},
		Detail:    "unit failed on base-1",
	}
	step := &singleFlightReplayStep{
		started: make(chan string, 4),
		release: make(chan struct{}),
		outcome: wantOut,
	}

	type callRes struct {
		out ReplayOutcome
		err error
	}
	res1 := make(chan callRes, 1)
	res2 := make(chan callRes, 1)
	res3 := make(chan callRes, 1)

	go func() {
		out, err := loop.runReplay(ctx, step, Candidate{ItemID: "item-1", RunID: "run-1"}, "base-1", []string{"unit"})
		res1 <- callRes{out: out, err: err}
	}()
	if got := <-step.started; got != "run-1" {
		t.Fatalf("first started = %q, want run-1", got)
	}

	// Second concurrent caller for the same (base_sha, check_id) joins the in-flight replay.
	go func() {
		out, err := loop.runReplay(ctx, step, Candidate{ItemID: "item-2", RunID: "run-2"}, "base-1", []string{"unit"})
		res2 <- callRes{out: out, err: err}
	}()

	// Wait until run-2 is registered on the flight before releasing.
	waitForFlightRefs(t, loop, baseReplayFlightKey{baseSHA: "base-1", checks: "unit"}, 2)

	// Distinct (base_sha, check_id) runs independently while (base-1, unit) is still in flight.
	go func() {
		out, err := loop.runReplay(ctx, step, Candidate{ItemID: "item-3", RunID: "run-3"}, "base-1", []string{"lint"})
		res3 <- callRes{out: out, err: err}
	}()
	if got := <-step.started; got != "run-3" {
		t.Fatalf("distinct check started = %q, want run-3", got)
	}

	if got := step.calls.Load(); got != 2 {
		t.Fatalf("Replay call count while in-flight = %d, want 2 (1 shared + 1 distinct)", got)
	}

	close(step.release)
	r1 := <-res1
	r2 := <-res2
	r3 := <-res3
	for i, r := range []callRes{r1, r2, r3} {
		if r.err != nil {
			t.Fatalf("caller %d err = %v", i+1, r.err)
		}
	}
	if !reflect.DeepEqual(r1.out, wantOut) {
		t.Fatalf("caller 1 out = %+v, want %+v", r1.out, wantOut)
	}
	if !reflect.DeepEqual(r2.out, wantOut) {
		t.Fatalf("caller 2 out = %+v, want %+v", r2.out, wantOut)
	}
	if r3.out.Rev != "base-1" || !r3.out.Known {
		t.Fatalf("caller 3 out = %+v, want Known=true on base-1", r3.out)
	}

	// Telemetry: only 1 started event for (base-1, unit), and active_replays reached 2 only for the distinct check.
	st, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()
	events, err := st.Events(ctx, 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	startedCount := 0
	endedCount := 0
	for _, ev := range events {
		if ev.Kind == BaseReplayStartedKind {
			startedCount++
		} else if ev.Kind == BaseReplayEndedKind {
			endedCount++
		}
	}
	if startedCount != 2 || endedCount != 2 {
		t.Fatalf("base replay events: started=%d ended=%d, want 2 started and 2 ended (never 3)", startedCount, endedCount)
	}

	// After the flight finishes, a subsequent call for (base-1, unit) starts a fresh replay.
	out4, err := loop.runReplay(ctx, step, Candidate{ItemID: "item-4", RunID: "run-4"}, "base-1", []string{"unit"})
	if err != nil {
		t.Fatalf("post-completion runReplay: %v", err)
	}
	if !reflect.DeepEqual(out4, wantOut) {
		t.Fatalf("caller 4 out = %+v, want %+v", out4, wantOut)
	}
	if got := step.calls.Load(); got != 3 {
		t.Fatalf("total Replay call count = %d, want 3", got)
	}
}

func TestRunReplaySingleFlightCanonicalChecksAndContextCancellation(t *testing.T) {
	loop, _ := newTestReplayLoop(t)

	// Part 1: canonical check sets (["b", "a"] vs ["a", "b", "a"]) share one flight,
	// and cancelling only the leader's context does not cancel the peer's replay.
	step1 := &singleFlightReplayStep{
		started: make(chan string, 2),
		release: make(chan struct{}),
		outcome: ReplayOutcome{Rev: "base-canon", Red: []string{"a"}, Known: true},
	}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	waiterCtx := context.Background()

	leaderDone := make(chan error, 1)
	waiterDone := make(chan struct {
		out ReplayOutcome
		err error
	}, 1)

	go func() {
		_, err := loop.runReplay(leaderCtx, step1, Candidate{ItemID: "item-1", RunID: "run-1"}, "base-canon", []string{"b", "a"})
		leaderDone <- err
	}()
	<-step1.started

	go func() {
		out, err := loop.runReplay(waiterCtx, step1, Candidate{ItemID: "item-2", RunID: "run-2"}, "base-canon", []string{"a", "b", "a"})
		waiterDone <- struct {
			out ReplayOutcome
			err error
		}{out: out, err: err}
	}()

	waitForFlightRefs(t, loop, baseReplayFlightKey{baseSHA: "base-canon", checks: "a"}, 2)

	cancelLeader()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
	}
	if got := step1.calls.Load(); got != 1 {
		t.Fatalf("Replay calls = %d, want 1", got)
	}

	close(step1.release)
	wRes := <-waiterDone
	if wRes.err != nil || !wRes.out.Known || !reflect.DeepEqual(wRes.out.Red, []string{"a"}) {
		t.Fatalf("waiter after leader cancel got (%+v, %v), want Known=true Red=[a]", wRes.out, wRes.err)
	}

	// Part 2: cancelling all callers cancels the underlying replay context.
	step2 := &singleFlightReplayStep{
		started: make(chan string, 1),
		release: make(chan struct{}),
		ctxDone: make(chan struct{}),
	}
	c1, cancel1 := context.WithCancel(context.Background())
	c2, cancel2 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)

	go func() {
		_, err := loop.runReplay(c1, step2, Candidate{ItemID: "item-3", RunID: "run-3"}, "base-cancel", []string{"unit"})
		done1 <- err
	}()
	<-step2.started

	go func() {
		_, err := loop.runReplay(c2, step2, Candidate{ItemID: "item-4", RunID: "run-4"}, "base-cancel", []string{"unit"})
		done2 <- err
	}()

	waitForFlightRefs(t, loop, baseReplayFlightKey{baseSHA: "base-cancel", checks: "unit"}, 2)

	cancel1()
	if err := <-done1; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller 1 err = %v, want context.Canceled", err)
	}
	runtime.Gosched()
	select {
	case <-step2.ctxDone:
		t.Fatalf("underlying replay cancelled while caller 2 still active")
	default:
	}

	cancel2()
	if err := <-done2; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller 2 err = %v, want context.Canceled", err)
	}
	select {
	case <-step2.ctxDone:
	case <-time.After(hangGuard):
		t.Fatalf("underlying replay was not cancelled after all callers cancelled")
	}

	waitForActiveReplaysZero(t, loop)
}

func TestRunReplayCallerCancelEndsHungFlightWithoutDrainDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loop, storePath := newTestReplayLoop(t)

	hung := &singleFlightReplayStep{
		started: make(chan string, 1),
		release: make(chan struct{}), // never closed
		ctxDone: make(chan struct{}),
	}
	// No drain timer bounds the flight: it runs until the caller cancels it.
	time.AfterFunc(150*time.Millisecond, cancel)
	out, err := loop.runReplay(ctx, hung, Candidate{ItemID: "item-hung", RunID: "run-hung"}, "sha-hung", []string{"go-test-tillr-drain"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("hung runReplay err = %v, want context.Canceled", err)
	}
	if out.Known {
		t.Fatalf("hung runReplay out.Known = true, want false")
	}
	select {
	case <-hung.ctxDone:
	case <-time.After(hangGuard):
		t.Fatalf("hung replay context was not cancelled on timeout")
	}
	waitForActiveReplaysZero(t, loop)

	// The cancelled caller is done; later calls run on a live context.
	ctx = context.Background()
	// A subsequent replay must start with active_replays=1 (not 2) and finish cleanly.
	healthy := &singleFlightReplayStep{
		outcome: ReplayOutcome{Rev: "sha-next", Known: true},
	}
	out2, err := loop.runReplay(ctx, healthy, Candidate{ItemID: "item-next", RunID: "run-next"}, "sha-next", []string{"unit"})
	if err != nil {
		t.Fatalf("subsequent runReplay err = %v", err)
	}
	if !out2.Known {
		t.Fatalf("subsequent runReplay out.Known = false, want true")
	}
	waitForActiveReplaysZero(t, loop)

	st, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()
	events, err := st.Events(ctx, 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	type evSummary struct {
		kind          string
		runID         string
		activeReplays int
		outcome       string
	}
	var got []evSummary
	for _, ev := range events {
		switch ev.Kind {
		case BaseReplayStartedKind:
			var p BaseReplayStartedPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal started: %v", err)
			}
			got = append(got, evSummary{kind: ev.Kind, runID: p.RunID, activeReplays: p.ActiveReplays})
		case BaseReplayEndedKind:
			var p BaseReplayEndedPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				t.Fatalf("unmarshal ended: %v", err)
			}
			got = append(got, evSummary{kind: ev.Kind, runID: p.RunID, activeReplays: p.ActiveReplays, outcome: p.Outcome})
		}
	}
	want := []evSummary{
		{kind: BaseReplayStartedKind, runID: "run-hung", activeReplays: 1},
		{kind: BaseReplayEndedKind, runID: "run-hung", activeReplays: 0, outcome: "cancelled"},
		{kind: BaseReplayStartedKind, runID: "run-next", activeReplays: 1},
		{kind: BaseReplayEndedKind, runID: "run-next", activeReplays: 0, outcome: "green"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("base replay events =\n%#v\nwant\n%#v", got, want)
	}
}

func TestRunReplayCancelKillsProcessGroupAndCleansWorktree(t *testing.T) {
	root, tip := committedRoot(t)
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(tmp, "state.db")
	initEmptyStore(t, storePath)

	parentPIDFile := filepath.Join(tmp, "parent.pid")
	childPIDFile := filepath.Join(tmp, "child.pid")
	scriptPath := filepath.Join(tmp, "hung-replay.sh")
	script := fmt.Sprintf("#!/bin/sh\necho $$ > %q\nsleep 60 &\necho $! > %q\nwait\n", parentPIDFile, childPIDFile)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	steps := &ProcessSteps{
		Root:          root,
		LaneRoot:      laneRoot,
		ReplayProgram: scriptPath,
		ChildEnv:      []string{EphemeralDirEnv + "=" + t.TempDir()},
	}
	t.Cleanup(steps.CloseReplayPool)
	loop := &Loop{
		cfg: LoopConfig{
			Root:     root,
			LaneRoot: laneRoot,
			Store:    storePath,
			Steps:    steps,
			Report:   io.Discard,
			Now:      time.Now,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The replay runs until the caller cancels it; no drain timer ends it first.
	go func() {
		deadline := time.Now().Add(hangGuard)
		for time.Now().Before(deadline) {
			if _, statErr := os.Stat(childPIDFile); statErr == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	out, err := loop.runReplay(ctx, steps, Candidate{
		ItemID:  "item-pg-cancel",
		RunID:   "run-pg-cancel",
		BaseSHA: tip,
	}, tip, []string{"unit"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runReplay err = %v, want context.Canceled", err)
	}
	if out.Known {
		t.Fatalf("runReplay out.Known = true, want false")
	}

	parentPID := waitForPIDFile(t, parentPIDFile)
	childPID := waitForPIDFile(t, childPIDFile)
	killPIDCleanup(t, parentPID)
	killPIDCleanup(t, childPID)
	waitForProcessDead(t, parentPID)
	waitForProcessDead(t, childPID)
	waitForActiveReplaysZero(t, loop)

	ctx = context.Background()
	st, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer st.Close()
	events, err := st.Events(ctx, 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var endedCount int
	for _, ev := range events {
		if ev.Kind != BaseReplayEndedKind {
			continue
		}
		endedCount++
		var p BaseReplayEndedPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatalf("unmarshal ended: %v", err)
		}
		if p.ActiveReplays != 0 || p.Outcome != "cancelled" {
			t.Fatalf("ended payload = %+v, want ActiveReplays=0 Outcome=cancelled", p)
		}
	}
	if endedCount != 1 {
		t.Fatalf("ended event count = %d, want 1", endedCount)
	}

	replayEntries, err := os.ReadDir(steps.ReplayWorktreeRoot())
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir ephemeral replay root: %v", err)
	}
	if len(replayEntries) != 0 {
		t.Fatalf("leftover ephemeral replay entries after cancel: %v", replayEntries)
	}
}
