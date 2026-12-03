package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func seedReadyWorkflowStep(t *testing.T, f refusalLoopFixture, l *Loop, itemID, base, nodeID, seat, backend string, nodeIndex int, at time.Time) {
	t.Helper()
	wf := &Workflow{
		Stages: []WorkflowStage{
			{ID: "plan", Seat: "plan", Access: "read_only"},
			{ID: "work", Seat: "build", Access: "write"},
			{ID: "verify", Seat: "verify", Access: "read_only"},
		},
		Exit: &WorkflowExit{EvaluatorSlot: "verify"},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var d Decision
		for _, cand := range f.decisions() {
			if cand.ItemID == itemID {
				d = cand
				break
			}
		}
		if d.ItemID == "" {
			d = f.decisions()[0]
			d.ItemID = itemID
		}
		d.Workflow = wf
		d.Attempt = 1
		d.NodeIndex = nodeIndex
		d.Seat = seat
		d.Reason = "workflow-next-node"
		d.NodeBaseSHA = base
		if d.RunRequest == nil {
			d.RunRequest = f.decisions()[0].RunRequest
		}
		req := *d.RunRequest
		req.RunID = fmt.Sprintf("run-%s-a1-n%d", itemID, nodeIndex+1)
		req.ItemID = itemID
		req.Node = nodeID
		req.NodeID = nodeID
		req.Seat = seat
		req.Backend = backend
		d.RunRequest = &req
		return appendEffect(tx, nodeAdvancedKind, req.RunID, pendingWork{
			Decision:     d,
			BaseSHA:      base,
			Ready:        true,
			LaneReleased: true,
			ParentRunID:  fmt.Sprintf("run-%s-a1-n%d", itemID, nodeIndex),
		}, at)
	})
}

func TestStartedItemReadyLaterStepOutranksUnstartedFirstStepAndVerifyBeforeWork(t *testing.T) {
	f, l := passFixture(t, "item-a-unstarted", "item-b-work", "item-c-verify")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "plan": "fixture", "verify": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	// Ranks put unstarted first, ready work second, ready verify last.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET rank='a' WHERE item_id='item-a-unstarted';
			UPDATE items SET rank='m' WHERE item_id='item-b-work';
			UPDATE items SET rank='z' WHERE item_id='item-c-verify';
		`)
		return err
	})
	seedReadyWorkflowStep(t, f, l, "item-b-work", base, "work", "build", "fixture", 1, at)
	seedReadyWorkflowStep(t, f, l, "item-c-verify", base, "verify", "verify", "fixture", 2, at)

	gotOrder := planOrder(t, l)
	wantOrder := []string{"item-c-verify", "item-b-work", "item-a-unstarted"}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("plan order = %v, want %v", gotOrder, wantOrder)
	}

	plans := map[string]Decision{}
	for _, p := range mustPlan(t, l) {
		plans[p.decision.ItemID] = p.decision
	}
	if d := plans["item-c-verify"]; d.Action != ActionDispatch || d.LaneID != "lane-1" {
		t.Fatalf("item-c-verify = %+v, want dispatch on lane-1", d)
	}
	if d := plans["item-b-work"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
		t.Fatalf("item-b-work = %+v, want hold/agent-limit behind verify", d)
	}
	if d := plans["item-a-unstarted"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
		t.Fatalf("item-a-unstarted = %+v, want hold/agent-limit behind ready steps", d)
	}

	// Once item-c-verify finishes, item-b-work (ready work) dispatches ahead of item-a-unstarted.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-c-verify'`)
		return err
	})
	plans = map[string]Decision{}
	for _, p := range mustPlan(t, l) {
		plans[p.decision.ItemID] = p.decision
	}
	if d := plans["item-b-work"]; d.Action != ActionDispatch || d.LaneID != "lane-1" {
		t.Fatalf("item-b-work after verify landed = %+v, want dispatch on lane-1", d)
	}
	if d := plans["item-a-unstarted"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
		t.Fatalf("item-a-unstarted after verify landed = %+v, want hold/agent-limit", d)
	}
}

