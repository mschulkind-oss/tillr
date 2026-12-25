package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func setItemExpress(t *testing.T, f refusalLoopFixture, id string, express bool) {
	t.Helper()
	val := 0
	if express {
		val = 1
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET express=? WHERE item_id=?`, val, id)
		return err
	})
}

func planDecisionByItem(t *testing.T, f refusalLoopFixture, tick Pass, policy *Policy) map[string]Decision {
	t.Helper()
	var out map[string]Decision
	fixtureRead(t, f, func(r *store.Reader) error {
		envs, err := Plan(r, tick, policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		out = make(map[string]Decision, len(envs))
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			out[d.ItemID] = d
		}
		return nil
	})
	return out
}

func TestOrdinaryStartBlockedWhenParallelAgentsFillLimitEvenWithFreeLane(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-exp")
	at := l.cfg.Now().UTC()
	setItemExpress(t, f, "item-exp", true)

	// Lease lane-1 to a 2-agent read-only parallel group for item-a.
	// lane-2 is completely free, and the running-agent limit is 2.
	w := &Workflow{
		Name:    "scouts",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "scout1", Kind: "agent", Seat: "scout", Access: "read_only"},
			{ID: "scout2", Kind: "agent", Seat: "scout", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{
			{From: "scout1", To: "build"},
			{From: "scout2", To: "build"},
		},
	}
	req1 := &run.Request{RunID: "run-item-a-a1-n1", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", NodeID: "scout1", ReadOnlyGroup: "run-item-a-a1-n1"}
	req2 := &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", NodeID: "scout2", ReadOnlyGroup: "run-item-a-a1-n1"}
	d1 := Decision{ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 0, RunRequest: req1,
		Parallel: []Decision{{ItemID: "item-a", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 1, RunRequest: req2}}}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *req1, "lane-1", at); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *req2, "lane-1", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req1.RunID, &pendingWork{Decision: d1}, at)
	})

	lanes := []string{"lane-1", "lane-2"}
	got := planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-b"].Action != ActionHold || got["item-b"].Reason != ReasonAgentLimit || got["item-b"].DeferredBy != "run-item-a-a1-n1, run-item-a-a1-n2" {
		t.Fatalf("item-b = %+v, want hold/%s deferred by both running scouts", got["item-b"], ReasonAgentLimit)
	}
	if got["item-exp"].Action != ActionDispatch || got["item-exp"].LaneID != "lane-2" {
		t.Fatalf("item-exp = %+v, want express dispatch on free staged lane-2", got["item-exp"])
	}

	// Why must report agent-limit and name both running agent runs as mover.
	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		var found bool
		for _, row := range answer.Rows {
			if row.ItemID != "item-b" {
				continue
			}
			found = true
			if row.Reason != ReasonAgentLimit || row.Position != "queued" || row.Class != "waits on work" || row.Where != "queue" {
				t.Fatalf("why item-b = %+v, want queued/%s waits on work in queue", row, ReasonAgentLimit)
			}
			wantMover := "drain; run-item-a-a1-n1, run-item-a-a1-n2"
			if row.Mover != wantMover || len(row.WaitingOn) != 2 || row.WaitingOn[0] != "run-item-a-a1-n1" || row.WaitingOn[1] != "run-item-a-a1-n2" {
				t.Fatalf("why item-b mover=%q waiting_on=%v, want %q", row.Mover, row.WaitingOn, wantMover)
			}
		}
		if !found {
			t.Fatal("why did not return a row for item-b")
		}
		return nil
	})

	// Settle one of item-a's parallel scouts: now only 1 ordinary agent is active (< limit 2).
	// Close item-exp and verify item-b can now start on lane-2.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE read_only_runs SET settled=1 WHERE run_id=?`, req2.RunID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-exp'`)
		return err
	})
	got = planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-b"].Action != ActionDispatch || got["item-b"].LaneID != "lane-2" {
		t.Fatalf("item-b after 1 scout settled = %+v, want dispatch on lane-2", got["item-b"])
	}
}

type serialCountingSteps struct {
	*workflowSteps
	onRun func(context.Context, run.Request) (run.Record, string, error)
}

func (s *serialCountingSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	return s.onRun(ctx, req)
}

func TestParallelReadOnlyAgentsRespectRunningAgentLimitOneByOne(t *testing.T) {
	f, l, serial := workflowLoopFixtureWithLanes(t, 1, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id!='item-a'`)
		return err
	})
	raw := `{"name":"scout-then-build","version":1,"max_parallel":4,"stages":[` +
		`{"id":"scout1","kind":"agent","seat":"scout","access":"read_only"},` +
		`{"id":"scout2","kind":"agent","seat":"scout","access":"read_only"},` +
		`{"id":"scout3","kind":"agent","seat":"scout","access":"read_only"},` +
		`{"id":"build","kind":"agent","seat":"build","access":"write"}],` +
		`"edges":[{"from_node":"scout1","to_node":"build"},{"from_node":"scout2","to_node":"build"},{"from_node":"scout3","to_node":"build"}]}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), raw)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "serial parallel limit fixture")
	serial.firstHead = runGit(t, f.root, "rev-parse", "HEAD")

	var mu sync.Mutex
	inFlight := 0
	maxInFlight := 0
	var runOrder []string
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &serialCountingSteps{
		workflowSteps: serial,
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			if req.LaneID != "lane-1" {
				return run.Record{}, "", os.ErrInvalid
			}
			mu.Lock()
			inFlight++
			if inFlight > maxInFlight {
				maxInFlight = inFlight
			}
			runOrder = append(runOrder, req.NodeID)
			mu.Unlock()
			defer func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
			if req.NodeID == "build" {
				return (&parallelSteps{workflowSteps: serial}).writeRun(ctx, req)
			}
			dir := run.DurableDir(filepath.Join(f.laneRoot, req.LaneID), req.RunID)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return run.Record{}, "", err
			}
			report := "Scout done.\nRESULT: done\n"
			path := filepath.Join(dir, "report.md")
			if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
				return run.Record{}, "", err
			}
			code := 0
			rec := run.Record{
				RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
				State: run.StateExited, ExitCode: &code,
				StartedAt: "2026-11-25T12:00:00Z", FinishedAt: "2026-11-25T12:00:00Z",
				ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}},
			}
			st, err := store.Open(ctx, f.storePath, true)
			if err != nil {
				return rec, report, err
			}
			defer st.Close()
			err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			return rec, report, err
		},
	}

	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if maxInFlight != 1 {
		t.Fatalf("max concurrent agents = %d, want 1 under --lanes 1 (order=%v)", maxInFlight, runOrder)
	}
	if len(runOrder) != 4 || runOrder[3] != "build" {
		t.Fatalf("runOrder = %v, want 3 scouts one by one then build", runOrder)
	}
	if _, err := os.Stat(filepath.Join(f.laneRoot, "lane-2")); !os.IsNotExist(err) {
		t.Fatalf("lane-2 directory must not be created when only lane-1 was staged (err=%v)", err)
	}
}

func TestScaledDownDrainingAgentBlocksOrdinaryStartOnFreeLaneButAllowsExpress(t *testing.T) {
	f, l := passFixture(t, "item-draining", "item-ord", "item-exp")
	at := l.cfg.Now().UTC()
	setItemExpress(t, f, "item-exp", true)

	// lane-2 (outside AvailableLanes = ["lane-1"]) still holds a live ordinary agent.
	req := &run.Request{RunID: "run-item-draining-a1", ItemID: "item-draining", LaneID: "lane-2", Backend: "fixture"}
	d := Decision{ItemID: "item-draining", LaneID: "lane-2", Action: ActionDispatch, Attempt: 1, RunRequest: req}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *req, "lane-2", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: d}, at)
	})

	lanes := []string{"lane-1"}
	got := planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-ord"].Action != ActionHold || got["item-ord"].Reason != ReasonAgentLimit || got["item-ord"].DeferredBy != "run-item-draining-a1" {
		t.Fatalf("item-ord = %+v, want hold/%s deferred by run-item-draining-a1 while draining lane-2 fills limit 1", got["item-ord"], ReasonAgentLimit)
	}
	if got["item-exp"].Action != ActionDispatch || got["item-exp"].LaneID != "lane-1" {
		t.Fatalf("item-exp = %+v, want express dispatch on free staged lane-1", got["item-exp"])
	}

	// Release lane-2 and close item-exp: item-ord can now start on lane-1.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='free', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id='lane-2'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-exp'`)
		return err
	})
	got = planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-ord"].Action != ActionDispatch || got["item-ord"].LaneID != "lane-1" {
		t.Fatalf("item-ord after draining release = %+v, want dispatch on lane-1", got["item-ord"])
	}
}

