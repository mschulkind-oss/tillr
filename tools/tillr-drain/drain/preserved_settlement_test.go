package drain

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/postgatereview"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func savedFixture(t *testing.T) (refusalLoopFixture, *Loop, Decision, run.Record) {
	t.Helper()
	return savedFixtureWith(t, "item-a")
}

// savedFixtureWith is savedFixture for the fixture's first item, with the other ids
// pending alongside it.
func savedFixtureWith(t *testing.T, ids ...string) (refusalLoopFixture, *Loop, Decision, run.Record) {
	t.Helper()
	f, l := passFixture(t, ids...)
	plan := mustPlanItem(t, l, ids[0])
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(context.Background(), plan, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("apply: %v / %v", ok, err)
	}
	d := plan.decision
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "")
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), ItemFenceFile), "")
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit, StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	writeForkFile(t, filepath.Join(l.laneTarget(d.LaneID), "base.txt"), "earlier work\n")
	return f, l, d, rec
}

func TestHealMissingRefHoldsRepinsDirtyCandidateAndPrunesStalePreserveFault(t *testing.T) {
	ctx := context.Background()
	f, l, d, rec := savedFixture(t)
	if stop := l.abandon(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), "saved before stale refs"); stop != "" {
		t.Fatalf("initial abandon: %s", stop)
	}
	if err := appendJudgment(ctx, f.storePath, examinationDoneKind, "run", rec.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	head := l.headOf(ctx, d.LaneID)
	candidate := Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID, Worktree: l.laneTarget(d.LaneID), BaseSHA: base, HeadSHA: head}
	if err := appendJudgment(ctx, f.storePath, candidateReadyKind, "run", rec.RunID, candidate, l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dirtyHeldKind, rec.RunID, dirtyHold{Root: f.root, Candidate: candidate}, l.cfg.Now())
	})
	preservedRef := preservedPrefix + rec.RunID
	runGit(t, f.root, "update-ref", "-d", pinRef(rec.RunID))
	runGit(t, f.root, "update-ref", "-d", preservedRef)
	if err := l.holdItemFault(ctx, candidate, ReasonPreserveFailed, "missing preserved ref "+preservedRef); err != nil {
		t.Fatal(err)
	}

	if err := l.healMissingRefHolds(ctx); err != nil {
		t.Fatalf("healMissingRefHolds: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(rec.RunID)); got != head {
		t.Fatalf("dirty candidate pin = %q, want %q", got, head)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[d.ItemID]; held {
			t.Fatalf("stale preserve-failed hold remained after healing: %+v", fault)
		}
		return nil
	})
}

func TestClearPreservationFaultReleasesDeadExaminationLease(t *testing.T) {
	for _, reason := range []string{ReasonPreserveFailed, ReasonPreserveIncomplete} {
		t.Run(reason, func(t *testing.T) {
			ctx := context.Background()
			f, l, d, rec := savedFixture(t)
			owner := deadOwner(t)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = ?, run_id = ?, leased_until = NULL WHERE lane_id = ?`, run.LaneStateLeased, run.LaneRetentionLeased, rec.RunID, d.LaneID); err != nil {
					return err
				}
				if err := appendEffect(tx, examinationClaimedKind, rec.RunID, owner, l.cfg.Now()); err != nil {
					return err
				}
				return appendEffect(tx, examinationOwnerKind, rec.RunID, owner, l.cfg.Now())
			})
			if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, reason, "snapshot exceeded preservation bound"); err != nil {
				t.Fatalf("holdItemFault: %v", err)
			}
			fault, ok := faultOf(t, f, d.ItemID)
			if !ok || fault.Reason != reason {
				t.Fatalf("fault = %+v/%v, want %s", fault, ok, reason)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if reason == ReasonPreserveIncomplete {
					return clearItemFault(tx, fault, l.cfg.Now().UTC())
				}
				_, err := ClearItemFaultHoldBy(tx, d.ItemID, fault.Seq, l.cfg.Now().UTC(), "operator")
				return err
			})

			if holder := laneHolder(t, f, d.LaneID); holder != "" {
				t.Fatalf("lane %s still leased to %q after clearing %s", d.LaneID, holder, reason)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				works, err := readPending(r)
				if err != nil {
					return err
				}
				w := works[d.ItemID]
				if w == nil || w.Examining || w.Examiner != nil {
					t.Fatalf("pending work kept examination claim after clearing %s: %+v", reason, w)
				}
				return nil
			})
			body, err := os.ReadFile(filepath.Join(l.laneTarget(d.LaneID), "base.txt"))
			if err != nil || string(body) != "earlier work\n" {
				t.Fatalf("clear-fault discarded retained work: %q / %v", body, err)
			}
		})
	}
}

func TestClearFaultReconcilesMissingPreservedRefWithoutLiveWork(t *testing.T) {
	ctx := context.Background()
	f, l, d, rec := savedFixture(t)
	if stop := l.abandon(ctx, d.LaneID, rec.RunID, l.headOf(ctx, d.LaneID), "saved before stale ref"); stop != "" {
		t.Fatalf("initial abandon: %s", stop)
	}
	if err := appendJudgment(ctx, f.storePath, examinationDoneKind, "run", rec.RunID, struct{}{}, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("record candidate examination: %v", err)
	}
	ref := preservedPrefix + rec.RunID
	fixtureRead(t, f, func(r *store.Reader) error {
		var examined bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?)`, examinationDoneKind, rec.RunID).Scan(&examined); err != nil {
			return err
		}
		if !examined {
			t.Fatalf("run %s was not examined before missing-ref reconciliation", rec.RunID)
		}
		var candidateSeq, doneSeq int
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind IN (?, ?, ?, ?) AND object_type = 'run' AND object_id = ?`, candidateReadyKind, candidateRetirementKind, candidatePreparedKind, candidateCarriedKind, rec.RunID).Scan(&candidateSeq); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`, examinationDoneKind, rec.RunID).Scan(&doneSeq); err != nil {
			return err
		}
		if doneSeq <= candidateSeq {
			t.Fatalf("examined seq %d does not follow candidate seq %d", doneSeq, candidateSeq)
		}
		return nil
	})
	runGit(t, f.root, "update-ref", "-d", ref)
	if err := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: rec.RunID, LaneID: d.LaneID}, ReasonPreserveFailed, "missing preserved ref "+ref); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	fault, ok := faultOf(t, f, d.ItemID)
	if !ok {
		t.Fatal("preserve-failed fault was not recorded")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return ClearItemFault(tx, d.ItemID, fault.Seq, l.cfg.Now())
	})
	if err := l.preserveWorkFromBase(ctx, d.LaneID, rec.RunID, runGit(t, f.root, "rev-parse", TrunkRef), "reconcile examined missing ref"); err != nil {
		t.Fatalf("reconcile examined missing ref: %v", err)
	}

	if _, ok := gitRefExists(t, f.root, ref); ok {
		t.Fatalf("stale preserved ref %s unexpectedly reappeared", ref)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults[d.ItemID]; held {
			t.Fatalf("re-faulted after clear-fault: %+v", fault)
		}
		saved, err := ReadPreservedWork(r)
		if err != nil {
			return err
		}
		if len(saved) != 1 || !saved[0].Pruned {
			t.Fatalf("stale retention record = %+v, want pruned", saved)
		}
		return nil
	})
}

