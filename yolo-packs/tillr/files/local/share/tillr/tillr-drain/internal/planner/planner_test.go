package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPriorConflictDesignEndedOnTrunk(t *testing.T) {
	t.Parallel()
	const itemID = "item-a"
	const objectorRun = "run-item-a-a1-n1"
	const designRun = "run-item-a-a2-n1"
	conflict := &item.Conflict{ItemID: itemID, RunID: objectorRun}

	for _, tc := range []struct {
		name     string
		returned *ReturnedEnding
		history  runHistory
		latest   string
		want     bool
	}{
		{
			name:     "current returned ending",
			returned: &ReturnedEnding{RunID: designRun, Cause: runhistory.RefusalNoOp, Detail: "OBSTACLE: trunk\nRESULT: blocked"},
			latest:   designRun,
			want:     true,
		},
		{
			name: "recorded refusal ending after cleared hold",
			history: runHistory{Endings: map[string]RefusalPayload{
				designRun: {Step: runhistory.RefusalNoOp, Detail: "OBSTACLE: trunk\nRESULT: blocked"},
			}},
			latest: designRun,
			want:   true,
		},
		{
			name: "recorded obstacle ending after retry",
			history: runHistory{ObstacleEndings: map[string]obstacles.Hold{
				designRun: {Kind: "trunk"},
			}},
			latest: designRun,
			want:   true,
		},
		{
			name: "unrelated no-op detail",
			history: runHistory{Endings: map[string]RefusalPayload{
				designRun: {Step: runhistory.RefusalNoOp, Detail: "RESULT: no_change"},
			}},
			latest: designRun,
		},
		{
			name:   "original objector ending",
			latest: objectorRun,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Planner{Latest: map[string]string{itemID: tc.latest}, History: tc.history}
			if got := priorConflictDesignEndedOnTrunk(p, itemID, conflict, tc.returned); got != tc.want {
				t.Fatalf("priorConflictDesignEndedOnTrunk = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadPriorRunsStopsPreClearInfrastructureHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	_ = event.Register("drain.retry", drainmodel.Utility)
	for _, tc := range []struct {
		name string
		kind string
	}{
		{name: "item fault cleared", kind: runhistory.ItemFaultClearedKind},
		{name: "manual retry", kind: "drain.retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storePath := filepath.Join(t.TempDir(), "tillr.db")
			st, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			itemID := "item-clear-" + tc.kind
			oldRun := "run-old-" + tc.kind
			newRun := "run-new-" + tc.kind
			now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,seat,updated_at) VALUES(?,?,'in-queue','build',?)`, itemID, itemID, now.UnixMilli()); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,backend,seat,lane_id,state,exit_code,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?, 'pi','build','lane-1','exited',77,1,2,'[]',1)`, oldRun, itemID); err != nil {
					return err
				}
				payload, _ := json.Marshal(map[string]any{"item_id": itemID, "run_id": oldRun, "reason": "command-fault", "supersedes_run_id": oldRun})
				id := itemID
				if _, err := tx.Append(event.Event{Kind: tc.kind, ObjectType: "item", ObjectID: &id, Payload: payload, At: now}); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,backend,seat,lane_id,state,exit_code,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?, 'pi','build','lane-1','exited',77,3,4,'[]',3)`, newRun, itemID); err != nil {
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			if err := st.ReadTx(ctx, func(r *store.Reader) error {
				priors, err := ReadPriorRuns(r)
				if err != nil {
					return err
				}
				runs := priors[itemID]
				if len(runs) != 1 || runs[0].RunID != newRun {
					return drainmodel.Internalf("priors after reset = %+v, want only %s", runs, newRun)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPassValidationAndPlansItem(t *testing.T) {
	t.Parallel()

	p := Pass{}
	at, err := p.At()
	if err != nil {
		t.Fatalf("empty Now At(): %v", err)
	}
	if !at.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("empty Now At() = %v, want epoch", at)
	}

	p.Now = "2026-12-05T12:00:00Z"
	if err := p.Check(); err != nil {
		t.Fatalf("valid Pass.Check(): %v", err)
	}

	neg := -1
	p.MaxDispatches = &neg
	if err := p.Check(); err == nil {
		t.Fatal("expected error for negative MaxDispatches")
	}

	p = Pass{Now: "not-a-timestamp"}
	if err := p.Check(); err == nil {
		t.Fatal("expected error for invalid Now timestamp")
	}

	if (Pass{}).ExpressBounded() {
		t.Fatal("zero Pass should not be ExpressBounded")
	}
	if !(Pass{ExpressLimitSet: true}).ExpressBounded() {
		t.Fatal("Pass with ExpressLimitSet=true should be ExpressBounded")
	}
	if !(Pass{ExpressLimit: 2}).ExpressBounded() {
		t.Fatal("Pass with ExpressLimit=2 should be ExpressBounded")
	}

	p = Pass{ExamineItem: "item-a"}
	if !p.PlansItem("item-a", nil) || p.PlansItem("item-b", nil) {
		t.Fatalf("PlansItem with ExamineItem=item-a failed")
	}
	p = Pass{ExamineItems: map[string]bool{"item-b": true}}
	if p.PlansItem("item-a", nil) || !p.PlansItem("item-b", nil) {
		t.Fatalf("PlansItem with ExamineItems={item-b} failed")
	}
}

func TestDecisionHelpers(t *testing.T) {
	t.Parallel()

	d := Decision{
		ItemID:     "item-a",
		RunRequest: &run.Request{RunID: "run-1", Backend: "pi"},
		Parallel: []Decision{
			{ItemID: "item-a", RunRequest: &run.Request{RunID: "run-2", Backend: "pi"}},
		},
	}
	nodes := ParallelNodes(d)
	if len(nodes) != 2 || nodes[0].Parallel != nil || nodes[0].RunRequest.RunID != "run-1" || nodes[1].RunRequest.RunID != "run-2" {
		t.Fatalf("ParallelNodes = %+v", nodes)
	}

	if QuotaSingleRun(d) {
		t.Fatal("expected QuotaSingleRun=false when Parallel is non-empty")
	}
	d.Parallel = nil
	if !QuotaSingleRun(d) {
		t.Fatal("expected QuotaSingleRun=true for single-worker request")
	}
	if got := d.WorkflowRef(); got != flowgraph.SingleWorkerWorkflow {
		t.Fatalf("WorkflowRef() = %q, want %q", got, flowgraph.SingleWorkerWorkflow)
	}
	d.Workflow = &flowgraph.Workflow{Name: "custom", Version: 3}
	if got := d.WorkflowRef(); got != "custom@v3" {
		t.Fatalf("WorkflowRef() = %q, want custom@v3", got)
	}
	d.SelectedWorkflow = "selected@v2"
	if got := d.WorkflowRef(); got != "selected@v2" {
		t.Fatalf("WorkflowRef() = %q, want selected@v2", got)
	}
}

func TestBuildStampAndHolds(t *testing.T) {
	t.Parallel()

	var empty BuildStamp
	if empty.Named() {
		t.Fatal("empty BuildStamp should not be Named")
	}
	if len(empty.MissingMetadata()) != 1 || empty.MissingMetadata()[0] != "executable" {
		t.Fatalf("MissingMetadata() = %v", empty.MissingMetadata())
	}

	b := BuildStamp{Revision: "abcdef1234567890", Digest: "deadbeef", Executable: "/bin/tillr"}
	if !b.Named() {
		t.Fatal("BuildStamp with Revision should be Named")
	}
	if len(b.MissingMetadata()) != 0 {
		t.Fatalf("unexpected MissingMetadata: %v", b.MissingMetadata())
	}
	h1, err := b.Hash()
	if err != nil || h1 == "" {
		t.Fatalf("Hash() = (%q, %v)", h1, err)
	}
	b.Executable = "/other/tillr"
	h2, err := b.Hash()
	if err != nil || h1 != h2 {
		t.Fatalf("Hash() should ignore Executable: %q vs %q (%v)", h1, h2, err)
	}

	dir := t.TempDir()
	tmpl := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(tmpl, []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	hash1, err := RepairTemplateHash(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	hold := RepairHold{Inputs: runhistory.RunInputs{ItemBlock: "x"}, Template: tmpl, TemplateHash: hash1}
	same, err := hold.Unchanged(&runhistory.RunInputs{ItemBlock: "x"}, &tmpl)
	if err != nil || !same {
		t.Fatalf("Unchanged = (%v, %v), want (true, nil)", same, err)
	}
	if err := os.WriteFile(tmpl, []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}
	same, err = hold.Unchanged(&runhistory.RunInputs{ItemBlock: "x"}, &tmpl)
	if err != nil || same {
		t.Fatalf("Unchanged after template edit = (%v, %v), want (false, nil)", same, err)
	}

	stall := GateStallHold{GatesInFlight: 3}
	if !stall.CanRetry(1) {
		t.Fatal("expected GateStallHold.CanRetry(1) = true")
	}
}

func TestReadPendingAndFoldPendingHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	work := PendingWork{
		Decision: Decision{
			ItemID:     "item-1",
			LaneID:     "lane-1",
			Seat:       "build",
			Attempt:    1,
			RunRequest: &run.Request{RunID: "run-1", ItemID: "item-1", LaneID: "lane-1", Backend: "pi"},
		},
		BaseSHA: "base-sha-1",
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, "run-1", work, now); err != nil {
			return err
		}
		cand := judgesettle.Candidate{ItemID: "item-1", RunID: "run-1", LaneID: "lane-1", BaseSHA: "base-sha-1", HeadSHA: "head-sha-1"}
		stall := GateStallHold{Candidate: cand, HeadTree: "tree-1", GatesInFlight: 2}
		if err := runhistory.AppendEffect(tx, gatespans.GateStallHeldKind, "run-1", stall, now.Add(time.Second)); err != nil {
			return err
		}
		verdict := map[string]any{
			"result": "stalled",
			"checks": []gatespans.StallObservation{{CheckID: "go-test", Result: "stalled"}},
		}
		return runhistory.AppendEffectOn(tx, storelog.GateVerdictKind, "run", "run-1", verdict, now.Add(2*time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	var works map[string]*PendingWork
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		works, rerr = ReadPending(r)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	got := works["item-1"]
	if got == nil {
		t.Fatal("ReadPending missing item-1")
	}
	if got.GateStall == nil || len(got.GateStall.SecondObservations) != 1 || got.GateStall.SecondObservations[0].CheckID != "go-test" {
		t.Fatalf("unexpected GateStall after fold: %+v", got.GateStall)
	}
	if got.Candidate == nil || got.Candidate.Seat != "build" || got.Candidate.Request == nil || got.Candidate.Request.RunID != "run-1" {
		t.Fatalf("Candidate bindings not populated: %+v", got.Candidate)
	}

	// Verify FoldPendingHistory handles CandidateGatedKind and CandidateRegateKind directly.
	payload, _ := json.Marshal(judgesettle.Candidate{ItemID: "item-1", RunID: "run-1", HeadSHA: "head-sha-1"})
	state := NewPendingHistoryState()
	state.Works["item-1"] = got
	state.ByRun["run-1"] = got
	runID := "run-1"
	if err := FoldPendingHistory(nil, 0, state, []event.Event{
		{Kind: CandidateGatedKind, ObjectType: "run", ObjectID: &runID, Payload: payload, At: now.Add(3 * time.Second)},
		{Kind: runhistory.ExaminationDoneKind, ObjectType: "run", ObjectID: &runID, Payload: []byte(`{}`), At: now.Add(4 * time.Second)},
		{Kind: storelog.CandidateRegateKind, ObjectType: "run", ObjectID: &runID, Payload: []byte(`{}`), At: now.Add(5 * time.Second)},
	}); err != nil {
		t.Fatal(err)
	}
	if got.Done || got.Gated || got.GateStall != nil {
		t.Fatalf("CandidateRegateKind should clear Done/Gated/GateStall, got %+v", got)
	}

	// Verify custom classifier hook on FoldPendingHistoryWithMeta.
	state2 := NewPendingHistoryState()
	verdictPayload, _ := json.Marshal(map[string]any{
		"result": "custom-stalled",
		"checks": []gatespans.StallObservation{{CheckID: "chk-1", Result: "custom-stalled"}},
	})
	dispatchPayload, _ := json.Marshal(work)
	stallPayload, _ := json.Marshal(GateStallHold{Candidate: judgesettle.Candidate{ItemID: "item-1", RunID: "run-1"}, HeadTree: "t1"})
	err = FoldPendingHistoryWithMeta(nil, 0, state2, []event.Event{
		{Kind: runhistory.DispatchStartedKind, ObjectType: "run", ObjectID: &runID, Payload: dispatchPayload, At: now, Seq: 1},
		{Kind: gatespans.GateStallHeldKind, ObjectType: "run", ObjectID: &runID, Payload: stallPayload, At: now, Seq: 2},
		{Kind: storelog.GateVerdictKind, ObjectType: "run", ObjectID: &runID, Payload: verdictPayload, At: now, Seq: 3},
	}, &PendingFoldMeta{
		Classify: func(obs checkresult.Observation) checkresult.Result {
			if obs.Word == "custom-stalled" {
				return checkresult.Result{Outcome: checkresult.Unknown, Detail: checkresult.DetailStalled}
			}
			return checkresult.Classify(obs)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(state2.Works["item-1"].GateStall.SecondObservations) != 1 {
		t.Fatalf("custom classifier did not record second observation")
	}
}

func TestPlanDispatchesReadyItemAndRespectsLaneCapacity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var empty []record.Envelope
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		empty, rerr = Plan(r, Pass{Now: "2026-12-07T00:00:00Z"}, nil, nil)
		return rerr
	}); err != nil {
		t.Fatalf("Plan on empty store: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("Plan on empty store = %d envelopes, want 0", len(empty))
	}

	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
		for _, id := range []string{"item-a", "item-b"} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, updated_at) VALUES (?, ?, 'in-queue', 'build', 1)`, id, id); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", id, map[string]any{"item_id": id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES ('lane-1', 'free')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root: dir,
		Backends: map[string]policyPkg.Backend{
			"pi": {Adapter: "bin/pi"},
		},
		Seats: map[string]string{"build": "pi"},
	}
	var envs []record.Envelope
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		envs, rerr = Plan(r, Pass{Now: "2026-12-07T00:00:00Z"}, pol, nil)
		return rerr
	}); err != nil {
		t.Fatalf("Plan with 2 items and 1 lane: %v", err)
	}
	if len(envs) != 2 {
		t.Fatalf("len(envs) = %d, want 2", len(envs))
	}
	var decisions []Decision
	for _, env := range envs {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		decisions = append(decisions, d)
	}
	if decisions[0].ItemID != "item-a" || decisions[0].Action != drainmodel.ActionDispatch || decisions[0].LaneID != "lane-1" {
		t.Fatalf("decisions[0] = %+v, want dispatch item-a on lane-1", decisions[0])
	}
	if decisions[1].ItemID != "item-b" || decisions[1].Action != drainmodel.ActionHold || decisions[1].Reason != drainmodel.ReasonAgentLimit {
		t.Fatalf("decisions[1] = %+v, want hold item-b with %s", decisions[1], drainmodel.ReasonAgentLimit)
	}

	zero := 0
	var capped []record.Envelope
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		capped, rerr = Plan(r, Pass{Now: "2026-12-07T00:00:00Z", MaxDispatches: &zero}, pol, nil)
		return rerr
	}); err != nil {
		t.Fatalf("Plan with MaxDispatches=0: %v", err)
	}
	for i, env := range capped {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		if d.Action != drainmodel.ActionHold || d.Reason != drainmodel.ReasonNoLane {
			t.Fatalf("capped[%d] = %+v, want hold with %s", i, d, drainmodel.ReasonNoLane)
		}
	}
}