func TestCommandNodeDoesNotCountAgainstRunningAgentLimitAndNeverInventsLane(t *testing.T) {
	f, l := passFixture(t, "item-cmd", "item-draining", "item-ord")
	at := l.cfg.Now().UTC()

	cmdWorkflow := &Workflow{
		Name:    "cmd",
		Version: 1,
		Stages:  []WorkflowStage{{ID: "check", Kind: "command", Access: "read_only", Command: []string{"true"}}},
	}
	cmdReq := &run.Request{RunID: "run-item-cmd-a1-n1", ItemID: "item-cmd", LaneID: "lane-1", Backend: "command", NodeID: "check"}
	cmdDec := Decision{ItemID: "item-cmd", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: cmdWorkflow, NodeIndex: 0, RunRequest: cmdReq}

	drainReq := &run.Request{RunID: "run-item-draining-a1", ItemID: "item-draining", LaneID: "lane-3", Backend: "fixture"}
	drainDec := Decision{ItemID: "item-draining", LaneID: "lane-3", Action: ActionDispatch, Attempt: 1, RunRequest: drainReq}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *cmdReq, "lane-1", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, cmdReq.RunID, &pendingWork{Decision: cmdDec}, at); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *drainReq, "lane-3", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, drainReq.RunID, &pendingWork{Decision: drainDec}, at)
	})

	// With limit 2 (lane-1, lane-2): lane-1 is a command node (0 agents), lane-3 is 1 ordinary agent.
	// 1 < 2 and lane-2 is free -> item-ord starts on lane-2.
	twoLanes := []string{"lane-1", "lane-2"}
	got := planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &twoLanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-ord"].Action != ActionDispatch || got["item-ord"].LaneID != "lane-2" {
		t.Fatalf("item-ord with command on lane-1 and agent on lane-3 = %+v, want dispatch on lane-2", got["item-ord"])
	}

	// Free lane-3 so 0 ordinary agents are running, and offer only lane-1 (occupied by command node).
	// Even though 0 < 1, no staged lane worktree is free -> item-ord must hold (never invent lane-2).
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='free', retention_state='free', run_id=NULL, leased_until=NULL WHERE lane_id='lane-3'`)
		return err
	})
	oneLane := []string{"lane-1"}
	got = planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &oneLane, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-ord"].Action != ActionHold || got["item-ord"].Reason != ReasonNoLane || got["item-ord"].LaneID != "" {
		t.Fatalf("item-ord with no free staged worktree = %+v, want hold/%s with no invented lane", got["item-ord"], ReasonNoLane)
	}
}

func TestContinuingWorkflowKeepsSlotAcrossSettleAndReadyPasses(t *testing.T) {
	// item-a is ahead of item-w in queue order.
	f, l := passFixture(t, "item-a", "item-w", "item-draining")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture"}

	w := &Workflow{
		Name:    "two-step",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "plan", To: "build"}},
	}
	planReq := &run.Request{RunID: "run-item-w-a1-n1", ItemID: "item-w", LaneID: "lane-1", Backend: "fixture", NodeID: "plan"}
	planDec := Decision{ItemID: "item-w", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 0, Seat: "plan", RunRequest: planReq}

	drainReq := &run.Request{RunID: "run-item-draining-a1", ItemID: "item-draining", LaneID: "lane-3", Backend: "fixture"}
	drainDec := Decision{ItemID: "item-draining", LaneID: "lane-3", Action: ActionDispatch, Attempt: 1, RunRequest: drainReq}

	code := 0
	planRec := run.Record{
		RunID: planReq.RunID, ItemID: "item-w", LaneID: "lane-1", Backend: "fixture",
		State: run.StateExited, ExitCode: &code,
		StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
	}

	// Pass 1 (settle pass): lane-3 has 1 live agent, item-w's plan node just finished
	// (terminal record recorded, lane-1 lease released), work.Ready is still false.
	// Limit is 2 (lane-1, lane-2), lane-2 is free. item-a must NOT steal item-w's slot.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *drainReq, "lane-3", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, drainReq.RunID, &pendingWork{Decision: drainDec}, at); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *planReq, "lane-1", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, planReq.RunID, &pendingWork{Decision: planDec}, at); err != nil {
			return err
		}
		return applyTerminal(tx, planRec)
	})

	lanes := []string{"lane-1", "lane-2"}
	got := planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-a"].Action != ActionHold || got["item-a"].Reason != ReasonAgentLimit || got["item-a"].DeferredBy != "run-item-draining-a1, run-item-w-a1-n1" {
		t.Fatalf("settle pass: item-a = %+v, want hold/%s so continuing item-w keeps its slot", got["item-a"], ReasonAgentLimit)
	}
	if got["item-w"].Action != ActionSettle {
		t.Fatalf("settle pass: item-w = %+v, want settle", got["item-w"])
	}

	// Pass 2 (ready pass): nodeAdvancedKind advances item-w to build (work.Ready=true,
	// lane-1 still unleased). item-a must STILL hold and item-w must dispatch build on lane-1.
	buildReq := &run.Request{RunID: "run-item-w-a1-n2", ItemID: "item-w", LaneID: "lane-1", Backend: "fixture", NodeID: "build"}
	buildDec := Decision{ItemID: "item-w", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: buildReq}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, buildReq.RunID, &pendingWork{Decision: buildDec, Ready: true, ParentRunID: planReq.RunID}, at)
	})
	got = planDecisionByItem(t, f, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy)
	if got["item-a"].Action != ActionHold || got["item-a"].Reason != ReasonAgentLimit || got["item-a"].DeferredBy != "run-item-draining-a1, run-item-w-a1-n2" {
		t.Fatalf("ready pass: item-a = %+v, want hold/%s while item-w advances to build", got["item-a"], ReasonAgentLimit)
	}
	if got["item-w"].Action != ActionDispatch || got["item-w"].LaneID != "lane-1" {
		t.Fatalf("ready pass: item-w = %+v, want dispatch build on lane-1", got["item-w"])
	}
}

func TestAgentJudgeHeldByRunningAgentLimitNamesRunningRuns(t *testing.T) {
	f, l := passFixture(t, "item-cand", "item-active")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"review": "fixture"}

	candReq := &run.Request{RunID: "run-item-cand-a1", ItemID: "item-cand", LaneID: "lane-1", Backend: "fixture"}
	candDec := Decision{ItemID: "item-cand", LaneID: "lane-1", Action: ActionDispatch, Attempt: 1, RunRequest: candReq}
	cand := &Candidate{ItemID: "item-cand", LaneID: "lane-1", RunID: candReq.RunID, HeadSHA: "deadbeef"}

	activeReq := &run.Request{RunID: "run-item-active-a1", ItemID: "item-active", LaneID: "lane-2", Backend: "fixture"}
	activeDec := Decision{ItemID: "item-active", LaneID: "lane-2", Action: ActionDispatch, Attempt: 1, RunRequest: activeReq}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET judge_mode='agent' WHERE item_id='item-cand'`); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, candReq.RunID, &pendingWork{Decision: candDec, Candidate: cand}, at); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *activeReq, "lane-2", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, activeReq.RunID, &pendingWork{Decision: activeDec}, at)
	})

	// Judges have a dedicated slot, so an ordinary worker at the limit cannot block one.
	lanes := []string{"lane-1"}
	tick := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}
	if got := planDecisionByItem(t, f, tick, l.cfg.Policy)["item-cand"]; got.Action != ActionJudge {
		t.Fatalf("item-cand = %+v, want judge despite the ordinary agent limit", got)
	}

	// The same live claim now identifies an evaluator occupying the judge slot.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, judgeRequestKind, activeReq.RunID, map[string]any{
			"item_id": activeReq.ItemID,
			"request": activeReq,
		}, at)
	})
	got := planDecisionByItem(t, f, tick, l.cfg.Policy)
	if got["item-cand"].Action != ActionHold || got["item-cand"].Reason != ReasonAgentLimit || got["item-cand"].DeferredBy != "run-item-active-a1" {
		t.Fatalf("item-cand = %+v, want hold/%s deferred by run-item-active-a1", got["item-cand"], ReasonAgentLimit)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, Build: l.plannerBuild()}, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		for _, row := range answer.Rows {
			if row.ItemID != "item-cand" {
				continue
			}
			if row.Reason != ReasonAgentLimit || row.Mover != "drain; run-item-active-a1" || len(row.WaitingOn) != 1 || row.WaitingOn[0] != "run-item-active-a1" {
				t.Fatalf("why item-cand = %+v, want %s with mover 'drain; run-item-active-a1'", row, ReasonAgentLimit)
			}
			return nil
		}
		t.Fatal("why did not return a row for item-cand")
		return nil
	})
}