type objectionCountingSteps struct {
	*recordingSteps
	gates int
}

func (s *objectionCountingSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.gates++
	return s.recordingSteps.Gate(ctx, c)
}

func TestObjectionSettlementSkipsGateAndPreservesWorkerCommit(t *testing.T) {
	for _, tc := range []struct {
		name, actor, report string
		commit              bool
	}{
		{"tooling-footer", "tooling", "OBSTACLE: tooling\nCOMMAND: go test\nPATHS: tools/x\nEVIDENCE: unavailable\nRESULT: blocked\n", false},
		{"tooling-incomplete-footer-with-commit", "tooling", "OBSTACLE: tooling\n", true},
		{"design-fallback", "design", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, d, rec := savedFixture(t)
			steps := &objectionCountingSteps{recordingSteps: &recordingSteps{}}
			l.cfg.Steps = steps
			judgeFreshDispatches := 0
			l.cfg.PostGateReaders = func(context.Context, Candidate, postgatereview.Session) ([]byte, error) {
				judgeFreshDispatches++
				return nil, errors.New("objected run dispatched a judge-fresh reader")
			}
			if tc.commit {
				target := l.laneTarget(d.LaneID)
				writeForkFile(t, filepath.Join(target, "worker.txt"), "preserve me\n")
				runGit(t, target, "add", "worker.txt")
				runGit(t, target, "commit", "-qm", "worker commit")
			}
			rec.StatedEnding = &run.StatedEnding{Cause: "objection", NextActor: tc.actor, Evidence: "blocked by the stated obstacle"}
			report := tc.report
			out := l.settle(context.Background(), d, rec, report, runGit(t, f.root, "rev-parse", TrunkRef), "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
			if out.err != nil {
				t.Fatalf("settle: %+v", out)
			}
			if steps.gates != 0 {
				t.Fatalf("objected run invoked gate %d times", steps.gates)
			}
			if judgeFreshDispatches != 0 {
				t.Fatalf("objected run dispatched %d judge-fresh readers, want 0", judgeFreshDispatches)
			}
			if tc.commit {
				ref := preservedPrefix + rec.RunID
				if got := runGit(t, f.root, "show", ref+":worker.txt"); got != "preserve me" {
					t.Fatalf("worker commit was not preserved at %s: %q", ref, got)
				}
			}
		})
	}
}

func TestObjectionStatedObstacleKeepsEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, actor, evidence, report string
		wantKind                      string
		wantComplete                  bool
		wantReportLine                string
	}{
		{"owner-question", "owner", "which schema wins?", "", "owner", true, "QUESTION: which schema wins?"},
		{"seat-missing", "seat", "the model cannot run the migration", "", "seat", false, "MISSING: the model cannot run the migration"},
		{"access-missing", "access", "the signing key is absent", "", "access", true, "MISSING: the signing key is absent"},
		{"unknown-actor-definition", "design", "the brief contradicts the tree", "", "definition", false, "EVIDENCE: the brief contradicts the tree"},
		{"tooling-no-command-never-routes", "tooling", "hung", "OBSTACLE: tooling\nPATHS: tools/x\nRESULT: blocked\n", "tooling", false, "EVIDENCE: hung"},
		{"tooling-complete-keeps-command", "tooling", "hung", "OBSTACLE: tooling\nCOMMAND: go test ./drain\nPATHS: tools/x\nRESULT: blocked\n", "tooling", true, "COMMAND: go test ./drain"},
		{"report-kind-wins-over-actor", "owner", "e", "OBSTACLE: definition\nCRITERIA: c1\nRESULT: blocked\n", "definition", false, "CRITERIA: c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := statedObstacle(tc.report, statedending.ObjectionInfo{NextActor: tc.actor, Evidence: tc.evidence})
			if obs.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", obs.Kind, tc.wantKind)
			}
			if complete := obs.Problem == ""; complete != tc.wantComplete {
				t.Fatalf("complete = %v (problem %q), want %v", complete, obs.Problem, tc.wantComplete)
			}
			if report := formatObstacleReport(obs); !strings.Contains(report, tc.wantReportLine) {
				t.Fatalf("formatted report lost %q:\n%s", tc.wantReportLine, report)
			}
		})
	}
}

func TestObjectionNodeSettlementSkipsCandidateAdmission(t *testing.T) {
	f, l, d, rec := savedFixture(t)
	d.Workflow = &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}}
	d.NodeIndex = 0
	d.Seat = "build"
	rec.StatedEnding = &run.StatedEnding{Cause: "objection", NextActor: "design", Evidence: "the brief is inconsistent"}
	handled, err := l.settleNodeFormat(context.Background(), d, rec, "", runGit(t, f.root, "rev-parse", TrunkRef), &LoopResult{}, false, nil)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want handled without error", handled, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, rec.RunID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "blocked" {
			t.Fatalf("node outcome %q, want blocked", outcome)
		}
		var examined int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, examinationDoneKind, rec.RunID).Scan(&examined); err != nil {
			return err
		}
		if examined != 1 {
			t.Fatalf("examinationDoneKind count = %d, want 1: the objection must end at markExamined", examined)
		}
		return nil
	})
	stale, err := l.staleBlockedReport(context.Background(), d)
	if err != nil || stale {
		t.Fatalf("staleBlockedReport on a base that lacks nothing = (%v, %v), want (false, nil)", stale, err)
	}
}

