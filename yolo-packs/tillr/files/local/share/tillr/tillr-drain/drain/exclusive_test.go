package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func setItemExclusive(t *testing.T, f refusalLoopFixture, id string, exclusive bool) {
	t.Helper()
	val := 0
	if exclusive {
		val = 1
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET exclusive=? WHERE item_id=?`, val, id)
		return err
	})
}

// TestExclusiveItemHeldWhenOtherAgentRunning covers c6: marking an item exclusive
// while another ordinary agent is running holds the exclusive item with ReasonExclusiveBusy
// and a mover that names the running work, holds items ranked behind it behind the
// drain-down barrier, and dispatches the exclusive item once the running work finishes.
func TestExclusiveItemHeldWhenOtherAgentRunning(t *testing.T) {
	f, l := passFixture(t, "item-1-run", "item-2-excl", "item-3-behind")
	at := l.cfg.Now().UTC()
	setItemExclusive(t, f, "item-2-excl", true)

	activeReq := &run.Request{RunID: "run-item-1-run-a1", ItemID: "item-1-run", LaneID: "lane-1", Backend: "fixture"}
	activeDec := Decision{ItemID: "item-1-run", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Seat: "build", RunRequest: activeReq}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *activeReq, "lane-1", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, activeReq.RunID, &pendingWork{Decision: activeDec}, at)
	})

	lanes := []string{"lane-1", "lane-2", "lane-3"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)

	if got["item-2-excl"].Action != ActionHold || got["item-2-excl"].Reason != ReasonExclusiveBusy || got["item-2-excl"].DeferredBy != "run-item-1-run-a1" {
		t.Fatalf("item-2-excl = %+v, want hold/%s deferred by run-item-1-run-a1", got["item-2-excl"], ReasonExclusiveBusy)
	}
	if got["item-3-behind"].Action != ActionHold || got["item-3-behind"].Reason != ReasonExclusiveWaiting || got["item-3-behind"].DeferredBy != "item-2-excl" {
		t.Fatalf("item-3-behind = %+v, want hold/%s deferred by item-2-excl", got["item-3-behind"], ReasonExclusiveWaiting)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, pass, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		byID := map[string]WhyRow{}
		for _, row := range answer.Rows {
			byID[row.ItemID] = row
		}
		exclRow, ok := byID["item-2-excl"]
		if !ok {
			t.Fatal("why missing row for item-2-excl")
		}
		if exclRow.Reason != ReasonExclusiveBusy || exclRow.Position != "queued" || exclRow.Class != "waits on work" || exclRow.Where != "queue" {
			t.Fatalf("why item-2-excl = %+v, want queued/%s waits on work in queue", exclRow, ReasonExclusiveBusy)
		}
		if exclRow.Mover != "drain; run-item-1-run-a1" || len(exclRow.WaitingOn) != 1 || exclRow.WaitingOn[0] != "run-item-1-run-a1" {
			t.Fatalf("why item-2-excl mover=%q waiting_on=%v, want 'drain; run-item-1-run-a1'", exclRow.Mover, exclRow.WaitingOn)
		}
		behindRow, ok := byID["item-3-behind"]
		if !ok {
			t.Fatal("why missing row for item-3-behind")
		}
		if behindRow.Reason != ReasonExclusiveWaiting || behindRow.Mover != "drain; item-2-excl" {
			t.Fatalf("why item-3-behind = %+v, want %s with mover 'drain; item-2-excl'", behindRow, ReasonExclusiveWaiting)
		}
		return nil
	})

	// Finish item-1-run; item-2-excl now dispatches solo and holds item-3-behind on exclusive-active.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='free', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id='lane-1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-1-run'`, StateLanded); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, activeReq.RunID, struct{}{}, at)
	})

	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-2-excl"].Action != ActionDispatch {
		t.Fatalf("after item-1-run finishes, item-2-excl = %+v, want dispatch", got["item-2-excl"])
	}
	if got["item-3-behind"].Action != ActionHold || got["item-3-behind"].Reason != ReasonExclusiveActive {
		t.Fatalf("while item-2-excl dispatches in same tick, item-3-behind = %+v, want hold/%s", got["item-3-behind"], ReasonExclusiveActive)
	}
}