func TestFinishedCandidatesInGateDoNotConsumeRunningAgentLimit(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d")
	at := l.cfg.Now().UTC()

	setupCandidate := func(tx *store.Tx, itemID, runID string, examining bool) error {
		req := &run.Request{RunID: runID, ItemID: itemID, LaneID: itemID, Backend: "fixture"}
		dec := Decision{ItemID: itemID, LaneID: itemID, Action: ActionDispatch, Attempt: 1, RunRequest: req}
		cand := &Candidate{ItemID: itemID, LaneID: itemID, RunID: runID, HeadSHA: "deadbeef"}
		pw := &pendingWork{Decision: dec}
		if err := appendEffect(tx, dispatchStartedKind, runID, pw, at); err != nil {
			return err
		}
		code := 0
		if err := applyTerminal(tx, run.Record{
			RunID: runID, ItemID: itemID, LaneID: itemID, Backend: "fixture",
			State: run.StateExited, ExitCode: &code,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateReadyKind, runID, cand, at); err != nil {
			return err
		}
		if examining {
			owner, err := currentLoopOwner()
			if err != nil {
				return err
			}
			if err := appendEffect(tx, examinationClaimedKind, runID, owner, at); err != nil {
				return err
			}
			if err := appendEffect(tx, examinationOwnerKind, runID, owner, at); err != nil {
				return err
			}
		}
		_, err := tx.Exec(
			`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES(?,?,?,NULL)
			 ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state,run_id=excluded.run_id,leased_until=NULL`,
			itemID, run.LaneStateLeased, runID,
		)
		return err
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		// item-a is waiting for its gate; item-b is running in its gate.
		if err := setupCandidate(tx, "item-a", "run-item-a-a1", false); err != nil {
			return err
		}
		if err := setupCandidate(tx, "item-b", "run-item-b-a1", true); err != nil {
			return err
		}
		// item-d has one live ordinary worker running, leaving 1 of 2 slots open.
		reqD := &run.Request{RunID: "run-item-d-a1", ItemID: "item-d", LaneID: "item-d", Backend: "fixture"}
		decD := Decision{ItemID: "item-d", LaneID: "item-d", Action: ActionDispatch, Attempt: 1, RunRequest: reqD}
		if _, err := run.ClaimLease(context.Background(), tx, *reqD, "item-d", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, reqD.RunID, &pendingWork{Decision: decD}, at)
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at, works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 1 || active["run-item-d-a1"] != "item-d" {
			t.Fatalf("collectActiveOrdinaryAgents = %v, want only run-item-d-a1", active)
		}
		return nil
	})

	lanes := []string{"lane-1", "lane-2"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-c"].Action != ActionDispatch || got["item-c"].LaneID != "item-c" {
		t.Fatalf("item-c = %+v, want dispatch on item-c (finished candidates in gates must not consume running-agent slots)", got["item-c"])
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, pass, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		for _, row := range answer.Rows {
			if row.Reason == ReasonAgentLimit {
				t.Fatalf("why row %s reported %s while running ordinary agents < limit: %+v", row.ItemID, ReasonAgentLimit, row)
			}
		}
		return nil
	})
}