func TestObjectionNodeStatedToolingAnsweredByRecordedMethod(t *testing.T) {
	f, l, d, rec := savedFixture(t)
	d.Workflow = &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}}
	d.NodeIndex = 0
	d.Seat = "build"
	method := item.WorkingMethodEntry{
		MethodKey:  "pip/offline-wheelhouse",
		Summary:    "Install from /opt/wheelhouse offline",
		Commands:   []string{"pip install"},
		Paths:      []string{"pyproject.toml"},
		Symptom:    "Temporary failure in name resolution",
		Recipe:     "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt",
		RetireWhen: "wheelhouse flag wired into .justfile",
	}
	if err := l.settleLandedWorkingMethodsInTxOrDirect(context.Background(), "item-working-methods", "run-working-methods", runGit(t, f.root, "rev-parse", TrunkRef), []item.WorkingMethodEntry{method}); err != nil {
		t.Fatal(err)
	}
	rec.StatedEnding = &run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: method.Symptom}
	report := "OBSTACLE: tooling\nCOMMAND: pip install -r requirements.txt\nPATHS: pyproject.toml\nEVIDENCE: Temporary failure in name resolution\n"
	handled, err := l.settleNodeFormat(context.Background(), d, rec, report, runGit(t, f.root, "rev-parse", TrunkRef), &LoopResult{}, false, nil)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want handled without error", handled, err)
	}
	assertObjectionNodeOutcome(t, f, rec.RunID, "refused")
	fixtureRead(t, f, func(r *store.Reader) error {
		var answered, refused int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.tooling-obstacle-answered-by-method'`).Scan(&answered); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.refusal' AND object_id = ?`, rec.RunID).Scan(&refused); err != nil {
			return err
		}
		if answered != 1 || refused != 1 {
			t.Fatalf("answered/refused events = %d/%d, want 1/1", answered, refused)
		}
		return nil
	})
}

func TestObjectionNodeRouteObstacleRecordsTerminalOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, report, want string
	}{
		{"blocking-hold", "OBSTACLE: tooling\nCOMMAND: go test ./missing\nPATHS: missing/tool\nEVIDENCE: unavailable\n", "blocked"},
		{"refusal-no-op", "OBSTACLE: trunk\nCHECKS: go-test-tillr\nBASE: 0000000\nEVIDENCE: probe\n", "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, d, rec := savedFixture(t)
			d.Workflow = &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}}
			d.NodeIndex = 0
			d.Seat = "build"
			rec.StatedEnding = &run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: "the obstacle applies"}
			handled, err := l.settleNodeFormat(context.Background(), d, rec, tc.report, runGit(t, f.root, "rev-parse", TrunkRef), &LoopResult{}, false, nil)
			if err != nil || !handled {
				t.Fatalf("settleNodeFormat = (%v, %v), want handled without error", handled, err)
			}
			assertObjectionNodeOutcome(t, f, rec.RunID, tc.want)
		})
	}
}

func TestObjectionNodeStaleBaseIsBlockedWithoutConflict(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	if s, err := store.Open(ctx, f.storePath, true); err != nil {
		t.Fatal(err)
	} else {
		seedRefusalItemWithBodyRef(t, s, "item-a", l.cfg.Now(), "briefs/item-a.md")
		s.Close()
	}
	work, _ := staleDispatch(t, f, l, "item-a")
	d := work.Decision
	d.Workflow = &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}}
	d.NodeIndex = 0
	d.Seat = "build"
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit, StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), StatedEnding: &run.StatedEnding{Cause: "objection", NextActor: "design", Evidence: "the staged base lacks the ready item"}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	handled, err := l.settleNodeFormat(ctx, d, rec, "", work.BaseSHA, &LoopResult{}, false, nil)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want handled without error", handled, err)
	}
	assertObjectionNodeOutcome(t, f, rec.RunID, "blocked")
	if c, ok := conflictOf(t, f, d.ItemID); ok {
		t.Fatalf("stale objection raised conflict: %+v", c)
	}
}

func TestObjectionNodeFooterlessExplicitCleanWorktree(t *testing.T) {
	f, l, d, rec := savedFixture(t)
	d.Workflow = &flowgraph.Workflow{Stages: []flowgraph.WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}}
	d.WorkflowSource = "explicit"
	d.NodeIndex = 0
	d.Seat = "build"
	rec.StatedEnding = &run.StatedEnding{Cause: "objection", NextActor: "design", Evidence: "the explicit brief is inconsistent"}
	handled, err := l.settleNodeFormat(context.Background(), d, rec, "", runGit(t, f.root, "rev-parse", TrunkRef), &LoopResult{}, false, nil)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want objection handled rather than unread-report restart", handled, err)
	}
	assertObjectionNodeOutcome(t, f, rec.RunID, "blocked")
}

func assertObjectionNodeOutcome(t *testing.T, f refusalLoopFixture, runID, want string) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, runID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != want {
			t.Fatalf("node outcome %q, want %q", outcome, want)
		}
		var examined int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, examinationDoneKind, runID).Scan(&examined); err != nil {
			return err
		}
		if examined != 1 {
			t.Fatalf("examinationDoneKind count = %d, want 1", examined)
		}
		return nil
	})
}

func TestObjectionSubmittedSettlementStillRunsGate(t *testing.T) {
	f, l, d, rec := savedFixture(t)
	steps := &objectionCountingSteps{recordingSteps: &recordingSteps{}}
	l.cfg.Steps = steps
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "worker.txt\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), ItemFenceFile), "worker.txt\n")
	target := l.laneTarget(d.LaneID)
	writeForkFile(t, filepath.Join(target, "worker.txt"), "submitted\n")
	runGit(t, target, "add", "-A")
	runGit(t, target, "commit", "-qm", "submitted work")
	rec.StatedEnding = &run.StatedEnding{Cause: "submitted"}
	out := l.settle(context.Background(), d, rec, "RESULT: done\n", runGit(t, f.root, "rev-parse", TrunkRef), "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if out.err != nil {
		t.Fatalf("settle: %+v", out)
	}
	if steps.gates == 0 {
		t.Fatal("submitted run did not reach the gate")
	}
}

func TestSettlementSavesBlockedNoCandidateAndOrphanedWork(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"blocked", "no-candidate", "orphaned"} {
		t.Run(cause, func(t *testing.T) {
			f, l, d, rec := savedFixture(t)
			log := "RESULT: done\n"
			want := "ended without a candidate commit"
			if cause == "blocked" {
				log = "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: the block contradicts the tree\nRESULT: blocked\n"
				want = "reported RESULT: blocked"
			}
			if cause == "orphaned" {
				want = "orphaned by a loop stop"
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return appendEffect(tx, loopOrphanedKind, rec.RunID, struct{}{}, l.cfg.Now())
				})
			}
			out := l.settle(context.Background(), d, rec, log, runGit(t, f.root, "rev-parse", TrunkRef), "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
			if out.err != nil || out.stop != "" {
				t.Fatalf("settle: %+v", out)
			}
			ref := preservedPrefix + rec.RunID
			if got := runGit(t, f.root, "show", ref+":base.txt"); got != "earlier work" {
				t.Fatal(got)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				saved, err := ReadPreservedWork(r)
				if err != nil {
					return err
				}
				if len(saved) != 1 || saved[0].Reason != want {
					t.Fatalf("saved: %+v", saved)
				}
				var n int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind IN ('gate.verdict','drain.gate-verdict','drain.candidate-ready')`).Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Fatalf("preserved work was a candidate: %d", n)
				}
				return nil
			})
		})
	}
}