func TestStartedItemReadyStepClassIsolationFixerAndExpress(t *testing.T) {
	f, l := passFixture(t, "fixer-main-1", "rewrite-item-1", "item-exp-unstarted", "item-exp-work", "item-ord-verify")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "plan": "fixture", "verify": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET express=1, rank='y' WHERE item_id='item-exp-unstarted';
			UPDATE items SET express=1, rank='z' WHERE item_id='item-exp-work';
			UPDATE items SET express=0, rank='a' WHERE item_id='item-ord-verify';
		`)
		return err
	})
	seedReadyWorkflowStep(t, f, l, "item-exp-work", base, "work", "build", "fixture", 1, at)
	seedReadyWorkflowStep(t, f, l, "item-ord-verify", base, "verify", "verify", "fixture", 2, at)

	gotOrder := planOrder(t, l)
	wantOrder := []string{
		"fixer-main-1",
		"rewrite-item-1",
		"item-exp-work",
		"item-exp-unstarted",
		"item-ord-verify",
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("class-isolated order = %v, want %v", gotOrder, wantOrder)
	}
}

func TestStartedItemReadyStepBlockerPromotion(t *testing.T) {
	f, l := passFixture(t, "item-a-unstarted", "item-b-work-front", "item-c-work-blocker")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "plan": "fixture", "verify": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			UPDATE items SET rank='a' WHERE item_id='item-a-unstarted';
			UPDATE items SET rank='b' WHERE item_id='item-b-work-front';
			UPDATE items SET rank='z' WHERE item_id='item-c-work-blocker';
		`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-b-work-front', 'item-c-work-blocker', ?)`, item.EdgeKindBlockedBy)
		return err
	})
	seedReadyWorkflowStep(t, f, l, "item-b-work-front", base, "work", "build", "fixture", 1, at)
	seedReadyWorkflowStep(t, f, l, "item-c-work-blocker", base, "work", "build", "fixture", 1, at)

	gotOrder := planOrder(t, l)
	wantOrder := []string{"item-c-work-blocker", "item-b-work-front", "item-a-unstarted"}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("blocker-promoted order = %v, want %v", gotOrder, wantOrder)
	}
	plans := map[string]Decision{}
	for _, p := range mustPlan(t, l) {
		plans[p.decision.ItemID] = p.decision
	}
	if d := plans["item-c-work-blocker"]; d.Action != ActionDispatch || d.LaneID != "lane-1" {
		t.Fatalf("item-c-work-blocker = %+v, want dispatch on lane-1", d)
	}
}

