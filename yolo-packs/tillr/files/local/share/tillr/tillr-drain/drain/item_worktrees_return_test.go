package drain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestItemWorktreesVerifierRefusalReturnsToItemDirectory(t *testing.T) {
	l, steps, f := verifyReturnFixture(t, false, func(base *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: base, verdict: verifyFinding}
	})
	l.cfg.ItemWorktrees = true
	runVerifyReturn(t, f, l, steps, func() bool { return steps.lands == 1 })

	if steps.verifies != 2 || len(steps.repairs) != 1 {
		t.Fatalf("verifies=%d repairs=%d, want 2 verifies and 1 repair", steps.verifies, len(steps.repairs))
	}
	for _, req := range steps.runs {
		if req.LaneID != "item-a" {
			t.Fatalf("run %s (node %s) used lane %q, want item-a", req.RunID, req.NodeID, req.LaneID)
		}
	}
	if steps.repairs[0].LaneID != "item-a" {
		t.Fatalf("repair run used lane %q, want item-a", steps.repairs[0].LaneID)
	}
	if steps.repairHead[0] != steps.verified {
		t.Fatalf("repair started at %s, want verified head %s", steps.repairHead[0], steps.verified)
	}
	// The directory the verifier ran in is neither stranded nor held twice.
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var runID *string
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = 'item-a'`).Scan(&state, &runID); err != nil {
			t.Fatalf("read item-a lane row: %v", err)
		}
		if state != run.LaneStateIdle || runID != nil {
			t.Fatalf("item-a lane row = (%q, %v), want idle with no run_id", state, runID)
		}
		return nil
	})
}

// revertedItemFixture lands item-a's candidate on the trunk and reverts it, leaving the item
// worktree reset to the trunk and the worker session retained. It answers the candidate's
// head, the landing and the revert tip.
func TestItemWorktreesHeldAndGateStalledCandidatesKeepDirectoryPinsAndFreeAgentLimit(t *testing.T) {
	for _, mode := range []string{"gate-stalled", "held-fault", "held-definition-sync", "held-tooling-defect"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a", "item-b")
			l.cfg.Lanes = []string{"lane-1"}
			l.cfg.ItemWorktrees = true
			l.cfg.Stage = &LaneStager{
				Root:     f.root,
				LaneRoot: f.laneRoot,
				Store:    f.storePath,
				Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
				Now:      l.cfg.Now,
			}

			base := runGit(t, f.root, "rev-parse", TrunkRef)
			p := mustPlan(t, l)[0]
			d := p.decision
			if d.ItemID != "item-a" || d.LaneID != "item-a" {
				t.Fatalf("initial plan = (%s on %s), want item-a on item-a", d.ItemID, d.LaneID)
			}
			// A workflow node is claimed before it is staged: staging records the claimed node.
			ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
			if err != nil || !ok {
				t.Fatalf("applyPlan: %v %v", ok, err)
			}
			if _, err := l.stageDispatches(ctx, []Decision{d}, base, &LoopResult{}); err != nil {
				t.Fatalf("stageDispatches: %v", err)
			}
			target := l.laneTarget("item-a")
			writeForkFile(t, filepath.Join(target, "candidate.txt"), mode+"\n")
			runGit(t, target, "add", "candidate.txt")
			runGit(t, target, "commit", "-qm", "candidate "+mode)
			head := runGit(t, target, "rev-parse", "HEAD")

			runID := d.RunRequest.RunID
			stamp := l.cfg.Now().Format(time.RFC3339)
			c := Candidate{
				ItemID: "item-a", LaneID: "item-a", RunID: runID,
				Worktree: target, BaseSHA: base, HeadSHA: head,
				Request: d.RunRequest, Seat: d.Seat,
			}
			owner, err := currentLoopOwner()
			if err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := applyTerminal(tx, run.Record{
					RunID: runID, ItemID: "item-a", LaneID: "item-a", Backend: d.RunRequest.Backend,
					State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit,
				}); err != nil {
					return err
				}
				if err := appendEffect(tx, candidateReadyKind, runID, c, l.cfg.Now()); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE lanes SET state=?, retention_state='leased', run_id=?, leased_until=NULL WHERE lane_id='item-a'`, run.LaneStateLeased, runID); err != nil {
					return err
				}
				return appendEffect(tx, examinationOwnerKind, runID, owner, l.cfg.Now())
			})
			work.Candidate = &c
			work.Examiner = owner

			switch mode {
			case "gate-stalled":
				if err := l.holdGateStall(ctx, c, GateOutcome{
					StalledChecks: []StallObservation{{CheckID: "unit", DurationMS: 5000}},
				}, 2); err != errGateStallHeld {
					t.Fatalf("holdGateStall err = %v, want errGateStallHeld", err)
				}
			case "held-fault":
				if err := l.holdItemFault(ctx, c, ReasonGateNoVerdict, "held candidate"); err != nil {
					t.Fatalf("holdItemFault: %v", err)
				}
			case "held-definition-sync":
				if err := l.holdItemFault(ctx, c, ReasonDefinitionSyncFailed, "held candidate"); err != nil {
					t.Fatalf("holdItemFault: %v", err)
				}
			case "held-tooling-defect":
				if err := l.holdItemFault(ctx, c, drainmodel.ReasonToolingDefect, "held candidate"); err != nil {
					t.Fatalf("holdItemFault: %v", err)
				}
			}

			// Releasing the held candidate under ItemWorktrees must keep its directory and pins.
			released, err := l.releaseCandidate(ctx, work, "", true)
			if err != nil || released {
				t.Fatalf("releaseCandidate = (%v, %v), want (false, nil)", released, err)
			}
			if err := l.releaseExamination(ctx, d); err != nil {
				t.Fatalf("releaseExamination: %v", err)
			}
			// Idle reconciliation must also keep the directory and pins intact.
			if err := l.releaseIdleHeldCandidates(ctx); err != nil {
				t.Fatalf("releaseIdleHeldCandidates: %v", err)
			}

			if gotHead := runGit(t, target, "rev-parse", "HEAD"); gotHead != head {
				t.Fatalf("item-a worktree HEAD = %s, want kept candidate %s", gotHead, head)
			}
			if gotPin := runGit(t, f.root, "rev-parse", pinRef(runID)); gotPin != head {
				t.Fatalf("run pin = %s, want %s", gotPin, head)
			}
			if gotItemPin := runGit(t, f.root, "rev-parse", itemPinRef("item-a")); gotItemPin != head {
				t.Fatalf("item pin = %s, want %s", gotItemPin, head)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				var leasedRun *string
				if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = 'item-a'`).Scan(&state, &leasedRun); err != nil {
					t.Fatalf("read item-a lane row: %v", err)
				}
				// A held candidate keeps its pinned directory but no ordinary lane reservation.
				if state != run.LaneStateIdle || leasedRun != nil {
					t.Fatalf("item-a lane row = (%q, %v), want idle with no run_id", state, leasedRun)
				}
				return nil
			})

			// Verify item-a does not count against the running-agent limit (1), so item-b dispatches.
			lanes := []string{"lane-1"}
			gatesInFlight := 0
			if mode == "gate-stalled" {
				gatesInFlight = 2
			}
			got := planDecisionByItem(t, f, Pass{
				Now:            l.cfg.Now().Format(time.RFC3339Nano),
				AvailableLanes: &lanes,
				ItemWorktrees:  true,
				GatesInFlight:  gatesInFlight,
				Build:          l.plannerBuild(),
			}, l.cfg.Policy)
			if got["item-a"].Action != ActionHold {
				t.Fatalf("item-a decision = %+v, want ActionHold while held", got["item-a"])
			}
			if got["item-b"].Action != ActionDispatch || got["item-b"].LaneID != "item-b" {
				t.Fatalf("item-b decision = %+v, want dispatch on item-b (held item-a must not consume agent slot)", got["item-b"])
			}
		})
	}
}

func TestItemWorktreesReleasedCandidateStartsBeforeFastStartCandidate(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.ItemWorktrees = true
	at := l.cfg.Now().UTC()
	req := l.cfg.Policy.Request("item-a", "lane-4", "run-item-a-a2-n1", "fixture")
	startDecision := Decision{
		ItemID:     "item-a",
		LaneID:     "lane-4",
		Action:     ActionRetry,
		Reason:     "operator-retry",
		From:       "queued",
		To:         "running",
		Attempt:    2,
		Seat:       "build",
		RunRequest: req,
		PassID:     "gen-11750",
	}
	identifyDecision(&startDecision)
	cand := Candidate{
		ItemID:  "item-a",
		LaneID:  "lane-4",
		RunID:   req.RunID,
		BaseSHA: "base-sha",
		HeadSHA: "head-sha",
		Request: req,
		Seat:    "build",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET rank='00m' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank='02m' WHERE item_id='item-b'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle') ON CONFLICT(lane_id) DO UPDATE SET state='idle', retention_state='free', run_id=NULL, leased_until=NULL`); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{Decision: startDecision, BaseSHA: "base-sha"}, at.Add(-time.Hour)); err != nil {
			return err
		}
		exit := 0
		stamp := at.Add(-50 * time.Minute).Format(time.RFC3339Nano)
		if err := applyTerminal(tx, run.Record{
			RunID: req.RunID, ItemID: "item-a", LaneID: "lane-4", Backend: req.Backend,
			State: run.StateExited, ExitCode: &exit, StartedAt: stamp, FinishedAt: stamp, ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateReadyKind, req.RunID, cand, at.Add(-45*time.Minute)); err != nil {
			return err
		}
		hold := gateStallHold{Candidate: cand, HeadTree: "tree-sha", GatesInFlight: 4}
		if err := appendEffect(tx, gateStallHeldKind, req.RunID, hold, at.Add(-40*time.Minute)); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateLaneKind, req.RunID, candidateLane{Candidate: cand, Released: true}, at.Add(-39*time.Minute)); err != nil {
			return err
		}
		return appendEffect(tx, examinationReleasedKind, req.RunID, struct{}{}, at.Add(-38*time.Minute))
	})

	// Confirm the planner itself dispatches place-1 item-a onto item-a.
	st, err := store.OpenRead(t.Context(), f.storePath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	available := []string{"lane-1"}
	var got map[string]Decision
	if err := st.ReadTx(t.Context(), func(r *store.Reader) error {
		envs, err := Plan(r, Pass{
			Now:            at.Format(time.RFC3339Nano),
			AvailableLanes: &available,
			ItemWorktrees:  true,
			GatesInFlight:  1,
			Build:          l.plannerBuild(),
		}, l.cfg.Policy, &VantageQuestions{Root: f.root, Context: t.Context()})
		if err != nil {
			return err
		}
		got = map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			got[d.ItemID] = d
		}
		return nil
	}); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if d := got["item-a"]; d.Action != ActionJudge || d.LaneID != "item-a" {
		t.Fatalf("Plan item-a = (%s, %s, %s), want judge on item-a", d.Action, d.Reason, d.LaneID)
	}
}

// stageRevertedItem plans the reverted item's resumed turn and stages it, optionally after
// idle worktree collection removed the item directory.