func TestPreservationBriefsAndRetention(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"landed", "closed"} {
		t.Run(state, func(t *testing.T) {
			f, l, d, _ := savedFixture(t)
			if stop := l.abandon(context.Background(), d.LaneID, d.RunRequest.RunID, l.headOf(context.Background(), d.LaneID), "reported RESULT: blocked"); stop != "" {
				t.Fatal(stop)
			}
			ref := preservedPrefix + d.RunRequest.RunID
			stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
			for i, conflict := range []*item.Conflict{nil, {ItemID: d.ItemID, RunID: d.RunRequest.RunID, ConflictID: "conflict-a", BodyRef: "briefs/item-a.md", Text: "cannot finish"}} {
				spec := StageSpec{ItemID: d.ItemID, RunID: fmt.Sprintf("retry-%d", i), LaneID: d.LaneID, Backend: "fixture", WorkingDir: WorktreeDir, BaseSHA: runGit(t, f.root, "rev-parse", TrunkRef), BlockConflict: conflict}
				if err := stage.Stage(context.Background(), spec); err != nil {
					t.Fatal(err)
				}
				brief, err := os.ReadFile(filepath.Join(f.laneRoot, d.LaneID, BriefFile))
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{ref, "Earlier work exists", "reported RESULT: blocked", "1 files, +1 -1"} {
					if !strings.Contains(string(brief), want) {
						t.Fatalf("brief omits %q: %s", want, brief)
					}
				}
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, d.ItemID)
				return err
			})
			if err := l.prunePreservedWork(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := runGit(t, f.root, "for-each-ref", ref); got != "" {
				t.Fatalf("%s retained ref: %s", state, got)
			}
			facts, err := preservedFacts(context.Background(), f.storePath, StageSpec{ItemID: d.ItemID})
			if err != nil {
				t.Fatal(err)
			}
			if facts != "" {
				t.Fatalf("brief claims deleted work exists: %s", facts)
			}
		})
	}
}

func TestInfrastructureHoldPreservesWorkBeforeSameBackendSettlement(t *testing.T) {
	t.Parallel()
	f, l, d, rec := savedFixture(t)
	ctx := context.Background()
	l.cfg.Policy.Backends["other"] = Backend{Adapter: "other"}
	started := 0
	l.cfg.Steps = &callbackRunSteps{run: func(req run.Request) (run.Record, string, error) {
		started++
		return run.Record{}, "", fmt.Errorf("unexpected dispatch on %s", req.Backend)
	}}
	rec.State = run.StateFailedToStart
	rec.ExitCode = nil
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS runs_sm_update`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET machine_state = 'running' WHERE run_id = ?`, rec.RunID); err != nil {
			return err
		}
		return applyTerminal(tx, rec)
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	out := l.settle(ctx, d, rec, "", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" || started != 0 {
		t.Fatalf("settle infrastructure hold: %+v, started=%d", out, started)
	}
	if got := runGit(t, f.root, "show", preservedPrefix+rec.RunID+":base.txt"); got != "earlier work" {
		t.Fatalf("first failure lost its work: %q", got)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(rec.RunID)); got != base {
		t.Fatalf("first failure was not pinned: %s, want %s", got, base)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		closed, err := readInfrastructureClosed(r)
		if !closed["fixture"] || closed["other"] {
			t.Errorf("expected fixture closed with other open: %v", closed)
		}
		return err
	})
	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	// Settle a later run on the reopened backend; its snapshot must not replace
	// the work pinned before the hold, even though the lane has been reset.
	next := rec
	next.RunID, next.State, next.ExitCode = markRunID(rec.RunID, "restart"), run.StateExited, countPtr(0)
	d.RunRequest = l.cfg.Policy.Request(d.ItemID, d.LaneID, next.RunID, "fixture")
	writeForkFile(t, filepath.Join(l.laneTarget(d.LaneID), "base.txt"), "restart work\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES(?,?,?,?,?,?,?)`, "dec-"+next.RunID, d.ItemID, d.LaneID, next.RunID, "dispatch", "ready", 2); err != nil {
			return err
		}
		return applyTerminal(tx, next)
	})
	out = l.settle(ctx, d, next, "RESULT: done\n", base, "tick-restart", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
	if out.err != nil || out.stop != "" || started != 0 {
		t.Fatalf("settle reopened backend: %+v, started=%d", out, started)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		saved, err := ReadPreservedWork(r)
		if err != nil {
			return err
		}
		if len(saved) != 2 || saved[0].RunID == saved[1].RunID {
			t.Fatalf("restart overwrote the earlier run's snapshot: %+v", saved)
		}
		for i, want := range []string{"earlier work", "restart work"} {
			if got := runGit(t, f.root, "show", saved[i].Ref+":base.txt"); got != want {
				t.Fatalf("run %s preserved %q, want %q", saved[i].RunID, got, want)
			}
		}
		return nil
	})
}