func TestCandidateReturnedByGateTakesPlaceInCountWhenBuilderResumes(t *testing.T) {
	stubLiveRuns(t, "run-item-a-a1")
	f, l := passFixture(t, "item-a", "item-b")
	at := l.cfg.Now().UTC()

	reqA := &run.Request{RunID: "run-item-a-a1", ItemID: "item-a", LaneID: "item-a", Backend: "fixture"}
	decA := Decision{ItemID: "item-a", LaneID: "item-a", Action: ActionDispatch, Attempt: 1, RunRequest: reqA}
	candA := &Candidate{ItemID: "item-a", LaneID: "item-a", RunID: reqA.RunID, HeadSHA: "deadbeef"}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, dispatchStartedKind, reqA.RunID, &pendingWork{Decision: decA}, at); err != nil {
			return err
		}
		code := 0
		if err := applyTerminal(tx, run.Record{
			RunID: reqA.RunID, ItemID: "item-a", LaneID: "item-a", Backend: "fixture",
			State: run.StateExited, ExitCode: &code,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateReadyKind, reqA.RunID, candA, at); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES(?,?,?,NULL)
			 ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state,run_id=excluded.run_id,leased_until=NULL`,
			"item-a", run.LaneStateLeased, reqA.RunID,
		)
		return err
	})

	lanes := []string{"lane-1"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-b"].Action != ActionDispatch || got["item-b"].LaneID != "item-b" {
		t.Fatalf("item-b while item-a awaits gate = %+v, want dispatch on item-b", got["item-b"])
	}

	// Gate returns item-a to its builder and the builder's next run starts (resumed segment).
	resumeAt := at.Add(time.Minute)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, run.ResumeKind, reqA.RunID, map[string]any{
			"run_id":     reqA.RunID,
			"item_id":    "item-a",
			"lane_id":    "item-a",
			"backend":    "fixture",
			"session_id": "11111111-1111-1111-1111-111111111111",
			"resumed_at": resumeAt.Format(time.RFC3339),
		}, resumeAt); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *reqA, "item-a", resumeAt); err != nil {
			return err
		}
		// The resume's claim also writes the run row back to running (claimLaneWithExec), so the
		// terminal row the first segment left behind no longer hides the run's berth.
		_, err := tx.Exec(`UPDATE runs SET state = ?, exit_code = NULL, end_cause = NULL, finished_at = 0 WHERE run_id = ?`, run.StateRunning, reqA.RunID)
		return err
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, resumeAt, works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 1 || active[reqA.RunID] != "item-a" {
			t.Fatalf("collectActiveOrdinaryAgents after builder resume = %v, want %s on item-a", active, reqA.RunID)
		}
		return nil
	})

	pass2 := Pass{Now: resumeAt.Format(time.RFC3339Nano), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got2 := planDecisionByItem(t, f, pass2, l.cfg.Policy)
	if got2["item-b"].Action != ActionHold || got2["item-b"].Reason != ReasonAgentLimit || got2["item-b"].DeferredBy != reqA.RunID {
		t.Fatalf("item-b after builder resume = %+v, want hold/%s deferred by %s", got2["item-b"], ReasonAgentLimit, reqA.RunID)
	}
}

func TestCountedRunWithNoProcessStopsCountingAgainstRunningAgentLimitInNextPass(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Steps = &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: l.cfg.Now}
	at := l.cfg.Now().UTC()
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.ItemWorktrees = true

	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}

	reqA := &run.Request{RunID: "run-item-a-a1", ItemID: "item-a", LaneID: "item-a", Backend: "fixture"}
	decA := Decision{ItemID: "item-a", LaneID: "item-a", Action: ActionDispatch, Attempt: 1, RunRequest: reqA}
	runDir := RunDir(f.root, reqA.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	recFile, err := os.OpenFile(filepath.Join(runDir, RunRecordFile), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			recFile.Close()
		}
	})
	if err := os.WriteFile(filepath.Join(runDir, RunStderrFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *reqA, "item-a", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, reqA.RunID, &pendingWork{Decision: decA, Owner: here}, at)
	})

	plans1, _, err := l.passPlans(context.Background(), at)
	if err != nil {
		t.Fatalf("passPlans while stream open: %v", err)
	}
	var itemB1 *Decision
	for i := range plans1 {
		if plans1[i].decision.ItemID == "item-b" {
			itemB1 = &plans1[i].decision
			break
		}
	}
	if itemB1 == nil || itemB1.Action != ActionHold || itemB1.Reason != ReasonAgentLimit || itemB1.DeferredBy != reqA.RunID {
		t.Fatalf("item-b while stream open = %+v, want hold/%s deferred by %s", itemB1, ReasonAgentLimit, reqA.RunID)
	}

	// Simulate the run's process disappearing: nothing holds the output stream open.
	if err := recFile.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true

	plans2, _, err := l.passPlans(context.Background(), at.Add(time.Minute))
	if err != nil {
		t.Fatalf("passPlans after process gone: %v", err)
	}
	var itemB2 *Decision
	for i := range plans2 {
		if plans2[i].decision.ItemID == "item-b" {
			itemB2 = &plans2[i].decision
			break
		}
	}
	if itemB2 == nil || itemB2.Action != ActionDispatch || itemB2.LaneID != "item-b" {
		t.Fatalf("item-b after process gone = %+v, want dispatch on item-b", itemB2)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at.Add(time.Minute), works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 0 {
			t.Fatalf("collectActiveOrdinaryAgents after process gone = %v, want empty", active)
		}
		return nil
	})
}

func TestItemWorktreeOrdinaryAndExpressCapsAreIndependent(t *testing.T) {
	t.Parallel()
	p := &planner{Tick: Pass{ItemWorktrees: true, ExpressLimit: 2}, RunningAgentLimit: 5}
	for i := 0; i < 5; i++ {
		if !p.OrdinaryAgentSlotOpen(false, false, "") {
			t.Fatalf("ordinary start %d held under a cap of 5", i)
		}
		p.ClaimOrdinaryAgentSlot(false, false, "ord", "ord-run-"+string(rune('a'+i)))
	}
	if p.OrdinaryAgentSlotOpen(false, false, "") {
		t.Fatal("sixth ordinary start was allowed; the ordinary cap is 5")
	}
	// Full ordinary slots do not hold express work, and express work took no ordinary slot.
	for i := 0; i < 2; i++ {
		if !p.OrdinaryAgentSlotOpen(true, false, "") {
			t.Fatalf("express start %d held under a cap of 2", i)
		}
		p.ClaimOrdinaryAgentSlot(true, false, "exp", "exp-run-"+string(rune('a'+i)))
	}
	if len(p.ActiveOrdinaryAgents) != 5 || len(p.ActiveExpressAgents) != 2 {
		t.Fatalf("pools = %d ordinary, %d express; want 5 and 2", len(p.ActiveOrdinaryAgents), len(p.ActiveExpressAgents))
	}
	p.LaneShort = false
	if p.OrdinaryAgentSlotOpen(true, false, "") {
		t.Fatal("third express start was allowed; lanes.express is 2")
	}
	if !p.LaneShort {
		t.Fatal("a capped express start did not record the capacity shortfall")
	}
	if !p.OrdinaryAgentSlotOpen(true, false, "exp-run-a") {
		t.Fatal("a running express agent lost its own slot")
	}
	if !p.OrdinaryAgentSlotOpen(true, true, "") {
		t.Fatal("an express command run was counted against the cap")
	}
}

func TestExpressUncappedWhenLimitZeroOrNotItemWorktrees(t *testing.T) {
	t.Parallel()
	for _, tick := range []Pass{{ItemWorktrees: true}, {ExpressLimit: 2}} {
		p := &planner{Tick: tick, RunningAgentLimit: 1}
		for i := 0; i < 6; i++ {
			if !p.OrdinaryAgentSlotOpen(true, false, "") {
				t.Fatalf("%+v: express start %d held", tick, i)
			}
			p.ClaimOrdinaryAgentSlot(true, false, "exp", "r"+string(rune('a'+i)))
		}
	}
}

func TestBlockedItemRunConsumesAgentLimitWhileSettledDoesNot(t *testing.T) {
	stubLiveRuns(t, "run-item-blocked-a10-n2")
	f, l := passFixture(t, "item-blocked", "item-closed", "item-landed", "item-resolved", "item-queued")
	at := l.cfg.Now().UTC()

	reqBlocked := &run.Request{RunID: "run-item-blocked-a10-n2", ItemID: "item-blocked", LaneID: "item-blocked", Backend: "fixture"}
	decBlocked := Decision{ItemID: "item-blocked", LaneID: "item-blocked", Action: ActionDispatch, Attempt: 10, NodeIndex: 1, RunRequest: reqBlocked}

	reqClosed := &run.Request{RunID: "run-item-closed-a2-n1", ItemID: "item-closed", LaneID: "lane-2", Backend: "fixture"}
	decClosed := Decision{ItemID: "item-closed", LaneID: "lane-2", Action: ActionDispatch, Attempt: 2, RunRequest: reqClosed}

	reqLanded := &run.Request{RunID: "run-item-landed-a1-n1", ItemID: "item-landed", LaneID: "lane-3", Backend: "fixture"}
	decLanded := Decision{ItemID: "item-landed", LaneID: "lane-3", Action: ActionDispatch, Attempt: 1, RunRequest: reqLanded}

	reqResolved := &run.Request{RunID: "run-item-resolved-a1-n1", ItemID: "item-resolved", LaneID: "lane-4", Backend: "fixture"}
	decResolved := Decision{ItemID: "item-resolved", LaneID: "lane-4", Action: ActionDispatch, Attempt: 1, RunRequest: reqResolved}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, upd := range []struct {
			id    string
			state string
		}{
			{"item-blocked", StateBlocked},
			{"item-closed", "closed"},
			{"item-landed", "landed"},
			{"item-resolved", "resolved-elsewhere"},
		} {
			if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, upd.state, upd.id); err != nil {
				return err
			}
		}
		for i, item := range []struct {
			req *run.Request
			dec Decision
		}{
			{reqBlocked, decBlocked},
			{reqClosed, decClosed},
			{reqLanded, decLanded},
			{reqResolved, decResolved},
		} {
			if _, err := run.ClaimLease(context.Background(), tx, *item.req, item.req.LaneID, at); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,workflow,node,state,started_at,finished_at,artifact_refs,event_seq)
				 VALUES (?,?,?,?,?,?,?,?,?,0,'[]',?)`,
				item.req.RunID, item.req.ItemID, item.req.LaneID, "fixture", "build", "", "build", run.StateRunning, at.UnixMilli(), i+1,
			); err != nil {
				return err
			}
			if err := appendEffect(tx, dispatchStartedKind, item.req.RunID, &pendingWork{Decision: item.dec}, at); err != nil {
				return err
			}
		}
		return nil
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at, works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 1 || active[reqBlocked.RunID] != "item-blocked" {
			t.Fatalf("collectActiveOrdinaryAgents = %v, want only blocked item lease %s", active, reqBlocked.RunID)
		}
		return nil
	})

	lanes := []string{"lane-1"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-queued"].Action != ActionHold || got["item-queued"].Reason != ReasonAgentLimit || got["item-queued"].DeferredBy != reqBlocked.RunID {
		t.Fatalf("item-queued = %+v, want hold/%s deferred by blocked item %s", got["item-queued"], ReasonAgentLimit, reqBlocked.RunID)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		answer, err := Why(r, pass, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		var sawAgentLimit bool
		for _, row := range answer.Rows {
			if row.ItemID == "item-queued" && row.Reason == ReasonAgentLimit {
				sawAgentLimit = true
			}
		}
		if !sawAgentLimit {
			t.Fatalf("why did not report %s for item-queued: %+v", ReasonAgentLimit, answer.Rows)
		}
		return nil
	})
}