// TestExclusiveItemHoldsOtherStartsUntilItEnds covers c7: while an exclusive item runs
// (across its worker lease, workflow node handoff, and candidate gate), the planner
// starts no other ordinary or express agent, and resumes starts when it ends.
func TestExclusiveItemHoldsOtherStartsUntilItEnds(t *testing.T) {
	f, l := passFixture(t, "item-excl", "item-ord", "item-exp")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture", "build": "fixture"}
	setItemExclusive(t, f, "item-excl", true)
	setItemExpress(t, f, "item-exp", true)

	w := &Workflow{
		Name:    "two-step",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "design", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "plan", To: "build"}},
	}
	backend := "fixture"
	n1Req := &run.Request{RunID: "run-item-excl-a1-n1", ItemID: "item-excl", LaneID: "lane-1", Backend: backend, NodeID: "plan"}
	n1Dec := Decision{ItemID: "item-excl", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 0, Seat: "design", RunRequest: n1Req}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id, state) VALUES ('express-1', 'free')`); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *n1Req, "lane-1", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, n1Req.RunID, &pendingWork{Decision: n1Dec}, at)
	})

	lanes := []string{"lane-1", "lane-2", "express-1"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}

	// 1. Exclusive node 1 running on lane-1: neither item-ord nor item-exp may start on free lanes.
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-ord"].Action != ActionHold || got["item-ord"].Reason != ReasonExclusiveActive || got["item-ord"].DeferredBy != "run-item-excl-a1-n1" {
		t.Fatalf("while exclusive runs, item-ord = %+v, want hold/%s deferred by run-item-excl-a1-n1", got["item-ord"], ReasonExclusiveActive)
	}
	if got["item-exp"].Action != ActionHold || got["item-exp"].Reason != ReasonExclusiveActive || got["item-exp"].DeferredBy != "run-item-excl-a1-n1" {
		t.Fatalf("while exclusive runs, item-exp = %+v, want hold/%s deferred by run-item-excl-a1-n1", got["item-exp"], ReasonExclusiveActive)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, pass, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		for _, row := range answer.Rows {
			if row.ItemID == "item-ord" {
				if row.Reason != ReasonExclusiveActive || row.Mover != "drain; run-item-excl-a1-n1" {
					t.Fatalf("why item-ord = %+v, want %s with mover 'drain; run-item-excl-a1-n1'", row, ReasonExclusiveActive)
				}
			}
		}
		return nil
	})

	// 2. Exclusive workflow advances between nodes (Ready=true, lane-1 released): still holds others, and dispatches node 2!
	n2Req := &run.Request{RunID: "run-item-excl-a1-n2", ItemID: "item-excl", LaneID: "lane-1", Backend: backend, NodeID: "build"}
	n2Dec := Decision{ItemID: "item-excl", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: n2Req}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='free', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id='lane-1'`); err != nil {
			return err
		}
		return appendEffect(tx, nodeAdvancedKind, n2Req.RunID, &pendingWork{Decision: n2Dec, Ready: true, ParentRunID: n1Req.RunID}, at)
	})
	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-excl"].Action != ActionDispatch || got["item-excl"].RunRequest.RunID != "run-item-excl-a1-n2" {
		t.Fatalf("node handoff: item-excl = %+v, want dispatch of n2", got["item-excl"])
	}
	if got["item-ord"].Action != ActionHold || got["item-ord"].Reason != ReasonExclusiveActive {
		t.Fatalf("node handoff: item-ord = %+v, want hold/%s", got["item-ord"], ReasonExclusiveActive)
	}

	// 3. Exclusive item ends (lands): planner immediately resumes starting item-ord and item-exp!
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-excl'`, StateLanded); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, n2Req.RunID, struct{}{}, at)
	})
	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-ord"].Action != ActionDispatch {
		t.Fatalf("after exclusive ends, item-ord = %+v, want dispatch", got["item-ord"])
	}
	if got["item-exp"].Action != ActionDispatch {
		t.Fatalf("after exclusive ends, item-exp = %+v, want dispatch", got["item-exp"])
	}
}