func TestPreservationReplayAfterRefBeforeEvent(t *testing.T) {
	t.Parallel()
	f, l, d, _ := savedFixture(t)
	ctx := context.Background()
	ref := preservedPrefix + d.RunRequest.RunID
	p := PreservedWork{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID, Ref: ref, Repository: f.root, Reason: "blocked", Summary: "1 files, +1 -1 lines"}
	body, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	lane := l.laneTarget(d.LaneID)
	runGit(t, lane, "add", "base.txt")
	tree := runGit(t, lane, "write-tree")
	sha := runGit(t, lane, "commit-tree", tree, "-p", "HEAD", "-m", string(body))
	runGit(t, lane, "reset", "--mixed", "HEAD")
	// The crashed loop created its ref but never wrote a preservation event.
	runGit(t, f.root, "update-ref", ref, sha)
	if stop := l.abandon(ctx, d.LaneID, d.RunRequest.RunID, l.headOf(ctx, d.LaneID)); stop != "" {
		t.Fatal(stop)
	}
	if got := runGit(t, f.root, "rev-parse", ref); got != sha {
		t.Fatalf("replay replaced original snapshot: %s / %s", got, sha)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		p, err := ReadPreservedWork(r)
		if err == nil && (len(p) != 1 || p[0].Reason != "blocked") {
			t.Fatalf("recovered record: %+v", p)
		}
		return err
	})
}

func TestPreservationFailureDoesNotResetOrExamine(t *testing.T) {
	t.Parallel()
	f, l, d, rec := savedFixture(t)
	dir := scratchUnderDurable(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := fmt.Sprintf("#!/bin/sh\ncase \"$3\" in commit-tree) echo snapshot-write-failed >&2; exit 99;; esac\nexec %q \"$@\"\n", realGit)
	if err := writeForkSafe(filepath.Join(dir, "git"), []byte(wrapper), 0755); err != nil {
		t.Fatal(err)
	}
	l.cfg.ChildEnv = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}
	out := l.settle(context.Background(), d, rec, "RESULT: done\n", runGit(t, f.root, "rev-parse", TrunkRef), "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
	if out.stop != stopLaneRetained {
		t.Fatalf("preservation failure did not retain the lane: %+v", out)
	}
	body, err := os.ReadFile(filepath.Join(l.laneTarget(d.LaneID), "base.txt"))
	if err != nil || string(body) != "earlier work\n" {
		t.Fatalf("reset discarded work despite failed preservation: %s / %v", body, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, examinationDoneKind).Scan(&n)
		if err == nil && n != 0 {
			t.Fatalf("failed preservation was examined: %d", n)
		}
		return err
	})
}

// The wrapper tries BEGIN IMMEDIATE before every Git invocation. It succeeds
// only when the loop holds no SQLite write transaction; the negative control
// deliberately holds one and proves the same probe refuses Git.
func TestPreservationGitOutsideWriteTransaction(t *testing.T) {
	t.Parallel()
	f, l, d, _ := savedFixture(t)
	git := preservationGitProbe(t, f.storePath)
	l.cfg.ChildEnv = []string{"PATH=" + filepath.Dir(git) + string(os.PathListSeparator) + os.Getenv("PATH")}
	if err := l.preserveWork(context.Background(), d.LaneID, d.RunRequest.RunID, "blocked"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// l.git would refuse I/O before reaching the wrapper.
		out, err := exec.Command(git, "-C", f.root, "rev-parse", "HEAD").CombinedOutput()
		if err == nil || strings.TrimSpace(string(out)) != "BEGIN IMMEDIATE busy" {
			t.Errorf("negative control: want SQLite write contention, got %q, %v", out, err)
		}
		return nil
	})
}

func preservationGitProbe(t *testing.T, storePath string) string {
	t.Helper()
	dir := scratchUnderDurable(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// Keep one independent connection open instead of starting the entire drain
	// test binary for each Git call inside the preservation deadline.
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.ExecContext(t.Context(), "PRAGMA busy_timeout = 1"); err != nil {
		t.Fatal(err)
	}

	// Preservation runs Git serially. Keep both FIFOs open between calls and
	// redirect only read, leaving commit-tree's message on standard input.
	openFIFO := func(name string) *os.File {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		return file
	}
	requests := openFIFO("requests")
	replies := openFIFO("replies")
	wrapper := fmt.Sprintf(`#!/bin/sh
set -e
echo "${3:-git}" > %q
read -r reply < %q
if [ "$reply" != ok ]; then
	echo "$reply" >&2
	exit 99
fi
exec %q "$@"
`, requests.Name(), replies.Name(), realGit)
	git := filepath.Join(dir, "git")
	if err := writeForkSafe(git, []byte(wrapper), 0755); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		commits, busy := 0, 0
		scanner := bufio.NewScanner(requests)
		for scanner.Scan() && scanner.Text() != "" {
			reply := "ok"
			if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); store.IsBusy(err) {
				busy++
				reply = "BEGIN IMMEDIATE busy"
			} else if err != nil {
				t.Errorf("BEGIN IMMEDIATE: %v", err)
				reply = "probe failed"
			} else if _, err := conn.ExecContext(t.Context(), "ROLLBACK"); err != nil {
				t.Errorf("ROLLBACK: %v", err)
				reply = "probe failed"
			} else if scanner.Text() == "commit-tree" {
				commits++
			}
			if _, err := fmt.Fprintln(replies, reply); err != nil {
				t.Error(err)
				return
			}
		}
		if err := scanner.Err(); err != nil {
			t.Error(err)
		}
		if busy != 1 {
			t.Errorf("got %d busy probes, want only the negative control", busy)
		}
		if commits != 2 {
			t.Errorf("probed %d commit-tree calls, want both staged and working trees", commits)
		}
	}()
	t.Cleanup(func() {
		fmt.Fprintln(requests)
		<-done
	})
	return git
}