func TestSettleFailedItemUnclosedRunDoesNotConsumeAgentLimit(t *testing.T) {
	stubLiveRuns(t, "run-item-wedged-a7-n1", "run-item-blocked-a1-n1")
	f, l := passFixture(t, "item-wedged", "item-blocked", "item-queued")
	at := l.cfg.Now().UTC()

	reqWedged := &run.Request{RunID: "run-item-wedged-a7-n1", ItemID: "item-wedged", LaneID: "item-wedged", Backend: "fixture"}
	decWedged := Decision{ItemID: "item-wedged", LaneID: "item-wedged", Action: ActionDispatch, Attempt: 7, RunRequest: reqWedged}
	reqBlocked := &run.Request{RunID: "run-item-blocked-a1-n1", ItemID: "item-blocked", LaneID: "item-blocked", Backend: "fixture"}
	decBlocked := Decision{ItemID: "item-blocked", LaneID: "item-blocked", Action: ActionDispatch, Attempt: 1, RunRequest: reqBlocked}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-blocked'`); err != nil {
			return err
		}
		for i, req := range []*run.Request{reqWedged, reqBlocked} {
			if _, err := run.ClaimLease(context.Background(), tx, *req, req.LaneID, at); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,workflow,node,state,started_at,finished_at,artifact_refs,event_seq)
				 VALUES (?,?,?,?,?,?,?,?,?,0,'[]',?)`,
				req.RunID, req.ItemID, req.LaneID, "fixture", "build", "", "build", run.StateRunning, at.UnixMilli(), i+1,
			); err != nil {
				return err
			}
		}
		if err := appendEffect(tx, dispatchStartedKind, reqWedged.RunID, &pendingWork{Decision: decWedged}, at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, reqBlocked.RunID, &pendingWork{Decision: decBlocked}, at)
	})

	count := func() map[string]string {
		var active map[string]string
		fixtureRead(t, f, func(r *store.Reader) error {
			works, byRun, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			active, err = collectActiveOrdinaryAgents(r, at, works, byRun, nil)
			return err
		})
		return active
	}
	// Before the hold, both the wedged item and the live blocked item occupy berths.
	if got := count(); len(got) != 2 || got[reqWedged.RunID] == "" || got[reqBlocked.RunID] == "" {
		t.Fatalf("before settle-failed hold, active = %v, want %s and %s", got, reqWedged.RunID, reqBlocked.RunID)
	}
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-wedged", RunID: reqWedged.RunID, LaneID: "item-wedged"}, ReasonSettleFailed, "settle-failed: active -> active refused"); err != nil {
		t.Fatal(err)
	}
	if got := count(); len(got) != 1 || got[reqBlocked.RunID] == "" {
		t.Fatalf("collectActiveOrdinaryAgents = %v, want only live blocked item %s after settle-failed hold", got, reqBlocked.RunID)
	}
}

func TestPlannerSettleFailedHoldDecisionRunDoesNotConsumeAgentLimit(t *testing.T) {
	stubLiveRuns(t, "run-item-wedged-a7-n1")
	f, l := passFixture(t, "item-wedged")
	at := l.cfg.Now().UTC()
	req := &run.Request{RunID: "run-item-wedged-a7-n1", ItemID: "item-wedged", LaneID: "item-wedged", Backend: "fixture"}
	dec := Decision{ItemID: "item-wedged", LaneID: "item-wedged", Action: ActionDispatch, Attempt: 7, RunRequest: req}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *req, req.LaneID, at); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,workflow,node,state,started_at,finished_at,artifact_refs,event_seq)
			 VALUES (?,?,?,?,?,?,?,?,?,0,'[]',1)`,
			req.RunID, req.ItemID, req.LaneID, "fixture", "build", "", "build", run.StateRunning, at.UnixMilli(),
		); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: dec}, at)
	})
	count := func() map[string]string {
		var active map[string]string
		fixtureRead(t, f, func(r *store.Reader) error {
			works, byRun, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			active, err = collectActiveOrdinaryAgents(r, at, works, byRun, nil)
			return err
		})
		return active
	}
	if got := count(); len(got) != 1 || got[req.RunID] == "" {
		t.Fatalf("before hold, active = %v, want only %s", got, req.RunID)
	}
	hold := Decision{ItemID: "item-wedged", LaneID: "item-wedged", Action: ActionHold, Reason: ReasonSettleFailed + ": statemachine: active -> active refused", PassID: "pass-hold"}
	identifyDecision(&hold)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return recordPassDecision(tx, hold, at.Add(time.Second))
	})
	if got := count(); len(got) != 0 {
		t.Fatalf("collectActiveOrdinaryAgents = %v, want empty for planner settle-failed hold", got)
	}
}

