package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-run/run"
)

func TestKeptCandidateStagesItsItemRangeOnAnotherLane(t *testing.T) {
	for _, route := range []string{"operator retry", "verify return"} {
		t.Run(route, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			original := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
			base := l.laneBase(original.LaneID)
			head := conflictTestCommit(t, l.laneTarget(original.LaneID), "candidate.txt", "more kept work\n", "second kept commit")
			tip := conflictTestCommit(t, f.root, "trunk-only.txt", "later trunk\n", "advance trunk")
			w := &Workflow{Name: "build", Version: 1, Stages: []WorkflowStage{
				{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
				{ID: "build", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"candidate.txt"}}},
			}}
			// The earlier repair started at the kept head. That is its node boundary,
			// not the original item base that the worker must use to offer the work.
			s := &WorkerSession{RunID: original.RunRequest.RunID, LaneID: original.LaneID, BaseSHA: base, HeadSHA: head, NodeBaseSHA: head, Workflow: w}
			d := Decision{ItemID: original.ItemID, LaneID: "lane-2", Attempt: 2, Workflow: w, NodeIndex: 1, NodeBaseSHA: head}
			d.RunRequest = &run.Request{ItemID: d.ItemID, LaneID: d.LaneID, RunID: "run-kept-candidate-n2", Backend: "fixture", Command: []string{"fixture"}, WorkingDir: WorktreeDir}
			if route == "operator retry" {
				d.Action, d.Reason = ActionRetry, ReasonRetry
				d.RetryCandidate = &RetryCandidate{RunID: s.RunID, BaseSHA: base, HeadSHA: head, Available: true, WorkerSession: s, Origin: internalplanner.RetryOriginOperator}
			} else {
				d.Action, d.Reason = ActionDispatch, ReasonReturned
				d.Returned = &ReturnedEnding{RunID: s.RunID, Cause: RefusalVerifyNotDone, WorkerSession: s}
			}
			if err := appendJudgment(ctx, f.storePath, dispatchStartedKind, "run", d.RunRequest.RunID, pendingWork{Decision: d}, l.cfg.Now()); err != nil {
				t.Fatal(err)
			}
			var report bytes.Buffer
			l.cfg.Report = &report
			l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
			staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
			if err != nil || len(staged) != 1 {
				t.Fatalf("stage kept candidate: %v, staged=%d, report=%s", err, len(staged), &report)
			}
			target := l.laneTarget(d.LaneID)
			if got := runGit(t, target, "rev-parse", "HEAD"); got != head {
				t.Fatalf("HEAD=%s, want kept head %s", got, head)
			}
			for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
				if got := l.laneFile(d.LaneID, name); got != base {
					t.Errorf("lane %s=%s, want item base %s", name, got, base)
				}
			}
			if got := staged[0].NodeBaseSHA; got != head {
				t.Errorf("node base=%s, want kept node start %s", got, head)
			}
			// run-pi reads the base_sha beside the run's archived brief for TILLR_GOAL_BASE.
			raw, err := os.ReadFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), BaseSHAFile))
			if err != nil {
				t.Fatal(err)
			}
			goalBase := strings.TrimSpace(string(raw))
			if goalBase != base {
				t.Errorf("goal base=%s, want item base %s", goalBase, base)
			}
			if got := runGit(t, target, "rev-list", "--count", goalBase+"..HEAD"); got != "2" {
				t.Errorf("offerable range has %s commits, want 2", got)
			}
			offer := landingOffer{CallID: "kept-offer", Commit: head, Base: goalBase}
			if _, err := l.validateLandingOffer(ctx, staged[0], run.Record{RunID: d.RunRequest.RunID}, tip, offer); err != nil {
				t.Errorf("kept candidate offer refused: %v", err)
			}
		})
	}
}

// A kept candidate whose recorded item base is its own head (a resumed turn that read the
// node start as the item base) is offered against the point it left the trunk instead.
func TestKeptCandidateWithItsHeadAsBaseStagesTheTrunkDivergence(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	original := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(original.LaneID)
	head := conflictTestCommit(t, l.laneTarget(original.LaneID), "candidate.txt", "kept work\n", "kept commit")
	tip := conflictTestCommit(t, f.root, "trunk-only.txt", "later trunk\n", "advance trunk")
	w := &Workflow{Name: "build", Version: 1, Stages: []WorkflowStage{
		{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
		{ID: "build", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"candidate.txt"}}},
	}}
	s := &WorkerSession{RunID: original.RunRequest.RunID, LaneID: original.LaneID, BaseSHA: head, HeadSHA: head, NodeBaseSHA: head, Workflow: w}
	d := Decision{ItemID: original.ItemID, LaneID: "lane-2", Attempt: 2, Workflow: w, NodeIndex: 1, NodeBaseSHA: head, Action: ActionRetry, Reason: ReasonRetry}
	d.RunRequest = &run.Request{ItemID: d.ItemID, LaneID: d.LaneID, RunID: "run-kept-self-base-n2", Backend: "fixture", Command: []string{"fixture"}, WorkingDir: WorktreeDir}
	d.RetryCandidate = &RetryCandidate{RunID: s.RunID, BaseSHA: head, HeadSHA: head, Available: true, WorkerSession: s, Origin: internalplanner.RetryOriginAutomatic}
	if err := appendJudgment(ctx, f.storePath, dispatchStartedKind, "run", d.RunRequest.RunID, pendingWork{Decision: d}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	l.cfg.Report = &report
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	if staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stage kept candidate: %v, staged=%d, report=%s", err, len(staged), &report)
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if got := l.laneFile(d.LaneID, name); got != base {
			t.Errorf("lane %s=%s, want trunk divergence %s", name, got, base)
		}
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), BaseSHAFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != base {
		t.Errorf("goal base=%s, want %s", got, base)
	}
}