func TestWorkflowBlockedPreservesWorkRef(t *testing.T) {
	t.Parallel()
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	d := p.decision
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "")
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), ItemFenceFile), "")
	target := l.laneTarget(d.LaneID)
	runGit(t, target, "reset", "--hard", base)
	writeForkFile(t, filepath.Join(target, "partial.txt"), "uncommitted workflow work\n")
	rec := run.Record{
		RunID:      d.RunRequest.RunID,
		ItemID:     d.ItemID,
		LaneID:     d.LaneID,
		Backend:    "fixture",
		State:      run.StateExited,
		EndCause:   run.EndNormalExit,
		ExitCode:   code(0),
		StartedAt:  "2026-12-03T06:00:00Z",
		FinishedAt: "2026-12-03T06:00:05Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: blocked mid-workflow\nRESULT: blocked\n"
	if handled, err := l.settleNode(ctx, d, rec, report, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v)", handled, err)
	}
	ref := preservedPrefix + rec.RunID
	if got := runGit(t, f.root, "show", ref+":partial.txt"); got != "uncommitted workflow work" {
		t.Fatalf("preserved ref %s partial.txt = %q, want %q", ref, got, "uncommitted workflow work")
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		saved, err := ReadPreservedWork(r)
		if err != nil {
			return err
		}
		if len(saved) != 1 || saved[0].Ref != ref {
			t.Fatalf("saved = %+v, want ref %s", saved, ref)
		}
		return nil
	})
}