func TestReapDeadAndExpiredClosesOrphanedRunAndReleasesLaneForBlockedItemAcrossRestart(t *testing.T) {
	f, l := passFixture(t, "item-blocked", "item-queued")
	l.cfg.Steps = &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: l.cfg.Now}
	at := l.cfg.Now().UTC()
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.ItemWorktrees = true

	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	deadOwner := *here
	deadOwner.PID = 999999999
	deadOwner.Start = "1"

	req := &run.Request{RunID: "run-item-blocked-a10-n2", ItemID: "item-blocked", LaneID: "item-blocked", Backend: "fixture"}
	dec := Decision{ItemID: "item-blocked", LaneID: "item-blocked", Action: ActionDispatch, Attempt: 10, NodeIndex: 1, RunRequest: req}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-blocked'`); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *req, "item-blocked", at); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,workflow,node,state,started_at,finished_at,artifact_refs,event_seq)
			 VALUES (?,?,?,?,?,?,?,?,?,0,'[]',1)`,
			req.RunID, "item-blocked", "item-blocked", "fixture", "build", "", "build", run.StateRunning, at.UnixMilli(),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO read_only_runs(run_id,group_id,item_id,lane_id,settled) VALUES(?,?,?,?,0)`,
			req.RunID, req.RunID, "item-blocked", "item-blocked",
		); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: dec, Owner: &deadOwner}, at)
	})

	reaped, err := l.reapDeadAndExpired(context.Background(), at.Add(time.Minute), nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired: %v", err)
	}
	if !reaped {
		t.Fatal("reapDeadAndExpired = false, want true")
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var runState, laneState string
		var settled int
		if err := r.QueryRow(`SELECT state FROM runs WHERE run_id=?`, req.RunID).Scan(&runState); err != nil {
			return err
		}
		if runState != run.StateTimedOut {
			t.Fatalf("runs.state = %q, want %q", runState, run.StateTimedOut)
		}
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id=?`, "item-blocked").Scan(&laneState); err != nil {
			return err
		}
		if laneState != "idle" {
			t.Fatalf("lanes.state = %q, want %q", laneState, "idle")
		}
		if err := r.QueryRow(`SELECT settled FROM read_only_runs WHERE run_id=?`, req.RunID).Scan(&settled); err != nil {
			return err
		}
		if settled != 1 {
			t.Fatalf("read_only_runs.settled = %d, want 1", settled)
		}
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at.Add(time.Minute), works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 0 {
			t.Fatalf("collectActiveOrdinaryAgents = %v, want empty", active)
		}
		return nil
	})

	plans, _, err := l.passPlans(context.Background(), at.Add(time.Minute))
	if err != nil {
		t.Fatalf("passPlans: %v", err)
	}
	var queued *Decision
	for i := range plans {
		if plans[i].decision.ItemID == "item-queued" {
			queued = &plans[i].decision
			break
		}
	}
	if queued == nil || queued.Action != ActionDispatch || queued.LaneID != "item-queued" {
		t.Fatalf("item-queued after reap = %+v, want dispatch on item-queued", queued)
	}
}

func TestUnsettledSingleWorkerWorkflowItemDirectoryKeepsRunningAgentSlot(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-settling", "item-queued")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}

	w := &Workflow{
		Name:    "single-worker",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
	}
	req := &run.Request{RunID: "run-item-settling-a1-n1", ItemID: "item-settling", LaneID: "item-settling", Backend: "fixture", NodeID: "work"}
	dec := Decision{ItemID: "item-settling", LaneID: "item-settling", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 0, Seat: "build", RunRequest: req}

	code := 0
	rec := run.Record{
		RunID: req.RunID, ItemID: "item-settling", LaneID: "item-settling", Backend: "fixture",
		State: run.StateExited, ExitCode: &code,
		StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, *req, "item-settling", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: dec}, at); err != nil {
			return err
		}
		return applyTerminal(tx, rec)
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		active, err := collectActiveOrdinaryAgents(r, at, works, byRun, nil)
		if err != nil {
			return err
		}
		if len(active) != 1 || active[req.RunID] != "item-settling" {
			t.Fatalf("collectActiveOrdinaryAgents = %v, want %s on item-settling", active, req.RunID)
		}
		return nil
	})

	lanes := []string{"lane-1"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, ItemWorktrees: true, Build: l.plannerBuild()}
	got := planDecisionByItem(t, f, pass, l.cfg.Policy)
	if got["item-queued"].Action != ActionHold || got["item-queued"].Reason != ReasonAgentLimit || got["item-queued"].DeferredBy != req.RunID {
		t.Fatalf("item-queued = %+v, want hold/%s deferred by %s until single-worker@v1 item-settling finishes settling", got["item-queued"], ReasonAgentLimit, req.RunID)
	}
}

func TestBlockedExpressItemLeaseAndReadyNodeCountAndRestartCounting(t *testing.T) {
	f, l := passFixture(t, "item-exp-blocked", "item-exp-ready", "item-exp-closed", "item-exp-queued", "item-ord-active")
	at := l.cfg.Now().UTC()
	for _, id := range []string{"item-exp-blocked", "item-exp-ready", "item-exp-closed", "item-exp-queued"} {
		setItemExpress(t, f, id, true)
	}

	w := &Workflow{
		Name:    "scouts",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "scout", Kind: "agent", Seat: "scout", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "scout", To: "build"}},
	}
	reqBlocked := &run.Request{RunID: "run-exp-blocked-a1-n1", ItemID: "item-exp-blocked", LaneID: "item-exp-blocked", Backend: "fixture", Seat: "design"}
	reqReady := &run.Request{RunID: "run-exp-ready-a1-n2", ItemID: "item-exp-ready", LaneID: "item-exp-ready", Backend: "fixture", Seat: "build", NodeID: "build"}
	reqClosed := &run.Request{RunID: "run-exp-closed-a1-n1", ItemID: "item-exp-closed", LaneID: "item-exp-closed", Backend: "fixture", Seat: "build"}
	reqOrd := &run.Request{RunID: "run-ord-active-a1-n1", ItemID: "item-ord-active", LaneID: "item-ord-active", Backend: "fixture", Seat: "build"}
	decReady := Decision{ItemID: "item-exp-ready", LaneID: "item-exp-ready", Action: ActionDispatch, Attempt: 1, Workflow: w, NodeIndex: 1, Seat: "build", RunRequest: reqReady}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id IN ('item-exp-blocked', 'item-exp-ready')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-exp-closed'`); err != nil {
			return err
		}
		// Existing store lease for blocked express item (e.g. present on loop restart without works entry).
		if _, err := run.ClaimLease(context.Background(), tx, *reqBlocked, "item-exp-blocked", at); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, *reqClosed, "item-exp-closed", at); err != nil {
			return err
		}
		// Occupy the single ordinary lane so ordinary capacity is full and item-exp-queued must fit in ExpressLimit.
		if _, err := run.ClaimLease(context.Background(), tx, *reqOrd, "item-ord-active", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, reqReady.RunID, &pendingWork{Decision: decReady, Ready: true}, at); err != nil {
			return err
		}
		return nil
	})

	// Fresh Loop on restart: must count existing store leases and ready node runs for blocked express items,
	// while still excluding settled (closed) express items.
	cfg := l.cfg
	cfg.Lanes = []string{"lane-1"}
	cfg.ItemWorktrees = true
	cfg.Now = func() time.Time { return at }
	restarted, err := NewLoop(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		expressByID := map[string]bool{
			"item-exp-blocked": true,
			"item-exp-ready":   true,
			"item-exp-closed":  true,
			"item-exp-queued":  true,
		}
		active, err := collectActiveExpressAgents(r, at, works, byRun, expressByID)
		if err != nil {
			return err
		}
		if len(active) != 2 || active[reqBlocked.RunID] != "item-exp-blocked" || active[reqReady.RunID] != "item-exp-ready" {
			t.Fatalf("collectActiveExpressAgents = %v, want %s and %s (and not closed %s)", active, reqBlocked.RunID, reqReady.RunID, reqClosed.RunID)
		}
		return nil
	})

	lanes := []string{"lane-1"}
	pass := Pass{Now: at.Format(time.RFC3339Nano), AvailableLanes: &lanes, ItemWorktrees: true, ExpressLimit: 2, Build: restarted.plannerBuild()}
	got := planDecisionByItem(t, f, pass, restarted.cfg.Policy)
	if got["item-exp-queued"].Action != ActionHold || got["item-exp-queued"].Reason != ReasonAgentLimit {
		t.Fatalf("item-exp-queued = %+v, want hold/%s when blocked express items fill ExpressLimit=2 on restart", got["item-exp-queued"], ReasonAgentLimit)
	}
}

func TestAtomicClaimTimePoolCapEnforcementInApplyPlanRecordedAndApplyReadyPlan(t *testing.T) {
	t.Run("ordinary cap enforced against concurrent blocked conflict lease", func(t *testing.T) {
		f, l := passFixture(t, "item-blocked", "item-queued")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1"}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-blocked'`)
			return err
		})

		// Plan item-queued while ordinary slot is open.
		plans := mustPlan(t, l)
		var queuedPlan plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-queued" && isDispatch(p.decision) {
				queuedPlan, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("did not plan dispatch for item-queued: %+v", plans)
		}

		// Concurrently claim a lease for blocked item-blocked before applyReadyPlan/applyPlanRecorded runs.
		conflictReq := run.Request{RunID: "run-item-blocked-conflict-a1", ItemID: "item-blocked", LaneID: "item-blocked", Backend: "fixture", Seat: "design"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := run.ClaimLease(context.Background(), tx, conflictReq, "item-blocked", at)
			return err
		})

		base := runGit(t, f.root, "rev-parse", TrunkRef)
		timing := &PassTiming{}
		result := &LoopResult{}
		before := eventCount(t, f.storePath)
		cancelled, stale, err := l.applyReadyPlan(context.Background(), queuedPlan, &base, at, timing, nil, result)
		if err != nil || cancelled || !stale {
			t.Fatalf("applyReadyPlan = (cancelled=%v, stale=%v, err=%v), want (false, true, nil)", cancelled, stale, err)
		}
		assertOnlyDispatchDecline(t, f.storePath, before, queuedPlan.decision, ReasonAgentLimit)
		fixtureRead(t, f, func(r *store.Reader) error {
			leases, err := activeLeases(r, at, []string{queuedPlan.decision.LaneID})
			if err != nil {
				return err
			}
			if len(leases) != 0 {
				t.Fatalf("item-queued claimed lease despite ordinary cap: %+v", leases)
			}
			return nil
		})
	})

	t.Run("express cap enforced against concurrent blocked express lease", func(t *testing.T) {
		f, l := passFixture(t, "item-exp-blocked", "item-exp-queued", "item-ord-active")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1"}
		one := 1
		l.scale.express.Store(&one)
		setItemExpress(t, f, "item-exp-blocked", true)
		setItemExpress(t, f, "item-exp-queued", true)

		ordReq := run.Request{RunID: "run-ord-active-a1", ItemID: "item-ord-active", LaneID: "item-ord-active", Backend: "fixture", Seat: "build"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-exp-blocked'`); err != nil {
				return err
			}
			// Occupy the single ordinary lane so ordinary capacity is full and express relies on ExpressLimit=1.
			_, err := run.ClaimLease(context.Background(), tx, ordReq, "item-ord-active", at)
			return err
		})

		plans := mustPlan(t, l)
		var expPlan plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-exp-queued" && isDispatch(p.decision) {
				expPlan, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("did not plan dispatch for item-exp-queued: %+v", plans)
		}

		// Concurrently claim a lease for blocked express item-exp-blocked before applyPlanRecorded runs.
		conflictReq := run.Request{RunID: "run-exp-blocked-conflict-a1", ItemID: "item-exp-blocked", LaneID: "item-exp-blocked", Backend: "fixture", Seat: "design"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := run.ClaimLease(context.Background(), tx, conflictReq, "item-exp-blocked", at)
			return err
		})

		tip := runGit(t, f.root, "rev-parse", TrunkRef)
		gen := ""
		before := eventCount(t, f.storePath)
		ok, work, err := l.applyPlanRecorded(context.Background(), expPlan, &tip, at, &gen)
		if err != nil || ok || work != nil {
			t.Fatalf("applyPlanRecorded = (ok=%v, work=%+v, err=%v), want (false, nil, nil)", ok, work, err)
		}
		assertOnlyDispatchDecline(t, f.storePath, before, expPlan.decision, ReasonAgentLimit)
		fixtureRead(t, f, func(r *store.Reader) error {
			leases, err := activeLeases(r, at, []string{expPlan.decision.LaneID})
			if err != nil {
				return err
			}
			if len(leases) != 0 {
				t.Fatalf("item-exp-queued claimed lease despite express cap: %+v", leases)
			}
			return nil
		})
	})
}