func TestExclusiveItemHeldByCandidateGateBaseReplayAndTrunkProof(t *testing.T) {
	f, l := passFixture(t, "item-other", "item-excl")
	at := l.cfg.Now().UTC()
	setItemExclusive(t, f, "item-excl", true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-other'`, StateLanded)
		return err
	})

	lanes := []string{"lane-1", "lane-2"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}

	// 1. Active candidate gate recorded via gate.started event holds item-excl.
	gateRunID := "run-item-other-a1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, err := json.Marshal(gateStartedPayload{RunID: gateRunID, ItemID: "item-other", LaneID: "lane-1"})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: GateStartedKind, ObjectType: "run", ObjectID: &gateRunID, Payload: body, At: at})
		return err
	})
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-excl"].Action != ActionHold || got["item-excl"].Reason != ReasonExclusiveBusy || got["item-excl"].DeferredBy != "gate:"+gateRunID {
		t.Fatalf("during candidate gate, item-excl = %+v, want hold/%s deferred by gate:%s", got["item-excl"], ReasonExclusiveBusy, gateRunID)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, examinationDoneKind, gateRunID, struct{}{}, at.Add(time.Second))
	})

	// 2. Active base replay recorded via drain.base-replay-started holds item-excl.
	replayRunID := "run-replay-a1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, err := json.Marshal(BaseReplayStartedPayload{BaseSHA: "111111111111", ItemID: "item-other", RunID: replayRunID, Checks: []string{"unit"}, ActiveReplays: 1})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: BaseReplayStartedKind, ObjectType: "run", ObjectID: &replayRunID, Payload: body, At: at.Add(2 * time.Second)})
		return err
	})
	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-excl"].Action != ActionHold || got["item-excl"].Reason != ReasonExclusiveBusy || got["item-excl"].DeferredBy != "base-replay:"+replayRunID {
		t.Fatalf("during base replay, item-excl = %+v, want hold/%s deferred by base-replay:%s", got["item-excl"], ReasonExclusiveBusy, replayRunID)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, err := json.Marshal(BaseReplayEndedPayload{BaseSHA: "111111111111", ItemID: "item-other", RunID: replayRunID, Checks: []string{"unit"}, Outcome: "green", ActiveReplays: 0})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: BaseReplayEndedKind, ObjectType: "run", ObjectID: &replayRunID, Payload: body, At: at.Add(3 * time.Second)})
		return err
	})

	// 3. Active trunk proof recorded via drain.heavy-progress holds item-excl until ended.
	trunkObj := "main"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, err := json.Marshal(heavyrun.HeavyProgressFact{TipSHA: "abcdef1234567890", Phase: "started"})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: heavyrun.HeavyProgressKind, ObjectType: "trunk", ObjectID: &trunkObj, Payload: body, At: at.Add(4 * time.Second)})
		return err
	})
	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-excl"].Action != ActionHold || got["item-excl"].Reason != ReasonExclusiveBusy || !strings.HasPrefix(got["item-excl"].DeferredBy, "trunk-proof:") {
		t.Fatalf("during trunk proof, item-excl = %+v, want hold/%s deferred by trunk-proof", got["item-excl"], ReasonExclusiveBusy)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, err := json.Marshal(heavyrun.HeavyProgressFact{TipSHA: "abcdef1234567890", Phase: "ended", Outcome: "green"})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: heavyrun.HeavyProgressKind, ObjectType: "trunk", ObjectID: &trunkObj, Payload: body, At: at.Add(5 * time.Second)})
		return err
	})

	// All four store-derived classes idle: item-excl dispatches!
	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-excl"].Action != ActionDispatch {
		t.Fatalf("once gate, replay, and trunk proof end, item-excl = %+v, want dispatch", got["item-excl"])
	}
}