// A resumed worker turn after a gate refusal on an auto-rebased candidate must keep
// TILLR_GOAL_BASE (base_sha) on the rebased trunk base rather than pinning it at HEAD.
func TestResumedGateRefusalAfterAutoRebaseKeepsTrunkGoalBase(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	original := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	target := l.laneTarget(original.LaneID)
	laneDir := l.laneDirPath(original.LaneID)
	oldBase := l.laneBase(original.LaneID)

	// Advance trunk and auto-rebase the candidate onto the new trunk base, as
	// preRebaseRepairedTrunk / rebaseCandidateOntoTip does before the gate refuses.
	newTrunk := conflictTestCommit(t, f.root, "trunk-only.txt", "trunk advance\n", "advance trunk")
	runGit(t, target, "rebase", "--onto", newTrunk, oldBase)
	rebasedHead := runGit(t, target, "rev-parse", "HEAD")
	if rebasedHead == newTrunk {
		t.Fatalf("expected rebased candidate commit ahead of trunk %s", newTrunk)
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(newTrunk+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const sessID = "11111111-1111-4111-8111-111111111111"
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte(sessID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w := &Workflow{Name: "build", Version: 1, Stages: []WorkflowStage{
		{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
		{ID: "build", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"candidate.txt"}}},
	}}
	s := &WorkerSession{
		RunID:       original.RunRequest.RunID,
		SessionID:   sessID,
		LaneID:      original.LaneID,
		LaneDir:     laneDir,
		BaseSHA:     newTrunk,
		HeadSHA:     rebasedHead,
		NodeBaseSHA: newTrunk,
		Workflow:    w,
		NodeIndex:   1,
		Attempt:     1,
	}
	d := Decision{
		ItemID:              original.ItemID,
		LaneID:              original.LaneID,
		Attempt:             2,
		Action:              ActionDispatch,
		Reason:              ReasonReturned,
		WorkerSessionReason: "resumed-worker",
		Workflow:            w,
		NodeIndex:           1,
		NodeBaseSHA:         newTrunk,
		Returned:            &ReturnedEnding{RunID: s.RunID, Cause: RefusalGate, WorkerSession: s},
		RunRequest: &run.Request{
			ItemID:      original.ItemID,
			LaneID:      original.LaneID,
			RunID:       "run-item-a-a2-n1",
			Backend:     "fixture",
			Command:     []string{"fixture"},
			WorkingDir:  WorktreeDir,
			SessionTurn: true,
		},
	}
	if err := appendJudgment(ctx, f.storePath, dispatchStartedKind, "run", d.RunRequest.RunID, pendingWork{Decision: d}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	l.cfg.Report = &report
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	staged, err := l.stageDispatches(ctx, []Decision{d}, newTrunk, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage resumed gate refusal: %v, staged=%d, report=%s", err, len(staged), &report)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != rebasedHead {
		t.Fatalf("HEAD=%s, want rebased head %s", got, rebasedHead)
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if got := l.laneFile(d.LaneID, name); got != newTrunk {
			t.Errorf("lane %s=%s, want trunk base %s (not candidate %s)", name, got, newTrunk, rebasedHead)
		}
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(f.root, d.RunRequest.RunID), BaseSHAFile))
	if err != nil {
		t.Fatal(err)
	}
	goalBase := strings.TrimSpace(string(raw))
	if goalBase != newTrunk {
		t.Fatalf("run base_sha (TILLR_GOAL_BASE)=%s, want trunk base %s (not candidate %s)", goalBase, newTrunk, rebasedHead)
	}
	offer := landingOffer{CallID: "resumed-offer", Commit: rebasedHead, Base: goalBase}
	if _, err := l.validateLandingOffer(ctx, staged[0], run.Record{RunID: d.RunRequest.RunID}, newTrunk, offer); err != nil {
		t.Errorf("resumed gate refusal offer rejected: %v", err)
	}
}

func TestValidateLandingOfferAcceptsItemBaseFallbackWhenNodeBasePinnedAtHead(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	original := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	target := l.laneTarget(original.LaneID)
	laneDir := l.laneDirPath(original.LaneID)
	oldBase := l.laneBase(original.LaneID)

	newTrunk := conflictTestCommit(t, f.root, "trunk-only.txt", "trunk advance\n", "advance trunk")
	runGit(t, target, "rebase", "--onto", newTrunk, oldBase)
	rebasedHead := runGit(t, target, "rev-parse", "HEAD")

	// Simulate a between-node rebase that sets base_sha to HEAD and item_base_sha to trunk.
	if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(rebasedHead+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(newTrunk+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("22222222-2222-4222-8222-222222222222\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	w := &Workflow{Name: "build", Version: 1, Stages: []WorkflowStage{
		{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
		{ID: "build", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"candidate.txt"}}},
	}}
	d := Decision{
		ItemID:      original.ItemID,
		LaneID:      original.LaneID,
		Workflow:    w,
		NodeIndex:   1,
		NodeBaseSHA: rebasedHead,
		RunRequest: &run.Request{
			ItemID:  original.ItemID,
			LaneID:  original.LaneID,
			RunID:   "run-item-a-fallback",
			Command: []string{"pi"},
		},
	}
	offer := landingOffer{CallID: "fallback-offer", Commit: rebasedHead, Base: newTrunk}
	if _, err := l.validateLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, newTrunk, offer); err != nil {
		t.Fatalf("writer node item_base_sha fallback rejected: %v", err)
	}

	// Read-only nodes must still be rejected.
	d.NodeIndex = 0
	if _, err := l.validateLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, newTrunk, offer); err == nil {
		t.Fatalf("read-only node item_base_sha fallback unexpectedly accepted")
	}
}
