package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestInterruptedRunWithoutResumableSessionMovesToSeatCurrentBackendWhenOldBackendKeptUnmapped(t *testing.T) {
	t.Run("whole item", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		planned := mustPlan(t, l)[0]
		planned.decision.Workflow = nil
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		ok, _, err := l.applyPlan(context.Background(), planned, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("apply initial plan: %v %v", ok, err)
		}
		d := planned.decision
		oldBackend := d.RunRequest.Backend
		rec := run.Record{
			RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: oldBackend,
			State: run.StateExited, ExitCode: countPtr(-1), EndCause: run.EndSignal,
			StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339),
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, rec); err != nil {
				return err
			}
			return appendEffect(tx, loopOrphanedKind, rec.RunID, struct{}{}, l.cfg.Now())
		})
		outcome := l.settle(context.Background(), d, rec, "", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if outcome.err != nil || outcome.stop != "" {
			t.Fatalf("settle interrupted run: %+v", outcome)
		}
		if err := l.releaseExamination(context.Background(), d); err != nil {
			t.Fatal(err)
		}

		newBackend := l.cfg.Policy.Backends[oldBackend]
		newBackend.Model = "new-model"
		l.cfg.Policy.Backends["current"] = newBackend
		l.cfg.Policy.DefaultBackend = "current"
		l.cfg.Policy.Backends["alternate"] = newBackend
		if d.Seat != "" {
			if l.cfg.Policy.Seats == nil {
				l.cfg.Policy.Seats = map[string]string{}
			}
			l.cfg.Policy.Seats[d.Seat] = "current"
			if l.cfg.Policy.SeatLists == nil {
				l.cfg.Policy.SeatLists = map[string][]string{}
			}
			if l.cfg.Policy.SeatShares == nil {
				l.cfg.Policy.SeatShares = map[string][]float64{}
			}
			l.cfg.Policy.SeatLists[d.Seat] = []string{"current", "alternate"}
			l.cfg.Policy.SeatShares[d.Seat] = []float64{1, 1}
		}

		next := mustPlan(t, l)[0]
		got := next.decision
		if got.Action != ActionDispatch || got.RunRequest.Backend != "current" || !got.SelectSeat {
			t.Fatalf("whole-item restart = %+v", got)
		}
		if got.RunRequest.Resume || got.RunRequest.SessionTurn {
			t.Fatalf("whole-item restart resumed old session: %+v", got.RunRequest)
		}
		if got.BackendMove == nil || got.BackendMove.Reason != "profile-changed" {
			t.Fatalf("whole-item backend move = %+v", got.BackendMove)
		}
		ok, _, err = l.applyPlan(context.Background(), next, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("apply moved restart: %v %v", ok, err)
		}
		moves := readBackendMoves(t, f, d.ItemID)
		if len(moves) != 1 || moves[0].FromBackend != oldBackend || moves[0].ToBackend != "current" {
			t.Fatalf("backend moves = %+v", moves)
		}
	})

	t.Run("workflow restart", func(t *testing.T) {
		f, l, steps := restartGraphFixture(t)
		planned := mustPlan(t, l)[0]
		oldBackend := planned.decision.RunRequest.Backend
		deadOwnerClaim(t, f, l, planned)

		newBackend := l.cfg.Policy.Backends[oldBackend]
		newBackend.Model = "new-model"
		l.cfg.Policy.Backends["current"] = newBackend
		alternate := newBackend
		alternate.Model = "alternate-model"
		l.cfg.Policy.Backends["alternate"] = alternate
		l.cfg.Policy.DefaultBackend = "current"
		if l.cfg.Policy.Seats == nil {
			l.cfg.Policy.Seats = map[string]string{}
		}
		l.cfg.Policy.Seats["build"] = "current"
		l.cfg.Policy.SeatLists = map[string][]string{"build": {"current", "alternate"}}
		l.cfg.Policy.SeatShares = map[string][]float64{"build": {1, 1}}
		l.cfg.Policy.SeatPicks = map[string]string{"build": "random"}
		l.cfg.Policy.SeatDraw = func() float64 { return .99 }

		next := replaceGraphLoop(t, f, l, steps)
		d := mustPlan(t, next)[0].decision
		if d.Action != ActionDispatch || !d.WorkflowRestart || d.RunRequest.Backend != "current" {
			t.Fatalf("workflow restart = %+v", d)
		}
		if !d.SelectSeat || d.BackendMove == nil || d.BackendMove.Reason != "profile-changed" {
			t.Fatalf("workflow backend move = %+v select-seat=%v", d.BackendMove, d.SelectSeat)
		}
		report := graphRestartPass(t, next)
		if len(steps.runs) != 1 || steps.runs[0].Backend != "alternate" || steps.runs[0].Resume || steps.runs[0].SessionTurn {
			t.Fatalf("workflow requests = %+v\n%s", steps.runs, report)
		}
		moves := readBackendMoves(t, f, d.ItemID)
		if len(moves) != 1 || moves[0].FromBackend != oldBackend || moves[0].ToBackend != "alternate" {
			t.Fatalf("backend moves = %+v", moves)
		}
	})

	t.Run("resumable session keeps recorded backend", func(t *testing.T) {
		f, l, steps, d, rec := quotaContinuationFixture(t, true)
		fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET body_ref = ''`); return err })
		result := &LoopResult{}
		out := l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick", steps.at, result, &PassTiming{}, nil, false)
		if out.err != nil || out.stop != "" {
			t.Fatalf("initial settle: %+v", out)
		}
		l.cfg.Policy.DefaultBackend = "beta"
		if got := planFor(t, l, "item-a"); got.Action != ActionSettle || got.RunRequest.Backend != "alpha" {
			t.Fatalf("paused continuation plan = %+v", got)
		}
	})
}

func TestBackendMoveParallelRestartWithFinishedSiblingAndSharedSeat(t *testing.T) {
	f, l := passFixture(t, "item-a")
	pol := &Policy{
		Root:       f.root,
		Backends:   map[string]Backend{"primary": {Adapter: "fixture"}, "secondary": {Adapter: "fixture"}, "old": {Adapter: "fixture"}},
		Seats:      map[string]string{"build": "primary"},
		SeatLists:  map[string][]string{"build": {"primary", "secondary"}},
		SeatShares: map[string][]float64{"build": {1, 1}},
		SeatPicks:  map[string]string{"build": "random"},
		SeatDraw:   func() float64 { return .99 },
	}
	wf := &Workflow{Stages: []WorkflowStage{{ID: "finished", Seat: "build"}, {ID: "unfinished", Seat: "build"}}}
	finished := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", Action: ActionDispatch, Workflow: wf, NodeIndex: 0, WorkflowRestart: true, SelectSeat: true, RunRequest: pol.Request("item-a", "lane-1", "finished", "primary")}
	unfinished := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", Action: ActionDispatch, Workflow: wf, NodeIndex: 1, WorkflowRestart: true, SelectSeat: true, RunRequest: pol.Request("item-a", "lane-1", "unfinished", "old")}
	finished.Parallel = []Decision{unfinished}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		zero := 0
		at := l.cfg.Now().Format(time.RFC3339)
		return applyTerminal(tx, run.Record{RunID: "finished", ItemID: "item-a", LaneID: "lane-1", Backend: "primary", State: run.StateExited, ExitCode: &zero, StartedAt: at, FinishedAt: at})
	})
	shut := map[string]bool{"primary": true}
	var got Decision
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		got, err = pendingDecisionInternal(r, &pendingWork{Decision: finished, Ready: true}, l.cfg.Now(), &RunInputs{}, nil, pol, shut, 0, "", "", false, nil, nil)
		return err
	})
	if got.Action != ActionDispatch || got.SelectSeat || got.RunRequest.Backend != "primary" {
		t.Fatalf("finished primary = %+v", got)
	}
	if len(got.Parallel) != 1 {
		t.Fatalf("parallel siblings = %+v", got.Parallel)
	}
	moved := got.Parallel[0]
	if !moved.SelectSeat || moved.BackendMove == nil || moved.RunRequest.Backend != "primary" {
		t.Fatalf("unfinished moved sibling = %+v", moved)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		ok, err := selectSeatDispatch(tx, &moved, pol, shut, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("select moved sibling: ok=%v err=%v", ok, err)
		}
		return nil
	})
	if moved.RunRequest.Backend != "secondary" {
		t.Fatalf("shared-seat draw = %q, want secondary", moved.RunRequest.Backend)
	}
}

func TestBackendMoveRestartWithTerminalRecordKeepsSharedSeatBackendAndRecordsNoDispatch(t *testing.T) {
	f, l := passFixture(t, "item-a")
	pol := &Policy{
		Root:       f.root,
		Backends:   map[string]Backend{"primary": {Adapter: "fixture"}, "secondary": {Adapter: "fixture"}},
		Seats:      map[string]string{"build": "primary"},
		SeatLists:  map[string][]string{"build": {"primary", "secondary"}},
		SeatShares: map[string][]float64{"build": {1, 1}},
		SeatPicks:  map[string]string{"build": "random"},
		SeatDraw:   func() float64 { return .99 },
	}
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", Action: ActionDispatch, WorkflowRestart: true, SelectSeat: true, RunRequest: pol.Request("item-a", "lane-1", "finished", "primary")}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		zero := 0
		at := l.cfg.Now().Format(time.RFC3339)
		return applyTerminal(tx, run.Record{RunID: "finished", ItemID: "item-a", LaneID: "lane-1", Backend: "primary", State: run.StateExited, ExitCode: &zero, StartedAt: at, FinishedAt: at})
	})
	shut := map[string]bool{"primary": true, "secondary": true}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		ok, err := selectSeatDispatch(tx, &d, pol, shut, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("select finished restart: ok=%v err=%v", ok, err)
		}
		return nil
	})
	if d.RunRequest.Backend != "primary" || d.BackendMove != nil {
		t.Fatalf("finished restart decision = %+v, want backend primary and no move", d)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM seat_dispatches WHERE run_id='finished'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("seat_dispatches rows for finished run = %d, want 0", n)
		}
		return nil
	})
}

func TestBackendMoveRestartResolverExclusions(t *testing.T) {
	f, l := passFixture(t, "item-a")
	pol := &Policy{Root: f.root, Backends: map[string]Backend{"recorded": {Adapter: "fixture"}, "current": {Adapter: "fixture"}}, Seats: map[string]string{"build": "current"}}
	wf := &Workflow{Stages: []WorkflowStage{{ID: "build", Seat: "build"}}}
	base := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", Workflow: wf, WorkflowRestart: true, RunRequest: pol.Request("item-a", "lane-1", "run-restart", "recorded")}
	for _, tc := range []struct {
		name string
		edit func(*Decision)
	}{
		{"infrastructure continuation", func(d *Decision) { d.InfrastructureFrom = "earlier" }},
		{"repeating call", func(d *Decision) { d.RepeatedCall = &runhistory.RepeatedCall{RunID: "earlier", Backend: "recorded"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			tc.edit(&d)
			fixtureRead(t, f, func(r *store.Reader) error {
				got, err := pendingDecisionInternal(r, &pendingWork{Decision: d, Ready: true}, l.cfg.Now(), &RunInputs{}, nil, pol, nil, 0, "", "", false, nil, nil)
				if err != nil {
					return err
				}
				if got.Action != ActionDispatch || got.RunRequest.Backend != "recorded" || got.BackendMove != nil || got.SelectSeat {
					t.Fatalf("step-backed restart = %+v", got)
				}
				return nil
			})
		})
	}

	t.Run("resume after restart", func(t *testing.T) {
		d := base
		d.WorkflowRestart = false
		fixtureRead(t, f, func(r *store.Reader) error {
			got, err := pendingDecisionInternal(r, &pendingWork{Decision: d, Ready: false, Orphaned: true, ResumeAfterRestart: true}, l.cfg.Now(), &RunInputs{}, nil, pol, nil, 0, "", "", false, nil, nil)
			if err != nil {
				return err
			}
			if got.WorkflowRestart || got.Action == ActionDispatch {
				t.Fatalf("resumable orphan was rerouted: %+v", got)
			}
			return nil
		})
	})
}

func TestProfileChangeBetweenBuildAndVerifyDispatchesVerifyOnCurrentBackend(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	ref := filepath.Join(f.root, "policy.json")
	p := Policy{
		DefaultBackend: "claude",
		Seats:          map[string]string{"build": "claude", "verify": "claude"},
		Backends: map[string]Backend{
			"claude": {Adapter: "claude", Model: "model-claude", TimeoutSeconds: 60},
		},
	}
	l.cfg.Policy, l.cfg.PolicyRef = savePolicyFile(t, ref, p), ref

	// Seed a commit built by the earlier build step on claude in item-a's lane.
	laneID := "item-a"
	laneWT := l.lanePath(laneID)
	runGit(t, f.root, "worktree", "add", "--detach", laneWT, TrunkRef)
	baseSHA := runGit(t, laneWT, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(laneWT, "built.txt"), "built on claude\n")
	runGit(t, laneWT, "add", "built.txt")
	runGit(t, laneWT, "commit", "-qm", "feat: build work")
	builtSHA := runGit(t, laneWT, "rev-parse", "HEAD")

	wf := &Workflow{
		Name:    "build-then-verify",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "build", Seat: "build", Access: "write"},
			{ID: "verify", Seat: "verify", Access: "read_only"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat = 'build' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		// Build finished on claude and advanced the workflow to verify, stamping
		// verify's pending request with claude under the old profile.
		req := l.cfg.Policy.Request("item-a", laneID, "run-item-a-a1-n2", "claude")
		req.NodeID = "verify"
		d := Decision{
			ItemID:      "item-a",
			Attempt:     1,
			Action:      ActionDispatch,
			Reason:      "workflow-next-node",
			From:        "running",
			To:          "running",
			LaneID:      laneID,
			Seat:        "verify",
			Workflow:    wf,
			NodeIndex:   1,
			NodeBaseSHA: baseSHA,
			RunRequest:  req,
		}
		stampDecisionRequest(d, req)
		identifyDecision(&d)
		return appendEffect(tx, nodeAdvancedKind, req.RunID, pendingWork{
			Decision:    d,
			BaseSHA:     baseSHA,
			Ready:       true,
			ParentRunID: "run-item-a-a1-n1",
		}, l.cfg.Now().UTC())
	})

	// Switch the profile to one with no Claude backends before verify runs.
	p = Policy{
		DefaultBackend: "pi",
		Seats:          map[string]string{"build": "pi", "verify": "pi"},
		Backends: map[string]Backend{
			"pi": {Adapter: "pi", Model: "model-pi", TimeoutSeconds: 60},
		},
	}
	savePolicyFile(t, ref, p)

	steps := &policyRunSteps{requests: make(chan run.Request, 4), release: make(chan struct{})}
	l.cfg.Steps = steps

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() {
		close(steps.release)
		for len(l.active) > 0 {
			c, _ := l.recvCompletion(context.Background())
			delete(l.active, c.id)
		}
	}()

	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatalf("pass after profile switch: %v", err)
	}

	select {
	case req := <-steps.requests:
		if req.ItemID != "item-a" || req.NodeID != "verify" || req.Backend != "pi" {
			t.Fatalf("verify dispatch = %+v, want item-a verify on pi", req)
		}
	case <-time.After(hangGuard):
		if c, ok := l.tryRecvCompletion(); ok {
			t.Fatalf("verify completed without running: %+v", c.outcome)
		}
		t.Fatalf("verify did not dispatch after profile switch; result=%+v active=%d plan=%+v", result, len(l.active), planFor(t, l, "item-a"))
	}

	// The work already built in lane-1 must still be intact.
	if gotSHA := runGit(t, laneWT, "rev-parse", "HEAD"); gotSHA != builtSHA {
		t.Fatalf("lane-1 HEAD = %s, want built commit %s", gotSHA, builtSHA)
	}
	raw, err := os.ReadFile(filepath.Join(laneWT, "built.txt"))
	if err != nil || string(raw) != "built on claude\n" {
		t.Fatalf("built.txt = %q (err=%v), want preserved build output", string(raw), err)
	}

	moves := readBackendMoves(t, f, "item-a")
	if len(moves) != 1 || moves[0].ItemID != "item-a" || moves[0].FromBackend != "claude" || moves[0].ToBackend != "pi" || moves[0].Seat != "verify" {
		t.Fatalf("backend moves = %+v, want one move claude -> pi for verify", moves)
	}
}

func TestQuotaPausedRunContinuesOnCurrentBackendAfterProfileChange(t *testing.T) {
	for _, removeOld := range []bool{true, false} {
		name := "old-backend-still-shut"
		if removeOld {
			name = "old-backend-removed"
		}
		t.Run(name, func(t *testing.T) {
			f, l, steps, d, rec := quotaContinuationFixture(t, true)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
				return err
			})
			var result LoopResult
			// Record the quota hold on alpha first while alpha is still active.
			out := l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick", steps.at, &result, &PassTiming{}, nil, false)
			if out.err != nil || out.stop != "" {
				t.Fatalf("initial settle: %+v", out)
			}
			if len(steps.requests) != 1 {
				t.Fatalf("expected initial hold on alpha, got %d requests", len(steps.requests))
			}

			// Switch the profile so the item's seat now maps to open beta.
			l.cfg.Policy.DefaultBackend = "beta"
			if removeOld {
				delete(l.cfg.Policy.Backends, "alpha")
			}

			// Without advancing the clock past alpha's quota reset and with no
			// operator action, the item must continue on beta in a fresh session.
			if got := planFor(t, l, "item-a"); got.Action != ActionSettle {
				t.Fatalf("plan after profile change = %+v, want ActionSettle", got)
			}
			settleContinuation(t, l, &result)
			if len(steps.requests) != 2 {
				t.Fatalf("requests = %+v, want continuation on beta", steps.requests)
			}
			next := steps.requests[1]
			if next.RunID != d.RunRequest.RunID || next.LaneID != d.LaneID || next.Backend != "beta" || !next.Resume || !next.FreshSession {
				t.Fatalf("continuation request = %+v, want beta fresh session on same run/lane", next)
			}
			// Verify the files written by the earlier alpha run were preserved and committed
			// before the stub land resets the lane.
			for _, file := range []string{"one.txt", "two.txt"} {
				if out := runGit(t, l.lanePath(d.LaneID), "show", "HEAD:"+file); out == "" {
					t.Fatalf("lane missing preserved file %s", file)
				}
			}
			for i := 0; i < 3; i++ {
				settleContinuation(t, l, &result)
			}
			if steps.gates != 1 || steps.lands != 1 || result.InfraFailures != 0 {
				t.Fatalf("gates=%d lands=%d result=%+v", steps.gates, steps.lands, result)
			}
			moves := readBackendMoves(t, f, "item-a")
			if len(moves) != 1 || moves[0].ItemID != "item-a" || moves[0].FromBackend != "alpha" || moves[0].ToBackend != "beta" {
				t.Fatalf("backend moves = %+v, want one move alpha -> beta", moves)
			}
		})
	}
}

func TestQuotaHeldItemMovesToCurrentBackendAfterProfileChange(t *testing.T) {
	for _, removeOld := range []bool{true, false} {
		name := "old-backend-still-shut"
		if removeOld {
			name = "old-backend-removed"
		}
		t.Run(name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			ref := filepath.Join(f.root, "policy.json")
			p := Policy{
				DefaultBackend: "claude",
				Seats:          map[string]string{"build": "claude"},
				Backends: map[string]Backend{
					"claude": {Adapter: "claude", Model: "model-claude", TimeoutSeconds: 60, Quota: []string{"fixture-quota"}},
					"pi":     {Adapter: "pi", Model: "model-pi", TimeoutSeconds: 60},
				},
			}
			l.cfg.Policy, l.cfg.PolicyRef = savePolicyFile(t, ref, p), ref

			at := l.cfg.Now().UTC()
			reportPath := filepath.Join(f.root, "quota-report.md")
			writeForkFile(t, reportPath, fmt.Sprintf("# run report\nrate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", at.Add(2*time.Hour).Unix()))
			exitCode := 1
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET seat = 'build' WHERE item_id = 'item-a'`); err != nil {
					return err
				}
				if err := applyTerminal(tx, run.Record{
					RunID:        "run-item-a-a1",
					ItemID:       "item-a",
					LaneID:       "lane-1",
					Backend:      "claude",
					State:        run.StateExited,
					ExitCode:     &exitCode,
					StartedAt:    at.Add(-time.Minute).Format(time.RFC3339),
					FinishedAt:   at.Add(-30 * time.Second).Format(time.RFC3339),
					ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
				}); err != nil {
					return err
				}
				windows := `[{"kind":"five_hour","fraction":1,"reset_at":"` + at.Add(2*time.Hour).Format(time.RFC3339) + `"}]`
				_, err := tx.Exec(`INSERT OR REPLACE INTO backend_quota(backend,command,observed_at,reserve,windows,error) VALUES(?,?,?,?,?,'')`, "claude", `["fixture-quota"]`, at.UnixMilli(), 0.2, windows)
				return err
			})

			// Under the old profile, item-a is held as backend-window on claude.
			held := planFor(t, l, "item-a")
			if held.Action != ActionHold || held.Reason != ReasonBackendWindow || held.DeferredBy != "claude" {
				t.Fatalf("before profile change = %+v, want hold/backend-window on claude", held)
			}

			// Switch the profile so build maps to open pi.
			p.DefaultBackend = "pi"
			p.Seats["build"] = "pi"
			if removeOld {
				delete(p.Backends, "claude")
			}
			savePolicyFile(t, ref, p)

			steps := &policyRunSteps{requests: make(chan run.Request, 2), release: make(chan struct{})}
			l.cfg.Steps = steps
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			defer func() {
				close(steps.release)
				for len(l.active) > 0 {
					c, _ := l.recvCompletion(context.Background())
					delete(l.active, c.id)
				}
			}()

			var result LoopResult
			if _, err := l.pass(ctx, &result); err != nil {
				t.Fatalf("pass after profile change: %v", err)
			}
			select {
			case req := <-steps.requests:
				if req.ItemID != "item-a" || req.Backend != "pi" {
					t.Fatalf("dispatched = %+v, want item-a on pi", req)
				}
			case <-time.After(hangGuard):
				t.Fatal("item-a did not dispatch on pi after profile change")
			}
			moves := readBackendMoves(t, f, "item-a")
			if len(moves) != 1 || moves[0].ItemID != "item-a" || moves[0].FromBackend != "claude" || moves[0].ToBackend != "pi" {
				t.Fatalf("backend moves = %+v, want one move claude -> pi", moves)
			}
		})
	}
}

