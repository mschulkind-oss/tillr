package drain

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/scalepause"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExpressLimitZeroIsBindingOnlyWhenSet(t *testing.T) {
	t.Parallel()
	p := &planner{Tick: Pass{ItemWorktrees: true, ExpressLimitSet: true}, RunningAgentLimit: 3}
	if p.OrdinaryAgentSlotOpen(true, false, "") {
		t.Fatal("an express start was allowed under a saved express target of 0")
	}
	if !p.LaneShort {
		t.Fatal("a refused express start did not record the capacity shortfall")
	}
	if !p.OrdinaryAgentSlotOpen(true, true, "") {
		t.Fatal("an express command run was held by the express target")
	}
	if !p.OrdinaryAgentSlotOpen(false, false, "") {
		t.Fatal("an ordinary start was held by the express target")
	}
}

func TestScaleTargetsSavesZeroExpressAndOrdinary(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := ScaleTargets(ctx, path, ScaleRequest{}); err == nil {
		t.Fatal("a scale with no target was accepted")
	}
	zero, two := 0, 2
	if _, err := ScaleTargets(ctx, path, ScaleRequest{Ordinary: &zero, Express: &two}); err != nil {
		t.Fatal(err)
	}
	if _, err := ScaleTargets(ctx, path, ScaleRequest{Express: &zero, Pause: true}); err != nil {
		t.Fatal(err)
	}
	rows, err := runtimeconfig.Read(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if rows[runtimeconfig.OrdinaryLanes].Value != float64(0) || rows[runtimeconfig.ExpressLanes].Value != float64(0) {
		t.Fatalf("saved targets = %+v, want ordinary 0 and express 0", rows)
	}
	neg := -1
	if _, err := ScaleTargets(ctx, path, ScaleRequest{Express: &neg}); err == nil {
		t.Fatal("a negative express target was accepted")
	}
}

func TestWaitScaleReturnsOnAcknowledgementAndKeepsTargetOnTimeout(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	three := 3
	res := ScaleResult{Ordinary: &three, LoopPresent: true}
	if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.OrdinaryLanes, three, "op", time.Now(), true); err != nil {
		t.Fatal(err)
	}
	ok, err := WaitScale(ctx, path, res, 50*time.Millisecond, 10*time.Millisecond)
	if err != nil || ok {
		t.Fatalf("WaitScale with no acknowledgement = %v, %v; want a clean timeout", ok, err)
	}
	if rows, _ := runtimeconfig.Read(ctx, path); rows[runtimeconfig.OrdinaryLanes].Value != float64(3) {
		t.Fatalf("timeout dropped the stored target: %+v", rows)
	}
	if err := scalepause.Acknowledge(ctx, path, scalepause.Ordinary, 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := WaitScale(ctx, path, res, time.Second, 10*time.Millisecond); err != nil || !ok {
		t.Fatalf("WaitScale after acknowledgement = %v, %v", ok, err)
	}
	if ok, err := WaitScale(ctx, path, ScaleResult{Ordinary: &three}, time.Second, 10*time.Millisecond); err != nil || !ok {
		t.Fatalf("WaitScale with no loop = %v, %v; want an immediate true", ok, err)
	}
}

// seedScaleWorker leases a lane to a running run so Running and scaleHold can count it.
func seedScaleWorker(t *testing.T, tx *store.Tx, lane, runID string, express bool, started int64) {
	t.Helper()
	exp := 0
	if express {
		exp = 1
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO items(item_id,title,state,updated_at,express) VALUES(?,?,?,?,?)`, []any{lane, lane, "in-queue", 1, exp}},
		{`INSERT INTO lanes(lane_id,state, retention_state,run_id,leased_until) VALUES(?,?,'leased',?,NULL)`, []any{lane, "leased", runID}},
		{`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?,?,?,?,?,0,'[]',0)`, []any{runID, lane, lane, "alpha", "running", started}},
	} {
		if _, err := tx.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScaleHoldExpressItemWorktreesWithoutOverrideDoesNotDeadlock(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		seedScaleWorker(t, tx, "item-exp", "run-exp", true, 1)
		return scalepause.Record(tx, scalepause.Worker{RunID: "run-exp", ItemID: "item-exp", LaneID: "item-exp"}, scalepause.Express, at)
	}); err != nil {
		t.Fatal(err)
	}
	l := &Loop{cfg: LoopConfig{
		Store:         path,
		ItemWorktrees: true,
		Lanes:         []string{"lane-1", "lane-2", "lane-3", "lane-4"},
		Now:           func() time.Time { return at },
	}}
	d := Decision{ItemID: "item-exp", LaneID: "item-exp", RunRequest: &run.Request{RunID: "run-exp", Backend: "alpha"}}
	done := make(chan struct {
		held bool
		err  error
	}, 1)
	go func() {
		held, err := l.scaleHold(ctx, d, "run-exp")
		done <- struct {
			held bool
			err  error
		}{held: held, err: err}
	}()

	select {
	case got := <-done:
		if got.err != nil || got.held {
			t.Fatalf("scaleHold express release = %v, %v; want released without a hold", got.held, got.err)
		}
	case <-time.After(hangGuard):
		t.Fatal("scaleHold deadlocked resolving the express target while holding scale.mu")
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		h, err := scalepause.Lookup(r, "run-exp")
		if h != nil {
			t.Errorf("a released express hold still has a scale pause row: %+v", h)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestScaleHoldKeepsPausedRunDormantUntilRoom(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		seedScaleWorker(t, tx, "item-old", "run-old", false, 1)
		seedScaleWorker(t, tx, "item-mid", "run-mid", false, 2)
		seedScaleWorker(t, tx, "item-new", "run-new", false, 3)
		seedScaleWorker(t, tx, "item-exp", "run-exp", true, 4)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var newestFirst []string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		ws, err := scalepause.Running(tx.Reader(), scalepause.Ordinary, at)
		for _, w := range ws {
			newestFirst = append(newestFirst, w.RunID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(newestFirst) != 3 || newestFirst[0] != "run-new" || newestFirst[2] != "run-old" {
		t.Fatalf("ordinary running workers newest first = %v, want run-new, run-mid, run-old without the express run", newestFirst)
	}
	// Scale-pause the newest worker: it leaves the running count but keeps its lane.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return scalepause.Record(tx, scalepause.Worker{RunID: "run-new", ItemID: "item-new", LaneID: "item-new"}, scalepause.Ordinary, at)
	}); err != nil {
		t.Fatal(err)
	}
	l := &Loop{cfg: LoopConfig{Store: path, Lanes: []string{"lane-1", "lane-2"}, Now: func() time.Time { return at }}}
	d := Decision{ItemID: "item-new", LaneID: "item-new", RunRequest: &run.Request{RunID: "run-new", Backend: "alpha"}}
	held, err := l.scaleHold(ctx, d, "run-new")
	if err != nil || !held {
		t.Fatalf("scaleHold at 2 running of target 2 = %v, %v; want held", held, err)
	}
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}
	held, err = l.scaleHold(ctx, d, "run-new")
	if err != nil || held {
		t.Fatalf("scaleHold after the target rose to 3 = %v, %v; want released", held, err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		h, err := scalepause.Lookup(r, "run-new")
		if h != nil {
			t.Errorf("a released hold still has a scale pause row: %+v", h)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if held, err := l.scaleHold(ctx, d, "run-mid"); err != nil || held {
		t.Fatalf("scaleHold of a run with no scale pause = %v, %v; want not held", held, err)
	}
}

func TestApplyScalePausesPausesNewestSingleRunsAboveTargetDurably(t *testing.T) {
	f, l, steps, d, _ := quotaContinuationFixture(t, true)
	ctx := context.Background()
	base := l.laneBase(d.LaneID)
	dir := l.laneDirPath("lane-2")
	runGit(t, f.root, "worktree", "add", "-q", "-b", LaneBranch(f.laneRoot, "lane-2"), filepath.Join(dir, WorktreeDir), TrunkRef)
	peer := d
	peer.ItemID, peer.LaneID = "item-b", "lane-2"
	req := *d.RunRequest
	req.ItemID, req.LaneID, req.RunID = peer.ItemID, peer.LaneID, "run-peer"
	peer.RunRequest = &req
	db, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, db, peer.ItemID)
	db.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(ctx, tx, req, peer.LaneID, steps.at); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?,?,?,?,?,0,'[]',0)`, req.RunID, req.ItemID, req.LaneID, req.Backend, run.StateRunning, steps.at.UnixMilli()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{Decision: peer, BaseSHA: base}, steps.at)
	})
	// With one ordinary lane offered and the peer running, a pause request has nothing to
	// pause until the pool is lowered below the running count.
	if err := scalepause.RequestPause(ctx, f.storePath, scalepause.Ordinary, steps.at); err != nil {
		t.Fatal(err)
	}
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	if err := l.applyScalePauses(ctx); err != nil {
		t.Fatal(err)
	}
	if err := scalepause.RequestPause(ctx, f.storePath, scalepause.Ordinary, steps.at); err != nil {
		t.Fatal(err)
	}
	l.cfg.Lanes = nil
	if err := l.applyScalePauses(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var pauses, requests, intents int
		if err := r.QueryRow(`SELECT count(*) FROM scale_pauses WHERE run_id=? AND pool='ordinary'`, req.RunID).Scan(&pauses); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_id=?`, run.PauseRequestKind, req.RunID).Scan(&requests); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM scale_pause_intents`).Scan(&intents); err != nil {
			return err
		}
		var backend, state string
		if err := r.QueryRow(`SELECT backend,state FROM quota_pauses WHERE run_id=?`, req.RunID).Scan(&backend, &state); err != nil {
			return err
		}
		if pauses != 1 || requests != 1 || intents != 0 || state != "requested" {
			t.Errorf("scale pauses=%d pause requests=%d intents left=%d quota state=%s; want 1, 1, 0, requested (the first pass had no excess)", pauses, requests, intents, state)
		}
		return nil
	})
}