func TestPlanDispatchesOrdinaryAndExpressWithFullProofPending(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pol := &policyPkg.Policy{
		Root:     dir,
		Backends: map[string]policyPkg.Backend{"pi": {Adapter: "./pi"}},
		Seats:    map[string]string{"build": "pi"},
	}
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	const fixerID = "fixer-main-abc123"
	items := []struct {
		id      string
		rank    string
		express int
	}{
		{"item-ordinary", "r-00010", 0},
		{"item-express", "r-00020", 1},
		{fixerID, "r-00030", 0},
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range items {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, ?, 1)`, row.id, row.id, row.rank, row.express); err != nil {
				return err
			}
			if err := runhistory.AppendEffectOn(tx, item.AddKind, "item", row.id, map[string]any{"item_id": row.id, "state": "in-queue"}, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	lanes := []string{"lane-1", "lane-2"}
	pass := Pass{Now: now.Format(time.RFC3339Nano), FullProofPending: true, ItemWorktrees: true, AvailableLanes: &lanes, ExpressLimit: 1}
	var decisions []Decision
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := Plan(r, pass, pol, nil)
		if err != nil {
			return err
		}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions = append(decisions, d)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(decisions) != len(items) {
		t.Fatalf("got %d decisions, want %d", len(decisions), len(items))
	}
	if decisions[0].ItemID != fixerID {
		t.Errorf("first decision is for %s, want trunk fixer %s", decisions[0].ItemID, fixerID)
	}
	for _, d := range decisions {
		if d.Action != drainmodel.ActionDispatch {
			t.Errorf("%s: got %s (%s), want dispatch with full proof pending", d.ItemID, d.Action, d.Reason)
		}
	}
}