func TestProfileChangeWithRecordedVerifyRunDispatchesOnNewBackendWithoutRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	ref := filepath.Join(f.root, "policy.json")
	p := Policy{
		DefaultBackend: "claude",
		Seats:          map[string]string{"build": "claude", "verify": "claude"},
		Backends: map[string]Backend{
			"claude": {Adapter: "claude", Model: "model-claude", TimeoutSeconds: 60},
		},
	}
	l.cfg.Policy, l.cfg.PolicyRef = savePolicyFile(t, ref, p), ref

	// Seed a built commit in item-a's lane worktree.
	laneID := "item-a"
	laneWT := l.lanePath(laneID)
	runGit(t, f.root, "worktree", "add", "--detach", laneWT, TrunkRef)
	baseSHA := runGit(t, laneWT, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(laneWT, "built.txt"), "built on claude\n")
	runGit(t, laneWT, "add", "built.txt")
	runGit(t, laneWT, "commit", "-qm", "feat: build work")
	builtSHA := runGit(t, laneWT, "rev-parse", "HEAD")

	wf := &Workflow{
		Name:    "build-then-verify",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "build", Seat: "build", Access: "write"},
			{ID: "verify", Seat: "verify", Access: "read_only"},
		},
	}
	const runID = "run-item-a-a1-n2"
	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat = 'build' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		// Verify was previously recorded on claude in seat_dispatches and is
		// ready to dispatch again with the same run id after a profile switch.
		req := l.cfg.Policy.Request("item-a", laneID, runID, "claude")
		req.NodeID = "verify"
		d := Decision{
			ItemID:      "item-a",
			Attempt:     1,
			Action:      ActionDispatch,
			Reason:      "workflow-next-node",
			From:        "running",
			To:          "running",
			LaneID:      laneID,
			Seat:        "verify",
			Workflow:    wf,
			NodeIndex:   1,
			NodeBaseSHA: builtSHA,
			RunRequest:  req,
		}
		stampDecisionRequest(d, req)
		identifyDecision(&d)
		if err := recordSeatDispatch(tx, d); err != nil {
			return err
		}
		return appendEffect(tx, nodeAdvancedKind, runID, pendingWork{
			Decision:    d,
			BaseSHA:     baseSHA,
			Ready:       true,
			ParentRunID: "run-item-a-a1-n1",
		}, at)
	})

	// Switch the profile to one where verify maps to pi and claude is absent.
	p = Policy{
		DefaultBackend: "pi",
		Seats:          map[string]string{"build": "pi", "verify": "pi"},
		Backends: map[string]Backend{
			"pi": {Adapter: "pi", Model: "model-pi", TimeoutSeconds: 60},
		},
	}
	savePolicyFile(t, ref, p)

	steps := &policyRunSteps{requests: make(chan run.Request, 4), release: make(chan struct{})}
	l.cfg.Steps = steps

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() {
		close(steps.release)
		for len(l.active) > 0 {
			c, _ := l.recvCompletion(context.Background())
			delete(l.active, c.id)
		}
	}()

	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatalf("pass after profile switch with recorded verify run: %v", err)
	}

	select {
	case req := <-steps.requests:
		if req.ItemID != "item-a" || req.NodeID != "verify" || req.Backend != "pi" || req.RunID != runID {
			t.Fatalf("verify dispatch = %+v, want item-a verify %s on pi", req, runID)
		}
	case <-time.After(hangGuard):
		if c, ok := l.tryRecvCompletion(); ok {
			t.Fatalf("verify completed without running: %+v", c.outcome)
		}
		t.Fatalf("verify did not dispatch after profile switch; result=%+v active=%d plan=%+v", result, len(l.active), planFor(t, l, "item-a"))
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var seat, backend string
		if err := r.QueryRow(`SELECT seat, backend FROM seat_dispatches WHERE run_id = ?`, runID).Scan(&seat, &backend); err != nil {
			return err
		}
		if seat != "verify" || backend != "pi" {
			t.Errorf("seat_dispatches(%s) = (%s, %s), want (verify, pi)", runID, seat, backend)
		}
		var declines int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND object_id = 'item-a'`, dispatchDeclinedKind).Scan(&declines); err != nil {
			return err
		}
		if declines != 0 {
			t.Errorf("dispatch declines = %d, want 0", declines)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; ok {
			t.Errorf("unexpected item fault on item-a: %+v", f)
		}
		return nil
	})

	moves := readBackendMoves(t, f, "item-a")
	if len(moves) != 1 || moves[0].ItemID != "item-a" || moves[0].RunID != runID || moves[0].FromBackend != "claude" || moves[0].ToBackend != "pi" || moves[0].Seat != "verify" {
		t.Fatalf("backend moves = %+v, want one move claude -> pi for verify run %s", moves, runID)
	}
}

func TestSessionTurnQuotaMoveToFreshSessionClearsStaleLandingAnswer(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	backends := t.TempDir()
	steps := &quotaContinuationSteps{
		continuationSteps: continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: time.Now().UTC()},
		backends:          backends,
	}
	l.cfg.Steps = steps
	l.cfg.Now = func() time.Time { return steps.at }

	for _, name := range []string{"claude-build", "pi-build"} {
		dir := filepath.Join(backends, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var script string
		if name == "claude-build" {
			script = "#!/bin/sh\n" +
				"echo one > one.txt\n" +
				"echo quota-paused; exit 1\n"
		} else {
			script = "#!/bin/sh\n" +
				"if [ \"${TILLR_SESSION_MODE:-new}\" = new ] && [ -e \"$YOLO_DURABLE_DIR/landing-answer.json\" ]; then\n" +
				"  echo 'landing answer requires an existing Pi session' >&2\n" +
				"  exit 2\n" +
				"fi\n" +
				"for f in landing-answer.json landing-offer.json landing-transcript landing-delivery landing-prompt landing-call-id landing-continue landing-seen.json landing-output landing-status; do\n" +
				"  if [ -e \"$YOLO_DURABLE_DIR/$f\" ]; then\n" +
				"    echo \"stale $f still present\" >&2\n" +
				"    exit 3\n" +
				"  fi\n" +
				"done\n" +
				"[ \"${TILLR_SESSION_MODE:-new}\" = new ] || exit 4\n" +
				"test -f one.txt || exit 9\n" +
				"git add one.txt; git commit -qm candidate\n" +
				"echo 'RESULT: done'\n"
		}
		writeForkFile(t, filepath.Join(dir, "exec"), script)
		if err := os.Chmod(filepath.Join(dir, "exec"), 0755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(dir, "pause-kind"), run.PauseWhereItStands+"\n")
		writeForkFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
		extract := fmt.Sprintf("#!/bin/sh\nprev=; out=; code=\nfor arg in \"$@\"; do [ \"$prev\" != --out ] || out=$arg; [ \"$prev\" != --exit-code ] || code=$arg; prev=$arg; done\nif [ \"$code\" = 1 ]; then printf '# run report\\nrate limit kind: five_hour\\nfraction: 1\\nstatus: rejected\\nreset: %d\\n---\\n' > \"$out\"; else printf '# run report\\n---\\nRESULT: done\\n' > \"$out\"; fi\n", steps.at.Add(time.Hour).Unix())
		writeForkFile(t, filepath.Join(dir, "extract-report"), extract)
		if err := os.Chmod(filepath.Join(dir, "extract-report"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	l.cfg.Policy.Backends = map[string]Backend{
		"claude-build": {Adapter: filepath.Join(backends, "claude-build", "exec"), Model: "stub"},
		"pi-build":     {Adapter: filepath.Join(backends, "pi-build", "exec"), Model: "stub"},
	}
	l.cfg.Policy.Seats = map[string]string{"build": "claude-build"}
	l.cfg.Policy.DefaultBackend = "claude-build"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat = 'build', allowed_paths = '["one.txt"]', body_ref = ''`); err != nil {
			return err
		}
		return nil
	})

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	for name, body := range map[string]string{
		BaseSHAFile:   base + "\n",
		FenceFile:     "one.txt\n",
		BriefFile:     "finish this attempt\n",
		SessionIDFile: "33b5f2d2-0cd4-4a49-b293-c58f5635561f\n",
	} {
		writeForkFile(t, filepath.Join(laneDir, name), body)
	}

	plan := mustPlan(t, l)[0]
	plan.decision.RunRequest.SessionTurn = true
	plan.decision.RunRequest.Resume = true
	seedRunRecordFiles(t, f.root, laneDir, plan.decision.RunRequest.RunID, "33b5f2d2-0cd4-4a49-b293-c58f5635561f", base)
	ok, _, err := l.applyPlan(context.Background(), plan, base, steps.at)
	if err != nil || !ok {
		t.Fatalf("dispatch: %v %v", ok, err)
	}

	runID := plan.decision.RunRequest.RunID
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runDir := RunDir(f.root, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{durableDir, runDir} {
		writeForkFile(t, filepath.Join(dir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "toolu_1",
			Kind:   "refused",
			Text:   "fix the check",
		})+"\n")
	}
	for name, body := range map[string]string{
		"landing-transcript": "/tmp/claude-session.jsonl\n",
		"landing-delivery":   "tool-result\n",
		"landing-prompt":     "fix the check\n",
		"landing-call-id":    "toolu_1\n",
		"landing-continue":   "Continue from where the session stopped.\n",
		"landing-seen.json":  `{"toolu_1":true}` + "\n",
		"landing-output":     "{}\n",
		"landing-status":     "0\n",
	} {
		writeForkFile(t, filepath.Join(durableDir, name), body)
	}
	writeForkFile(t, filepath.Join(durableDir, "landing-state.json"), `{
  "open": [{"call_id":"toolu_1","tool":"land","base":"`+base+`"}],
  "refused": [{"commit":"keep-refusal","answer":"keep"}]
}
`)

	rec, _, err := steps.Run(context.Background(), *plan.decision.RunRequest)
	if err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	out := l.settle(context.Background(), plan.decision, rec, logTail(rec.ArtifactRefs), l.laneBase(plan.decision.LaneID), "tick", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" {
		t.Fatalf("initial settle: %+v", out)
	}
	if len(steps.requests) != 1 {
		t.Fatalf("expected initial hold on claude-build, got %d requests", len(steps.requests))
	}

	// Move build to pi-build and remove claude-build from the active profile.
	l.cfg.Policy.DefaultBackend = "pi-build"
	l.cfg.Policy.Seats["build"] = "pi-build"
	delete(l.cfg.Policy.Backends, "claude-build")

	if got := planFor(t, l, "item-a"); got.Action != ActionSettle {
		t.Fatalf("plan after profile change = %+v, want ActionSettle", got)
	}
	settleContinuation(t, l, &result)
	if len(steps.requests) != 2 {
		t.Fatalf("requests = %+v, want continuation on pi-build", steps.requests)
	}
	next := steps.requests[1]
	if next.RunID != runID || next.LaneID != "lane-1" || next.Backend != "pi-build" || !next.Resume || !next.FreshSession || next.SessionTurn {
		t.Fatalf("continuation request = %+v, want pi-build fresh session with SessionTurn=false", next)
	}

	for _, name := range landingSessionArtifactFiles {
		for _, dir := range []string{durableDir, runDir} {
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Fatalf("expected %s to be removed from %s, err=%v", name, dir, err)
			}
		}
	}
	stateRaw, err := os.ReadFile(filepath.Join(durableDir, "landing-state.json"))
	if err != nil {
		t.Fatalf("read landing-state.json: %v", err)
	}
	var state struct {
		Open    []map[string]any `json:"open"`
		Refused []map[string]any `json:"refused"`
	}
	if err := json.Unmarshal(stateRaw, &state); err != nil {
		t.Fatalf("decode landing-state.json: %v", err)
	}
	if len(state.Open) != 0 {
		t.Fatalf("landing-state.json open = %+v, want empty", state.Open)
	}
	if len(state.Refused) != 1 || state.Refused[0]["commit"] != "keep-refusal" {
		t.Fatalf("landing-state.json refused = %+v, want preserved refusal", state.Refused)
	}

	for i := 0; i < 3; i++ {
		settleContinuation(t, l, &result)
	}
	if steps.gates != 1 || steps.lands != 1 || result.InfraFailures != 0 {
		t.Fatalf("gates=%d lands=%d result=%+v", steps.gates, steps.lands, result)
	}
	moves := readBackendMoves(t, f, "item-a")
	if len(moves) != 1 || moves[0].ItemID != "item-a" || moves[0].FromBackend != "claude-build" || moves[0].ToBackend != "pi-build" {
		t.Fatalf("backend moves = %+v, want one move claude-build -> pi-build", moves)
	}
}