func TestStartedItemReadyStepWorkConservingSkipOnForkAndBackendWindow(t *testing.T) {
	// Part A: Ready later step held by ReasonForkHeld never stalls a disjoint unstarted item.
	f, l := passFixture(t, "item-fork-holder", "item-ready-fork-held", "item-unstarted-disjoint")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "plan": "fixture", "verify": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	leaseRunningFixtureItem(t, f, l, "item-fork-holder", "lane-1")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		holderDeliv, _ := json.Marshal(map[string]any{"kind": "fork", "fork": "shared-fork"})
		heldDeliv, _ := json.Marshal(map[string]any{"kind": "fork", "fork": "shared-fork"})
		if err := appendEffect(tx, "drain.delivery-decision", "item-fork-holder", map[string]any{
			"item_id": "item-fork-holder", "kind": "fork", "fork": "shared-fork",
		}, at); err != nil {
			return err
		}
		if err := appendEffect(tx, "drain.delivery-decision", "item-ready-fork-held", map[string]any{
			"item_id": "item-ready-fork-held", "kind": "fork", "fork": "shared-fork",
		}, at); err != nil {
			return err
		}
		_ = holderDeliv
		_ = heldDeliv
		_, err := tx.Exec(`
			UPDATE items SET rank='z' WHERE item_id='item-ready-fork-held';
			UPDATE items SET rank='a' WHERE item_id='item-unstarted-disjoint';
		`)
		return err
	})
	seedReadyWorkflowStep(t, f, l, "item-ready-fork-held", base, "work", "build", "fixture", 1, at)

	plans := map[string]Decision{}
	for _, p := range mustPlan(t, l) {
		plans[p.decision.ItemID] = p.decision
	}
	if d := plans["item-ready-fork-held"]; d.Action != ActionHold || d.Reason != ReasonForkHeld || d.DeferredBy != "item-fork-holder" {
		t.Fatalf("item-ready-fork-held = %+v, want hold/fork-held behind item-fork-holder", d)
	}
	if d := plans["item-unstarted-disjoint"]; d.Action != ActionDispatch || d.LaneID != "lane-2" {
		t.Fatalf("item-unstarted-disjoint = %+v, want dispatch on lane-2", d)
	}

	// Part B (OQ-SSD2 Option A): build backend window closure holds ready build step
	// without throttling independent classify/plan first steps.
	f2, l2 := passFixture(t, "item-ready-build", "item-unstarted-plan")
	l2.cfg.Lanes = []string{"lane-1"}
	l2.cfg.Policy.Seats = map[string]string{"build": "build-be", "plan": "plan-be"}
	l2.cfg.Policy.Backends["build-be"] = Backend{Adapter: "/bin/true"}
	l2.cfg.Policy.Backends["plan-be"] = Backend{Adapter: "/bin/true"}
	at2 := time.Now().UTC().Truncate(time.Second)
	l2.cfg.Now = func() time.Time { return at2 }
	base2 := runGit(t, f2.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f2, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET seat='plan', rank='a' WHERE item_id='item-unstarted-plan';
			UPDATE items SET seat='build', rank='z' WHERE item_id='item-ready-build';
		`)
		return err
	})
	seedReadyWorkflowStep(t, f2, l2, "item-ready-build", base2, "work", "build", "build-be", 1, at2)

	reset := at2.Add(time.Hour).Truncate(time.Second)
	report := filepath.Join(f2.root, "build-quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	rec := run.Record{
		RunID:        "run-quota-1",
		ItemID:       "item-ready-build",
		LaneID:       "lane-1",
		Backend:      "build-be",
		State:        run.StateExited,
		ExitCode:     countPtr(1),
		StartedAt:    at2.Format(time.RFC3339),
		FinishedAt:   at2.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}},
	}
	fixtureWrite(t, f2, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l2.recordBackendWindow(context.Background(), rec); err != nil {
		t.Fatalf("recordBackendWindow: %v", err)
	}

	plans2 := map[string]Decision{}
	for _, p := range mustPlan(t, l2) {
		plans2[p.decision.ItemID] = p.decision
	}
	if d := plans2["item-ready-build"]; d.Action != ActionHold || d.Reason != ReasonBackendWindow {
		t.Fatalf("item-ready-build = %+v, want hold/backend-window", d)
	}
	if d := plans2["item-unstarted-plan"]; d.Action != ActionDispatch || d.LaneID != "lane-1" {
		t.Fatalf("item-unstarted-plan = %+v, want dispatch on lane-1 (OQ-SSD2 Option A)", d)
	}
}

func TestStartedItemMultiPassLoopDispatchesReadyWorkAheadOfNewFirstStep(t *testing.T) {
	f, l := passFixture(t, "item-unstarted-front", "item-ready-back")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "plan": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET rank='a' WHERE item_id='item-unstarted-front';
			UPDATE items SET rank='z' WHERE item_id='item-ready-back';
		`)
		return err
	})
	seedReadyWorkflowStep(t, f, l, "item-ready-back", base, "work", "build", "fixture", 1, at)

	// Pass 1: build-seat backend window is closed -> item-ready-back is held (ReasonBackendWindow),
	// and item-unstarted-front (plan seat? wait: both use fixture here; test with no lanes first then restore).
	savedLanes := l.cfg.Lanes
	l.cfg.Lanes = nil
	var res LoopResult
	if _, err := l.passMode(ctx, &res); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	rows := readReadyStepHoldRows(t, f.storePath)
	if row, ok := rows["item-ready-back"]; !ok || row.Reason != ReasonNoLane {
		t.Fatalf("ready_step_holds after pass 1 = %+v, want item-ready-back held on no-lane", rows)
	}

	// Pass 2: 1 lane opens -> item-ready-back (rank 'z', ready work) dispatches ahead of item-unstarted-front (rank 'a').
	l.cfg.Lanes = savedLanes
	at = at.Add(10 * time.Second)
	if _, err := l.passMode(ctx, &res); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	var dispatched []string
	st := openFixture(t, f.storePath)
	defer st.Close()
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id FROM dispatches WHERE action = ? ORDER BY rowid`, ActionDispatch)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			dispatched = append(dispatched, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dispatched, []string{"item-ready-back"}) {
		t.Fatalf("pass 2 dispatched = %v, want [item-ready-back]", dispatched)
	}
	if rows := readReadyStepHoldRows(t, f.storePath); len(rows) != 0 {
		t.Fatalf("ready_step_holds after dispatch = %+v, want empty", rows)
	}
}