func TestPlannerHoldsScalePausedRunWithoutSettlingUntilTheTargetRises(t *testing.T) {
	f, l, steps, d, refusal := quotaContinuationFixture(t, true)
	ctx := context.Background()
	base := l.laneBase(d.LaneID)
	dir := l.laneDirPath("lane-2")
	runGit(t, f.root, "worktree", "add", "-q", "-b", LaneBranch(f.laneRoot, "lane-2"), filepath.Join(dir, WorktreeDir), TrunkRef)
	for name, body := range map[string]string{BaseSHAFile: base + "\n", FenceFile: "one.txt\ntwo.txt\n", BriefFile: "finish peer attempt\n", SessionIDFile: "33b5f2d2-0cd4-4a49-b293-c58f5635561f\n"} {
		writeForkFile(t, filepath.Join(dir, name), body)
	}
	peer := d
	peer.ItemID, peer.LaneID = "item-b", "lane-2"
	req := *d.RunRequest
	req.ItemID, req.LaneID, req.RunID = peer.ItemID, peer.LaneID, "run-peer"
	peer.RunRequest = &req
	db, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	seedRefusalItem(t, db, peer.ItemID)
	db.Close()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(ctx, tx, req, peer.LaneID, steps.at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{Decision: peer, BaseSHA: base}, steps.at)
	})
	if err := l.recordBackendWindow(ctx, refusal); err != nil {
		t.Fatal(err)
	}
	paused := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StatePaused, EndCause: run.EndRestart, StartedAt: steps.at.Format("2006-01-02T15:04:05Z07:00"), FinishedAt: steps.at.Format("2006-01-02T15:04:05Z07:00")}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, paused); err != nil {
			return err
		}
		if err := scalepause.EnsureSchema(tx); err != nil {
			return err
		}
		return scalepause.Record(tx, scalepause.Worker{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID}, scalepause.Ordinary, steps.at)
	})
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.OrdinaryLanes, 0, "op", steps.at, true); err != nil {
		t.Fatal(err)
	}
	steps.at = steps.at.Add(2 * time.Hour) // the backend window has reopened
	peerDecision := func() Decision {
		for _, p := range mustPlan(t, l) {
			if p.decision.ItemID == peer.ItemID {
				return p.decision
			}
		}
		t.Fatal("the planner dropped the scale-paused run")
		return Decision{}
	}
	if got := peerDecision(); got.Action != ActionHold || got.Reason != ReasonAgentLimit {
		t.Fatalf("scale-held run planned as %s/%s, want hold/%s with no settle dispatch", got.Action, got.Reason, ReasonAgentLimit)
	}
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.OrdinaryLanes, 10, "op", steps.at, true); err != nil {
		t.Fatal(err)
	}
	if got := peerDecision(); got.Reason == ReasonAgentLimit {
		t.Fatalf("run stayed held after the target rose: %+v", got)
	}
}