func TestSessionTurnContinuationPreservesLandingAnswer(t *testing.T) {
	ctx := context.Background()
	_, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
	req := *d.RunRequest
	req.SessionTurn = true
	req.FreshSession = false
	durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
	writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
		CallID: "toolu_keep",
		Kind:   "refused",
		Text:   "keep me",
	})+"\n")

	origSteps := l.cfg.Steps
	var sawAnswerDuringRun bool
	l.cfg.Steps = stepFunc{
		Steps: origSteps,
		runFn: func(ctx context.Context, r run.Request) (run.Record, string, error) {
			if raw, err := os.ReadFile(filepath.Join(durableDir, landingAnswerFile)); err == nil && strings.Contains(string(raw), "toolu_keep") {
				sawAnswerDuringRun = true
			}
			return run.Record{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Backend: r.Backend, State: run.StateExited}, "", nil
		},
	}

	_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), run.Record{RunID: req.RunID, State: run.StatePaused}, "tick", l.cfg.Now(), &LoopResult{}, nil, "session-turn resume")
	if err != nil || stop != "" {
		t.Fatalf("runContinuation: stop=%q err=%v", stop, err)
	}
	if !sawAnswerDuringRun {
		t.Fatal("SessionTurn continuation removed landing-answer.json")
	}
}

// A decision re-planned onto the new profile's backend while its run stayed recorded on the
// paused one must continue (here by moving), never fail settlement with a settle-failed hold.
func TestQuotaPausedRunWithReplannedRequestBackendDoesNotFailSettle(t *testing.T) {
	_, l, steps, d, rec := quotaContinuationFixture(t, true)
	var result LoopResult
	out := l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" {
		t.Fatalf("initial settle: %+v", out)
	}
	l.cfg.Policy.DefaultBackend = "beta"
	stale := *d.RunRequest
	stale.Backend = "beta"
	d.RunRequest = &stale
	out = l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil {
		t.Fatalf("settle with re-planned request backend failed: %v", out.err)
	}
}