func TestExclusiveActiveDefersCandidateGateAndTrunkProofAndPreventsSameTickCoDispatch(t *testing.T) {
	// Part A: Same-tick co-dispatch prevention when an ordinary item precedes an exclusive item,
	// and blocked exclusive item sets NO barrier against later items.
	f, l := passFixture(t, "item-1-ahead", "item-2-excl", "item-3-after")
	at := l.cfg.Now().UTC()
	setItemExclusive(t, f, "item-2-excl", true)

	lanes := []string{"lane-1", "lane-2", "lane-3"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}

	// On an idle 3-lane machine, item-1-ahead dispatches on lane-1, item-2-excl holds on
	// ReasonExclusiveBusy (naming run-item-1-ahead-a1) instead of co-dispatching, and
	// item-3-after holds behind item-2-excl's barrier on ReasonExclusiveWaiting.
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-1-ahead"].Action != ActionDispatch {
		t.Fatalf("item-1-ahead = %+v, want dispatch", got["item-1-ahead"])
	}
	if got["item-2-excl"].Action != ActionHold || got["item-2-excl"].Reason != ReasonExclusiveBusy || got["item-2-excl"].DeferredBy != "run-item-1-ahead-a1" {
		t.Fatalf("same-tick item-2-excl = %+v, want hold/%s deferred by run-item-1-ahead-a1", got["item-2-excl"], ReasonExclusiveBusy)
	}
	if got["item-3-after"].Action != ActionHold || got["item-3-after"].Reason != ReasonExclusiveWaiting || got["item-3-after"].DeferredBy != "item-2-excl" {
		t.Fatalf("same-tick item-3-after = %+v, want hold/%s deferred by item-2-excl", got["item-3-after"], ReasonExclusiveWaiting)
	}

	// If item-2-excl is blocked on an unmet dependency, it sets NO barrier: item-3-after dispatches!
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by) VALUES ('item-2-excl', 'item-1-ahead')`)
		return err
	})
	got = planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-2-excl"].Action != ActionHold || got["item-2-excl"].Reason != ReasonBlocked {
		t.Fatalf("blocked item-2-excl = %+v, want hold/%s", got["item-2-excl"], ReasonBlocked)
	}
	if got["item-3-after"].Action != ActionDispatch {
		t.Fatalf("when item-2-excl is blocked, item-3-after = %+v, want dispatch without barrier", got["item-3-after"])
	}

	// Part B: While an exclusive item is active, claimCandidateGate and startHeavy defer,
	// and resume once the exclusive item finishes.
	fc, lc, cand := heldCandidateFixture(t)
	heavyCalls := 0
	lc.cfg.Steps = heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		heavyCalls++
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}}
	ctx := context.Background()
	now := lc.cfg.Now().UTC()
	exclReq := &run.Request{RunID: "run-solo-a1", ItemID: "item-solo", LaneID: "lane-2", Backend: "fixture"}
	exclDec := Decision{ItemID: "item-solo", LaneID: "lane-2", Action: ActionDispatch, Attempt: 1, Seat: "build", RunRequest: exclReq}
	fixtureWrite(t, fc, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, exclusive, updated_at) VALUES ('item-solo', 'Solo', 'in-queue', 1, 1000)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id, state) VALUES ('lane-2', 'free')`); err != nil {
			return err
		}
		if _, err := run.ClaimLease(ctx, tx, *exclReq, "lane-2", now); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, exclReq.RunID, &pendingWork{Decision: exclDec}, now)
	})

	claim, err := lc.claimCandidateGate(ctx, cand.ItemID, cand.RunID, now)
	if err != nil || claim.claimed {
		t.Fatalf("claimCandidateGate while exclusive active: claimed=%v err=%v, want false/nil", claim.claimed, err)
	}
	if err := lc.startHeavy(ctx, cand.BaseSHA); err != nil {
		t.Fatalf("startHeavy while exclusive active: %v", err)
	}
	lc.heavyState.Mu.Lock()
	heavyRunningWhileExcl := lc.heavyState.Running
	heavyWantedWhileExcl := lc.heavyState.Wanted
	lc.heavyState.Mu.Unlock()
	if heavyRunningWhileExcl || heavyWantedWhileExcl != cand.BaseSHA || heavyCalls != 0 {
		t.Fatalf("heavy state while exclusive active: running=%v wanted=%q calls=%d, want false/%q/0", heavyRunningWhileExcl, heavyWantedWhileExcl, heavyCalls, cand.BaseSHA)
	}

	// End item-solo; claimCandidateGate now succeeds!
	fixtureWrite(t, fc, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='free', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id='lane-2'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-solo'`, StateLanded); err != nil {
			return err
		}
		return appendEffect(tx, examinationDoneKind, exclReq.RunID, struct{}{}, now)
	})
	claim, err = lc.claimCandidateGate(ctx, cand.ItemID, cand.RunID, now)
	if err != nil || !claim.claimed {
		t.Fatalf("claimCandidateGate after exclusive ends: claimed=%v err=%v, want true/nil", claim.claimed, err)
	}
}

