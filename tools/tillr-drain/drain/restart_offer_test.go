package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRestartOffersAlreadyCommittedWork(t *testing.T) {
	for _, ending := range []string{"offer", "rebased", "inherited", "hold"} {
		t.Run(ending, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			if err := os.WriteFile(filepath.Join(f.root, "validator"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed'`)
				return err
			})
			workflow := `{"name":"scout-then-build","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`
			if ending == "inherited" {
				workflow = `{"name":"scout-then-build","version":1,"stages":[{"id":"first","kind":"agent","seat":"build","access":"write"},{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"first","to_node":"work"}]}`
			}
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), workflow)
			runGit(t, f.root, "add", "config")
			runGit(t, f.root, "commit", "-qm", "restart workflow")
			id := fileFixtureRequest(t, f, "build", "scout-then-build@v1", []string{"candidate.txt"})
			result := &LoopResult{}
			var head string
			if ending == "inherited" {
				l.cfg.Steps = &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
					head = conflictTestCommit(t, l.laneTarget(req.LaneID), "candidate.txt", "ready\n", "candidate from previous node")
					return "RESULT: done\n", nil
				}}
				graphPass(t, l, result)
				graphPass(t, l, result)
			}
			var p plannedApplication
			for _, plan := range mustPlan(t, l) {
				if plan.decision.ItemID == id {
					p = plan
				}
			}
			if p.decision.Action != ActionDispatch || p.decision.Workflow == nil {
				t.Fatalf("expected workflow dispatch, got %+v", p.decision)
			}
			deadOwnerClaim(t, f, l, p)
			work := pendingForTest(t, f, id)
			ctx := context.Background()
			staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, work.BaseSHA, result)
			if err != nil || len(staged) != 1 {
				t.Fatalf("stage before restart: %v / %v", staged, err)
			}
			lane := staged[0].LaneID
			target := l.laneTarget(lane)
			base := l.settleBase(lane, "")
			if ending != "inherited" {
				head = conflictTestCommit(t, target, "candidate.txt", "ready\n", "candidate before restart")
			}
			if ending == "offer" || ending == "rebased" {
				tip := conflictTestCommit(t, f.root, "trunk.txt", "unrelated\n", "advance trunk before restart")
				if ending == "rebased" {
					head, err = l.moveLaneOntoTip(ctx, lane, head, tip)
					if err != nil || head == "" {
						t.Fatalf("rebase before restart: %s / %v", head, err)
					}
					base = tip
				}
			}
			// A filed request's tooling obstacle files the deduplicated defect item for its
			// (PATHS, COMMAND) pair and holds the request behind it; the defect item is ordinary
			// queued work, so the next pass dispatches it on the lane the held request left clean.
			const defectCommand = "go version"
			const defectEvidence = "validator failed to start"
			defectPaths := []string{"validator"}
			defect := DefectItemIDFor(defectCommand, defectPaths)
			defectReport := "OBSTACLE: tooling\nCOMMAND: " + defectCommand + "\nEVIDENCE: " + defectEvidence + "\nPATHS: " + strings.Join(defectPaths, ", ") + "\nRESULT: blocked\n"
			steps := &obstacleRequestSteps{t: t, f: f, report: func(req run.Request) (string, *landingOffer) {
				if ending == "hold" && req.ItemID == defect {
					if req.LaneID != lane || runGit(t, target, "rev-parse", "HEAD") != base {
						t.Errorf("expected the defect item on %s at its clean base, got %+v", lane, req)
					}
					return "OBSTACLE: owner\nQUESTION: which validator should start?\nRESULT: blocked\n", nil
				}
				if req.LaneID != lane || req.RunID != p.decision.RunRequest.RunID+"-restart" {
					t.Errorf("expected a restart on %s, got %+v", lane, req)
				}
				gotBase := l.laneFile(lane, BaseSHAFile)
				gotHead := runGit(t, target, "rev-parse", "HEAD")
				if gotBase != base || gotHead != head {
					t.Errorf("restart range %s..%s, want %s..%s", gotBase, gotHead, base, head)
				}
				if ending == "hold" || gotBase == gotHead {
					return defectReport, nil
				}
				return "RESULT: done\n", &landingOffer{CallID: "restart-offer", Commit: gotHead, Base: gotBase}
			}}
			next := replaceGraphLoop(t, f, l, steps)
			for i := 0; i < 3; i++ {
				graphPass(t, next, result)
			}
			want := []string{p.decision.RunRequest.RunID + "-restart"}
			if ending == "hold" {
				want = append(want, "run-"+defect+"-a1-n1")
			}
			if strings.Join(steps.runs, " ") != strings.Join(want, " ") {
				t.Fatalf("expected runs %v, got %v", want, steps.runs)
			}
			if ending != "hold" && result.Landed != 1 {
				t.Errorf("the resumed offer did not land: %+v", result)
			}
			if ending == "hold" {
				// Reuse the same lane while the first request is still held.
				other := fileFixtureRequestWith(t, f, "Independent change", "build", "scout-then-build@v1", []string{"other.txt"}, false)
				steps.report = func(req run.Request) (string, *landingOffer) {
					if req.ItemID != other || req.LaneID != lane {
						t.Errorf("expected %s to reuse %s, got %+v", other, lane, req)
					}
					return defectReport, nil
				}
				graphPass(t, next, result)
				if len(steps.runs) != 3 || runGit(t, target, "rev-parse", "HEAD") != base {
					t.Fatalf("lane was not reused on its clean base: %v", steps.runs)
				}
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				if ending == "hold" {
					saved, err := ReadPreservedWork(r)
					if err != nil {
						return err
					}
					for _, p := range saved {
						if p.ItemID == id && p.RunID == steps.runs[0] && !p.Pruned {
							if got := runGit(t, p.Repository, "rev-parse", p.Ref+"^1"); got != head {
								t.Fatalf("retained commit = %s, want %s", got, head)
							}
							return nil
						}
					}
					t.Fatalf("held work not retained on behalf of %s: %+v", id, saved)
				}
				var raw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id='restart-offer'`, callOffered).Scan(&raw); err != nil {
					return err
				}
				var call landingCall
				if err := json.Unmarshal(raw, &call); err != nil {
					return err
				}
				if call.Base != base || call.Commit != head || call.RunID != steps.runs[0] {
					t.Fatalf("incorrect recorded offer: %+v", call)
				}
				if got := runGit(t, f.root, "rev-list", call.Base+".."+call.Commit); got != head {
					t.Fatalf("offer range contains %s, want only %s", got, head)
				}
				return nil
			})
		})
	}
}

// TestReturnedAttemptEndingOnAnUnjudgedRepairCommitIsGated reproduces a returned attempt
// that ends on a commit an earlier attempt made and nobody judged. A conflict repair commits
// on the trunk tip and ends before its candidate is gated; the next attempt finds the commit
// already made and reports done, so its head is the head the earlier session ended on. That
// commit is ahead of the lane's base and has no gate or judge verdict, so it is this
// attempt's candidate: settle offers it to the gate and records no candidate-no-op refusal.
// The control: once a gate verdict binds that head's tree, the unchanged head is refused as
// a no-op, as before.
func TestReturnedAttemptEndingOnAnUnjudgedRepairCommitIsGated(t *testing.T) {
	for _, judged := range []bool{false, true} {
		name := "unjudged"
		if judged {
			name = "judged"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			if err := l.stageLanes(ctx); err != nil {
				t.Fatal(err)
			}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			p := mustPlan(t, l)[0]
			if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
				t.Fatalf("applyPlan: %v/%v", ok, err)
			}
			work := pendingForTest(t, f, "item-a")
			if _, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil {
				t.Fatal(err)
			}
			// The repair attempt's commit, already in the lane when this attempt starts.
			wt := l.lanePath("lane-1")
			if err := os.MkdirAll(filepath.Join(wt, "tools/item-a"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(wt, "tools/item-a/out.txt"), "repaired\n")
			runGit(t, wt, "add", ".")
			runGit(t, wt, "commit", "-qm", "conflict repair")
			head := runGit(t, wt, "rev-parse", "HEAD")
			repair := "run-item-a-a1-repair"
			if judged {
				tree := runGit(t, wt, "rev-parse", head+"^{tree}")
				if err := appendJudgment(ctx, f.storePath, GateVerdictKind, "run", repair,
					map[string]any{"item_id": "item-a", "run_id": repair, "tree_sha": tree, "result": "fail"}, l.cfg.Now()); err != nil {
					t.Fatal(err)
				}
			}
			d := work.Decision
			d.Reason = ReasonReturned
			d.Returned = &ReturnedEnding{RunID: repair, Cause: RefusalConflict, WorkerSession: &WorkerSession{
				RunID: repair, LaneID: "lane-1", LaneDir: l.laneDirPath("lane-1"), BaseSHA: base, HeadSHA: head, NodeBaseSHA: head,
			}}
			rec := run.Record{
				RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: d.RunRequest.Backend,
				State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit,
				StartedAt: "2026-11-20T00:00:00Z", FinishedAt: "2026-11-20T00:00:01Z",
			}
			result := &LoopResult{}
			outcome := l.settle(ctx, d, rec, "The repair commit is already made.\nRESULT: done\n", base, "tick-1", l.cfg.Now(), result, nil, nil, true)
			if outcome.err != nil {
				t.Fatalf("settle: %+v", outcome)
			}
			var offered int
			fixtureRead(t, f, func(r *store.Reader) error {
				return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.item_id')='item-a' AND json_extract(payload,'$.head_sha')=?`, candidateReadyKind, head).Scan(&offered)
			})
			if judged {
				if result.RefusedSteps[RefusalNoOp] != 1 || offered != 0 {
					t.Fatalf("an unchanged head the gate already judged: refusals %+v, offered %d; want one %s refusal and no candidate", result.RefusedSteps, offered, RefusalNoOp)
				}
				return
			}
			if n := result.RefusedSteps[RefusalNoOp]; n != 0 {
				t.Fatalf("refused %d time(s) as %s on a head nobody judged: %+v", n, RefusalNoOp, outcome)
			}
			if offered != 1 {
				t.Fatalf("the unjudged repair head %s was offered %d time(s), want once as the candidate: refusals %+v, outcome %+v", head, offered, result.RefusedSteps, outcome)
			}
		})
	}
}