func TestExpressUsesIdleOrdinaryCapacityUpToCombinedLimit(t *testing.T) {
	t.Parallel()
	// 5 ordinary lanes with 2 busy (3 idle) + 2 express bonus slots = 7 total capacity (5 express slots available).
	p := &planner{
		Tick:                 Pass{ItemWorktrees: true, ExpressLimit: 2, ExpressLimitSet: true},
		RunningAgentLimit:    5,
		ActiveOrdinaryAgents: map[string]string{"ord-1": "item-ord-1", "ord-2": "item-ord-2"},
		ActiveExpressAgents:  map[string]string{},
	}
	for i := 0; i < 5; i++ {
		if !p.OrdinaryAgentSlotOpen(true, false, "") {
			t.Fatalf("express start %d held with %d ordinary + %d express < 5+2", i, len(p.ActiveOrdinaryAgents), len(p.ActiveExpressAgents))
		}
		p.ClaimOrdinaryAgentSlot(true, false, "exp", "exp-"+string(rune('a'+i)))
	}
	p.LaneShort = false
	if p.OrdinaryAgentSlotOpen(true, false, "") {
		t.Fatal("6th express start allowed; 2 ordinary + 5 express already equals 5+2")
	}
	if !p.LaneShort {
		t.Fatal("combined ordinary+express cap hold did not set LaneShort")
	}

	// Explicit express=0 still blocks new express starts even when ordinary lanes are idle.
	zero := &planner{
		Tick:                 Pass{ItemWorktrees: true, ExpressLimit: 0, ExpressLimitSet: true},
		RunningAgentLimit:    5,
		ActiveOrdinaryAgents: map[string]string{},
		ActiveExpressAgents:  map[string]string{},
	}
	if zero.OrdinaryAgentSlotOpen(true, false, "") {
		t.Fatal("express start allowed under explicit express=0 with idle ordinary lanes")
	}
}

func TestExpressIdleOrdinaryCapacityInPlanAndApply(t *testing.T) {
	t.Run("dispatches when express bonus is full but ordinary lanes have idle capacity", func(t *testing.T) {
		f, l := passFixture(t, "item-ord-active", "item-exp-active", "item-exp-queued")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1", "lane-2"} // 2 ordinary lanes: 1 active, 1 idle.
		one := 1
		l.scale.express.Store(&one) // express bonus limit = 1, already full (1/1).
		setItemExpress(t, f, "item-exp-active", true)
		setItemExpress(t, f, "item-exp-queued", true)

		ordReq := run.Request{RunID: "run-ord-active-a1", ItemID: "item-ord-active", LaneID: "item-ord-active", Backend: "fixture", Seat: "build"}
		expReq := run.Request{RunID: "run-exp-active-a1", ItemID: "item-exp-active", LaneID: "item-exp-active", Backend: "fixture", Seat: "build"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := run.ClaimLease(context.Background(), tx, ordReq, "item-ord-active", at); err != nil {
				return err
			}
			_, err := run.ClaimLease(context.Background(), tx, expReq, "item-exp-active", at)
			return err
		})

		plans := mustPlan(t, l)
		var expPlan plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-exp-queued" && isDispatch(p.decision) {
				expPlan, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("item-exp-queued was not planned for dispatch despite idle ordinary lane: %+v", plans)
		}

		tip := runGit(t, f.root, "rev-parse", TrunkRef)
		gen := ""
		ok, work, err := l.applyPlanRecorded(context.Background(), expPlan, &tip, at, &gen)
		if err != nil || !ok || work == nil {
			t.Fatalf("applyPlanRecorded = (ok=%v, work=%+v, err=%v), want (true, non-nil, nil)", ok, work, err)
		}
	})

	t.Run("declines with ReasonAgentLimit when both ordinary and express bonus are full", func(t *testing.T) {
		f, l := passFixture(t, "item-ord-1", "item-ord-2", "item-exp-active", "item-exp-queued")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1", "lane-2"}
		one := 1
		l.scale.express.Store(&one)
		setItemExpress(t, f, "item-exp-active", true)
		setItemExpress(t, f, "item-exp-queued", true)

		// Start with 1 idle ordinary lane so planner dispatches item-exp-queued.
		ordReq1 := run.Request{RunID: "run-ord-1-a1", ItemID: "item-ord-1", LaneID: "item-ord-1", Backend: "fixture", Seat: "build"}
		expReq := run.Request{RunID: "run-exp-active-a1", ItemID: "item-exp-active", LaneID: "item-exp-active", Backend: "fixture", Seat: "build"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := run.ClaimLease(context.Background(), tx, ordReq1, "item-ord-1", at); err != nil {
				return err
			}
			_, err := run.ClaimLease(context.Background(), tx, expReq, "item-exp-active", at)
			return err
		})

		plans := mustPlan(t, l)
		var expPlan plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-exp-queued" && isDispatch(p.decision) {
				expPlan, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("did not plan dispatch for item-exp-queued while 1 ordinary lane was idle: %+v", plans)
		}

		// Fill the remaining ordinary lane before applyPlanRecorded runs (ordinary 2/2, express 1/1).
		ordReq2 := run.Request{RunID: "run-ord-2-a1", ItemID: "item-ord-2", LaneID: "item-ord-2", Backend: "fixture", Seat: "build"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := run.ClaimLease(context.Background(), tx, ordReq2, "item-ord-2", at)
			return err
		})

		// Planner now also holds item-exp-queued with ReasonAgentLimit.
		lanes := []string{"lane-1", "lane-2"}
		got := planDecisionByItem(t, f, Pass{
			Now:             at.Format(time.RFC3339Nano),
			AvailableLanes:  &lanes,
			ItemWorktrees:   true,
			ExpressLimit:    1,
			ExpressLimitSet: true,
			Build:           l.plannerBuild(),
		}, l.cfg.Policy)
		if d := got["item-exp-queued"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
			t.Fatalf("planner item-exp-queued = %+v, want hold/%s when ordinary and express are both full", d, ReasonAgentLimit)
		}

		// And applyPlanRecorded declines the previously planned dispatch with ReasonAgentLimit.
		tip := runGit(t, f.root, "rev-parse", TrunkRef)
		gen := ""
		before := eventCount(t, f.storePath)
		ok, work, err := l.applyPlanRecorded(context.Background(), expPlan, &tip, at, &gen)
		if err != nil || ok || work != nil {
			t.Fatalf("applyPlanRecorded = (ok=%v, work=%+v, err=%v), want (false, nil, nil)", ok, work, err)
		}
		assertOnlyDispatchDecline(t, f.storePath, before, expPlan.decision, ReasonAgentLimit)
	})

	t.Run("explicit express=0 still stops new express starts despite idle ordinary lanes", func(t *testing.T) {
		f, l := passFixture(t, "item-exp-queued")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1", "lane-2"} // 2 idle ordinary lanes.
		setItemExpress(t, f, "item-exp-queued", true)

		// First plan with express=1 so we have a valid plannedApplication to test pass.go applyPlanRecorded against express=0.
		one := 1
		l.scale.express.Store(&one)
		plans := mustPlan(t, l)
		var expPlan plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-exp-queued" && isDispatch(p.decision) {
				expPlan, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("did not plan dispatch for item-exp-queued with express=1: %+v", plans)
		}

		// Scale express explicitly to 0 (expressLimitSet == true).
		zero := 0
		l.scale.express.Store(&zero)

		// Planner holds item-exp-queued with ReasonAgentLimit even though 2 ordinary lanes are idle.
		lanes := []string{"lane-1", "lane-2"}
		got := planDecisionByItem(t, f, Pass{
			Now:             at.Format(time.RFC3339Nano),
			AvailableLanes:  &lanes,
			ItemWorktrees:   true,
			ExpressLimit:    0,
			ExpressLimitSet: true,
			Build:           l.plannerBuild(),
		}, l.cfg.Policy)
		if d := got["item-exp-queued"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
			t.Fatalf("planner item-exp-queued = %+v, want hold/%s under explicit express=0", d, ReasonAgentLimit)
		}

		// applyPlanRecorded also declines with ReasonAgentLimit despite 2 idle ordinary lanes.
		tip := runGit(t, f.root, "rev-parse", TrunkRef)
		gen := ""
		before := eventCount(t, f.storePath)
		ok, work, err := l.applyPlanRecorded(context.Background(), expPlan, &tip, at, &gen)
		if err != nil || ok || work != nil {
			t.Fatalf("applyPlanRecorded = (ok=%v, work=%+v, err=%v), want (false, nil, nil)", ok, work, err)
		}
		assertOnlyDispatchDecline(t, f.storePath, before, expPlan.decision, ReasonAgentLimit)
	})
}