func TestParallelBlockedPreservesWorkRef(t *testing.T) {
	t.Parallel()
	f, l, steps := parallelFixture(t)
	result := &LoopResult{}
	if _, err := l.pass(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	if steps.ended != 4 {
		t.Fatalf("fixture ended = %d, want 4", steps.ended)
	}
	work := pendingForTest(t, f, "item-a")
	d := work.Decision
	target := l.laneTarget(d.LaneID)
	// Commit a change on the lane branch ahead of BaseSHA while keeping the working tree clean,
	// so parallel boundary check passes and settleParallel's blocked exit preserves the branch work.
	writeForkFile(t, filepath.Join(target, "parallel-work.txt"), "kept on branch\n")
	runGit(t, target, "add", "parallel-work.txt")
	runGit(t, target, "commit", "-m", "branch work")
	head := runGit(t, target, "rev-parse", "HEAD")
	d.NodeBaseSHA = head
	work.Decision = d
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE node_runs SET outcome=CASE node_id WHEN 'scout2' THEN 'blocked' ELSE 'passed' END WHERE item_id='item-a' AND attempt=1`)
		return err
	})
	out := l.settleParallel(context.Background(), work, result, &PassTiming{TickID: "tick-1"}, nil)
	if out.err != nil || out.stop != "" {
		t.Fatalf("settleParallel = %+v", out)
	}
	ref := preservedPrefix + d.RunRequest.RunID
	if got := runGit(t, f.root, "show", ref+":parallel-work.txt"); got != "kept on branch" {
		t.Fatalf("preserved ref %s parallel-work.txt = %q, want %q", ref, got, "kept on branch")
	}
}

func TestReturnToWorkerKeepsLiveEditsOnRetainedSession(t *testing.T) {
	t.Parallel()
	f, l, d, rec := savedFixture(t)
	ctx := context.Background()
	declareWorkerResumeFixture(t, l)
	seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "11111111-1111-4111-8111-111111111111", runGit(t, f.root, "rev-parse", TrunkRef))
	target := l.laneTarget(d.LaneID)
	writeForkFile(t, filepath.Join(target, "live.txt"), "live uncommitted edit\n")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	obs := Obstacle{
		Kind:   ObstacleTrunk,
		Fields: map[string]string{"CHECKS": "not a valid check id", "BASE": base},
	}
	out, handled := l.routeObstacle(ctx, d, *d.RunRequest, d.LaneID, "tick-1", base, obs, &LoopResult{})
	if !handled || out.err != nil || out.stop != "" {
		t.Fatalf("routeObstacle = (stop:%q err:%v, %v)", out.stop, out.err, handled)
	}
	ref := preservedPrefix + rec.RunID
	if got := runGit(t, f.root, "show", ref+":live.txt"); got != "live uncommitted edit" {
		t.Fatalf("preserved ref %s live.txt = %q, want %q", ref, got, "live uncommitted edit")
	}
	gotLive, err := os.ReadFile(filepath.Join(target, "live.txt"))
	if err != nil {
		t.Fatalf("reading live.txt after returnToWorker: %v", err)
	}
	if string(gotLive) != "live uncommitted edit\n" {
		t.Fatalf("live.txt = %q, want %q", string(gotLive), "live uncommitted edit\n")
	}
}

func TestFinishedRunCannotBeSettledTwiceAcrossConcurrentOrConsecutivePasses(t *testing.T) {
	t.Parallel()
	t.Run("concurrent-claims-and-applyPlan", func(t *testing.T) {
		f, l, d, _ := savedFixture(t)
		ctx := context.Background()
		base := runGit(t, f.root, "rev-parse", TrunkRef)

		// Plan ActionSettle before any claim is recorded.
		settlePlan := mustPlan(t, l)[0]
		if settlePlan.decision.Action != ActionSettle {
			t.Fatalf("planned = %+v, want ActionSettle", settlePlan.decision)
		}

		// Two concurrent claimWorkerSettlement calls race for the same finished run;
		// only one may succeed.
		const workers = 2
		var wg sync.WaitGroup
		wg.Add(workers)
		claimedCount := 0
		var mu sync.Mutex
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				c, err := l.claimWorkerSettlement(ctx, d.ItemID, d.RunRequest.RunID, l.cfg.Now())
				if err != nil {
					t.Errorf("claimWorkerSettlement: %v", err)
					return
				}
				if c.claimed {
					mu.Lock()
					claimedCount++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if claimedCount != 1 {
			t.Fatalf("concurrent claimWorkerSettlement succeeded %d times, want 1", claimedCount)
		}

		// A competing pass trying to apply its pre-planned ActionSettle must decline.
		applied, _, err := l.applyPlan(ctx, settlePlan, base, l.cfg.Now())
		if err != nil {
			t.Fatalf("applyPlan: %v", err)
		}
		if applied {
			t.Fatal("applyPlan applied ActionSettle after claimWorkerSettlement already claimed the run")
		}

		// Even if the lane is marked released while an examiner owns the run,
		// planning and applyPlan must not schedule or apply a second ActionSettle.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, candidateLaneKind, d.RunRequest.RunID, candidateLane{
				Candidate: Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID},
				Released:  true,
			}, l.cfg.Now())
		})
		fixtureRead(t, f, func(r *store.Reader) error {
			_, byRun, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			planned, err := pendingDecisionExcept(r, byRun[d.RunRequest.RunID], l.cfg.Now(), nil, nil, l.cfg.Policy, nil, 0, "", "", false)
			if err != nil {
				return err
			}
			if planned.Action == ActionSettle {
				t.Fatalf("pendingDecisionExcept planned ActionSettle while examiner owns run: %+v", planned)
			}
			return nil
		})
		applied, _, err = l.applyPlan(ctx, settlePlan, base, l.cfg.Now())
		if err != nil {
			t.Fatalf("applyPlan after candidateLaneKind: %v", err)
		}
		if applied {
			t.Fatal("applyPlan applied ActionSettle while examiner owned run")
		}
	})

	t.Run("consecutive-passes", func(t *testing.T) {
		f, l, d, rec := savedFixture(t)
		ctx := context.Background()
		base := runGit(t, f.root, "rev-parse", TrunkRef)

		// First settlement pass settles the finished run and preserves its work.
		out := l.settle(ctx, d, rec, "RESULT: done\n", base, "tick-1", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if out.err != nil || out.stop != "" {
			t.Fatalf("first settle: %+v", out)
		}

		// Second consecutive settlement pass must not re-settle, re-preserve, or fault-hold.
		out = l.settle(ctx, d, rec, "RESULT: done\n", base, "tick-2", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if out.err != nil || out.stop != "" {
			t.Fatalf("second settle: %+v", out)
		}

		claim, err := l.claimWorkerSettlement(ctx, d.ItemID, d.RunRequest.RunID, l.cfg.Now())
		if err != nil {
			t.Fatalf("claimWorkerSettlement after settle: %v", err)
		}
		if claim.claimed {
			t.Fatal("claimWorkerSettlement claimed already-settled run on consecutive pass")
		}

		for _, p := range mustPlan(t, l) {
			if p.decision.Action == ActionSettle && p.decision.RunRequest != nil && p.decision.RunRequest.RunID == d.RunRequest.RunID {
				t.Fatalf("consecutive pass planned ActionSettle for already-settled run: %+v", p.decision)
			}
		}

		fixtureRead(t, f, func(r *store.Reader) error {
			var preservedCount, examinedCount int
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, workPreservedKind, d.RunRequest.RunID).Scan(&preservedCount); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, examinationDoneKind, d.RunRequest.RunID).Scan(&examinedCount); err != nil {
				return err
			}
			if preservedCount != 1 {
				t.Fatalf("workPreservedKind count = %d, want 1", preservedCount)
			}
			if examinedCount != 1 {
				t.Fatalf("examinationDoneKind count = %d, want 1", examinedCount)
			}
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, ok := faults[d.ItemID]; ok {
				t.Fatalf("unexpected item fault after consecutive settle: %+v", fault)
			}
			return nil
		})
	})
}