func TestExclusiveItemReleasesStaleUnboundedLeaseWithNoRunRow(t *testing.T) {
	f, l := passFixture(t, "item-excl")
	l.cfg.Steps = &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: l.cfg.Now}
	at := l.cfg.Now().UTC()
	setItemExclusive(t, f, "item-excl", true)

	const staleLane = "lane_closing-item-request-2518dd0331-3"
	const staleRun = "closing-item-request-2518dd0331-3"
	runDir := RunDir(f.root, staleRun)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, RunRecordFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, RunStderrFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state, retention_state, run_id, leased_until) VALUES (?, 'leased', 'leased', ?, NULL)`, staleLane, staleRun)
		return err
	})

	plans, _, err := l.passPlans(context.Background(), at)
	if err != nil {
		t.Fatalf("passPlans: %v", err)
	}
	var exclDec *Decision
	for i := range plans {
		if plans[i].decision.ItemID == "item-excl" {
			exclDec = &plans[i].decision
			break
		}
	}
	if exclDec == nil || exclDec.Action != ActionDispatch {
		t.Fatalf("item-excl decision = %+v, want %s", exclDec, ActionDispatch)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var runID *string
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = ?`, staleLane).Scan(&state, &runID); err != nil {
			return err
		}
		if state != run.LaneStateIdle || runID != nil {
			t.Fatalf("lane %s = (state=%q, run_id=%v), want idle/nil", staleLane, state, runID)
		}
		events, err := r.EventsOfKind(0, laneReleasedKind)
		if err != nil {
			return err
		}
		var matched bool
		for _, ev := range events {
			if ev.ObjectID == nil || *ev.ObjectID != staleRun {
				continue
			}
			var payload struct {
				LaneID   string `json:"lane_id"`
				RunID    string `json:"run_id"`
				Cause    string `json:"cause"`
				Evidence string `json:"evidence"`
			}
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				return err
			}
			if payload.LaneID != staleLane || payload.RunID != staleRun || payload.Evidence == "" {
				t.Fatalf("drain.lane-released payload = %+v, want lane_id=%q run_id=%q and non-empty evidence", payload, staleLane, staleRun)
			}
			matched = true
		}
		if !matched {
			t.Fatalf("missing %s event for run %s", laneReleasedKind, staleRun)
		}
		return nil
	})
}

func TestExclusiveItemHeldWhenUnboundedLeaseHasLiveRun(t *testing.T) {
	f, l := passFixture(t, "item-excl")
	l.cfg.Steps = &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: l.cfg.Now}
	at := l.cfg.Now().UTC()
	setItemExclusive(t, f, "item-excl", true)

	const liveLane = "lane-1"
	const liveRun = "live-unbounded-run"
	runDir := RunDir(f.root, liveRun)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recFile, err := os.OpenFile(filepath.Join(runDir, RunRecordFile), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { recFile.Close() })

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state, retention_state, run_id, leased_until) VALUES (?, 'leased', 'leased', ?, NULL)
			ON CONFLICT(lane_id) DO UPDATE SET state='leased', retention_state='leased', run_id=excluded.run_id, leased_until=NULL`, liveLane, liveRun)
		return err
	})

	plans, _, err := l.passPlans(context.Background(), at)
	if err != nil {
		t.Fatalf("passPlans: %v", err)
	}
	var exclDec *Decision
	for i := range plans {
		if plans[i].decision.ItemID == "item-excl" {
			exclDec = &plans[i].decision
			break
		}
	}
	if exclDec == nil || exclDec.Action != ActionHold || exclDec.Reason != ReasonExclusiveBusy || exclDec.DeferredBy != liveRun {
		t.Fatalf("item-excl decision = %+v, want hold/%s deferred by %s", exclDec, ReasonExclusiveBusy, liveRun)
	}
}