func TestRunningAgentsBackendSeatCapsAndExpressBonus(t *testing.T) {
	t.Parallel()

	t.Run("expressAgentLimit defaults to ratio 0.5 with floor 1 and honors ExpressBonusSpec", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}

		// Default: ceil(4 * 0.5) = 2.
		if lim, set := l.expressAgentLimit(); !set || lim != 2 {
			t.Fatalf("default expressAgentLimit(4 lanes) = (%d, %v), want (2, true)", lim, set)
		}
		// Floor 1 when ordinary_lanes = 1.
		l.cfg.Lanes = []string{"lane-1"}
		if lim, set := l.expressAgentLimit(); !set || lim != 1 {
			t.Fatalf("default expressAgentLimit(1 lane) = (%d, %v), want (1, true)", lim, set)
		}

		// Save an ExpressBonusSpec ratio=0.25, floor=2 and reload via refreshExpressTarget.
		ratio := 0.25
		floor := 2
		if _, err := runtimeconfig.Set(context.Background(), f.storePath, runtimeconfig.ExpressLanes, runtimeconfig.ExpressBonusSpec{
			Mode: "ratio", Ratio: &ratio, Floor: &floor,
		}, "owner", at, false); err != nil {
			t.Fatal(err)
		}
		if err := l.refreshExpressTarget(context.Background()); err != nil {
			t.Fatalf("refreshExpressTarget(spec): %v", err)
		}
		l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}
		if lim, set := l.expressAgentLimit(); !set || lim != 2 {
			t.Fatalf("spec expressAgentLimit(4 lanes, ratio=0.25, floor=2) = (%d, %v), want (2, true)", lim, set)
		}
		l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5", "lane-6", "lane-7", "lane-8", "lane-9", "lane-10", "lane-11", "lane-12"}
		if lim, set := l.expressAgentLimit(); !set || lim != 3 {
			t.Fatalf("spec expressAgentLimit(12 lanes, ratio=0.25, floor=2) = (%d, %v), want (3, true)", lim, set)
		}
	})

	t.Run("express target precedence honors repository zero and saved override", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}
		perUser := 2
		l.cfg.ExpressDefault = &perUser
		if lim, set := l.expressAgentLimit(); !set || lim != 2 {
			t.Fatalf("per-user expressAgentLimit = (%d, %v), want (2, true)", lim, set)
		}
		l.cfg.PostLanding.Lanes.Express = 0
		l.cfg.PostLanding.Lanes.ExpressSet = true
		if lim, set := l.expressAgentLimit(); !set || lim != 0 {
			t.Fatalf("repository zero expressAgentLimit = (%d, %v), want (0, true)", lim, set)
		}
		if _, err := runtimeconfig.Set(context.Background(), f.storePath, runtimeconfig.ExpressLanes, 3, "owner", l.cfg.Now(), false); err != nil {
			t.Fatal(err)
		}
		if err := l.refreshExpressTarget(context.Background()); err != nil {
			t.Fatal(err)
		}
		if lim, set := l.expressAgentLimit(); !set || lim != 3 {
			t.Fatalf("saved expressAgentLimit = (%d, %v), want (3, true)", lim, set)
		}
	})

	t.Run("applyPlanRecorded enforces BackendCaps and SeatCaps atomically including ad-hoc extra runs", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		at := l.cfg.Now().UTC()
		l.cfg.ItemWorktrees = true
		l.cfg.Lanes = []string{"lane-1", "lane-2"}

		plans := mustPlan(t, l)
		var target plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-a" && isDispatch(p.decision) {
				target, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("expected planned dispatch for item-a, got %+v", plans)
		}
		backend := target.decision.RunRequest.Backend
		seat := target.decision.Seat

		// Set backend_caps[backend] = 1 and reserve 1 ad-hoc triage run on that backend.
		if _, err := runtimeconfig.Set(context.Background(), f.storePath, runtimeconfig.BackendCaps, map[string]any{backend: 1}, "owner", at, false); err != nil {
			t.Fatal(err)
		}
		okSlot, hold, err := l.tryAcquireAdHocCapSlot(context.Background(), "triage-1", "triage-1", "alrt-1", backend, "triage", "triage", "")
		if err != nil || !okSlot || hold != "" {
			t.Fatalf("tryAcquireAdHocCapSlot(first) = (%v, %q, %v), want (true, '', nil)", okSlot, hold, err)
		}
		// Second ad-hoc run on same backend must be refused by the same cap check.
		okSecond, holdSecond, err := l.tryAcquireAdHocCapSlot(context.Background(), "triage-2", "triage-2", "alrt-2", backend, "triage", "triage", "")
		if err != nil || okSecond || holdSecond == "" {
			t.Fatalf("tryAcquireAdHocCapSlot(second) = (%v, %q, %v), want (false, cap hold, nil)", okSecond, holdSecond, err)
		}

		// Atomic claim for item-a must decline with ReasonBackendCapped while triage-1 holds the backend cap.
		tip := runGit(t, f.root, "rev-parse", TrunkRef)
		gen := ""
		before := eventCount(t, f.storePath)
		applied, work, err := l.applyPlanRecorded(context.Background(), target, &tip, at, &gen)
		if err != nil || applied || work != nil {
			t.Fatalf("applyPlanRecorded under backend cap = (applied=%v, work=%+v, err=%v), want (false, nil, nil)", applied, work, err)
		}
		assertOnlyDispatchDecline(t, f.storePath, before, target.decision, ReasonBackendCapped)

		// Release triage-1 and test SeatCaps[seat] = 1 with a post-gate review run on the same seat.
		l.releaseAdHocCapSlot("triage-1")
		if _, err := runtimeconfig.Set(context.Background(), f.storePath, runtimeconfig.BackendCaps, map[string]any{backend: nil}, "owner", at, false); err != nil {
			t.Fatal(err)
		}
		if _, err := runtimeconfig.Set(context.Background(), f.storePath, runtimeconfig.SeatCaps, map[string]any{seat: 1}, "owner", at, false); err != nil {
			t.Fatal(err)
		}
		okSeat, _, err := l.tryAcquireAdHocCapSlot(context.Background(), "pgr-1", "item-other", "item-other", "other-backend", seat, "post-gate-review", "")
		if err != nil || !okSeat {
			t.Fatalf("tryAcquireAdHocCapSlot(seat) = (%v, %v), want true", okSeat, err)
		}
		defer l.releaseAdHocCapSlot("pgr-1")

		before = eventCount(t, f.storePath)
		applied, work, err = l.applyPlanRecorded(context.Background(), target, &tip, at, &gen)
		if err != nil || applied || work != nil {
			t.Fatalf("applyPlanRecorded under seat cap = (applied=%v, work=%+v, err=%v), want (false, nil, nil)", applied, work, err)
		}
		assertOnlyDispatchDecline(t, f.storePath, before, target.decision, ReasonSeatCapped)
	})
}

// stubLiveRuns makes the process table report ids as carried by live workers for
// the rest of t, so a running row with no recorded PID keeps its pool berth.
func stubLiveRuns(t *testing.T, ids ...string) {
	t.Helper()
	orig := liveRunIDs
	t.Cleanup(func() { liveRunIDs = orig })
	live := make(map[string]bool, len(ids))
	for _, id := range ids {
		live[id] = true
	}
	liveRunIDs = func(string) (map[string]bool, error) { return live, nil }
}
