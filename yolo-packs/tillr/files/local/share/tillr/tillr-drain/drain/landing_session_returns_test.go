package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConflictRepairRefusesMovedCheckout(t *testing.T) {
	_, l, d, _ := savedFixture(t)
	target := l.laneTarget(d.LaneID)
	base := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
	runGit(t, target, "add", "base.txt")
	runGit(t, target, "commit", "-qm", "candidate")
	candidateHead := runGit(t, target, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(target, "base.txt"), "new owner\n")
	runGit(t, target, "add", "base.txt")
	runGit(t, target, "commit", "-qm", "later commit")
	later := runGit(t, target, "rev-parse", "HEAD")
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Worktree: target, BaseSHA: base, HeadSHA: candidateHead, WorkerHeadSHA: base, Request: d.RunRequest}
	_, _, err := l.conflictFix(context.Background(), c, LandOutcome{ConflictPaths: []string{"CONFLICT: base.txt"}}, &LoopResult{}, &PassTiming{})
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("moved branch not held: %v", err)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != later {
		t.Fatalf("moved branch overwritten: %s", got)
	}
	// A retry may name the exact reset its earlier repair recorded. That
	// authorizes preserving the current head and resetting to trunk.
	if _, _, err := l.conflictFix(context.Background(), c, LandOutcome{ConflictPaths: []string{"CONFLICT: base.txt"}}, &LoopResult{}, &PassTiming{}, later); err != nil {
		t.Fatalf("recorded repair reset refused: %v", err)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != base {
		t.Fatalf("checkout after authorized reset = %s, want trunk %s", got, base)
	}
	if got := runGit(t, l.cfg.Root, "rev-parse", preservedPrefix+c.RunID+"^1"); got != later {
		t.Fatalf("authorized reset preserved %s, want %s", got, later)
	}
}

func TestRetainedLaneGoesToMatchingReturnedWorker(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	declareWorkerResumeFixture(t, l)
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	dir := l.laneDirPath("lane-1")
	ids := []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"}
	runs := []string{}
	for i, itemID := range []string{"item-a", "item-b"} {
		p := decisionFor(t, l, itemID)
		writeForkFile(t, filepath.Join(dir, SessionIDFile), ids[i]+"\n")
		writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
		finishRefused(t, f, l, p, RefusalGate, "old failure", "unit", itemID+" failed")
		runs = append(runs, p.decision.RunRequest.RunID)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateLanded, itemID)
			return err
		})
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i, itemID := range []string{"item-a", "item-b"} {
			if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateInQueue, itemID); err != nil {
				return err
			}
			s := &WorkerSession{SessionID: ids[i], LaneID: "lane-1", LaneDir: dir, BaseSHA: base, Backend: "fixture", Route: l.cfg.Policy.Request(itemID, "lane-1", runs[i], "fixture").Route()}
			if err := appendEffect(tx, RefusalKind, runs[i], refusalPayload{Step: RefusalReverted, ItemID: itemID, WorkerSession: s, Detail: itemID + " reverted"}, l.cfg.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	plans := mustPlan(t, l)
	decisions := map[string]Decision{}
	for _, p := range plans {
		decisions[p.decision.ItemID] = p.decision
	}
	a, b := decisions["item-a"], decisions["item-b"]
	if a.Action != ActionDispatch || a.LaneID != "lane-2" || a.WorkerSessionReason != "lane-unavailable" {
		t.Fatalf("stale worker: %+v", a)
	}
	if b.Action != ActionDispatch || b.LaneID != "lane-1" || b.WorkerSessionReason != "resumed-worker" {
		t.Fatalf("matching worker: %+v", b)
	}
}

func TestRetainedLaneReservationCannotBeStolen(t *testing.T) {
	t.Parallel()
	lanes := []string{"lane-1", "lane-2"}
	p := &planner{Tick: Pass{AvailableLanes: &lanes}, Held: map[string]bool{}, Assigned: map[string]bool{}, WorkerLanes: map[string]string{"lane-1": "item-b"}}
	if p.RetainedLaneFreeFor("lane-1", "item-a") || !p.RetainedLaneFreeFor("lane-1", "item-b") {
		t.Fatal("another returned item took the owner session's lane")
	}
	if lane, ok := p.FreeLane(); !ok || lane != "lane-2" {
		t.Fatalf("fresh fallback: %s %v", lane, ok)
	}
}

func TestConflictWithoutRunSnapshotDoesNotBorrowLaneSession(t *testing.T) {
	f, l, first, _ := returnedSessionFixture(t, RefusalGate)
	if err := os.Remove(filepath.Join(RunDir(f.root, first.decision.RunRequest.RunID), SessionIDFile)); err != nil {
		t.Fatal(err)
	}
	c := Candidate{ItemID: "item-a", RunID: first.decision.RunRequest.RunID, LaneID: first.decision.LaneID}
	worker, err := l.captureLandedWorkerSession(context.Background(), c)
	if !errors.Is(err, errItemFaultHeld) || worker != nil {
		t.Fatalf("missing run snapshot borrowed lane or did not hold: %+v %v", worker, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; !ok || f.Reason != ReasonCandidateRecordIncomplete {
			t.Fatalf("expected candidate-record-incomplete hold, got (%v, %+v)", ok, f)
		}
		return nil
	})
}

// A landing's snapshot is taken before the lane is released, not from whichever
// item happens to use that lane when the rolling suite finds the regression.
func TestConflictReturnsToWorkerThreeTimesOnItsBranch(t *testing.T) {
	f, l := designSeatFixture(t)
	declareWorkerResumeFixture(t, l)
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt"]' WHERE item_id='item-a'`)
		return err
	})
	p := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := p.decision.LaneID
	dir := l.laneDirPath(lane)
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
	target := l.laneTarget(lane)
	writeForkFile(t, filepath.Join(target, "candidate.txt"), "candidate\n")
	runGit(t, target, "add", "candidate.txt")
	runGit(t, target, "commit", "-qm", "candidate")
	head := runGit(t, target, "rev-parse", "HEAD")
	// Simulate the loop's prepared retirement commit above the worker's head.
	writeForkFile(t, filepath.Join(target, "retirement.txt"), "loop preparation\n")
	runGit(t, target, "add", "retirement.txt")
	runGit(t, target, "commit", "-qm", "retirement")
	prepared := runGit(t, target, "rev-parse", "HEAD")
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	for i := 0; i < 3; i++ {
		var d Decision
		if i == 0 {
			ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
			if err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
			d = p.decision
			seedRunRecordFiles(t, f.root, l.laneDirPath(lane), d.RunRequest.RunID, "", base)
		} else {
			d = applyReturnedTurn(t, l, p, base)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return applyTerminal(tx, run.Record{RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: lane, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), EndCause: run.EndNormalExit})
		})
		c := Candidate{ItemID: "item-a", LaneID: lane, RunID: d.RunRequest.RunID, Worktree: target, BaseSHA: base, HeadSHA: head}
		if i == 0 {
			c.HeadSHA, c.WorkerHeadSHA = prepared, head
		}
		var err error
		c.WorkerSession, err = l.captureWorkerSession(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		path := fmt.Sprintf("conflict-%d.txt", i)
		callID := fmt.Sprintf("call-%d", i)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendLandingCallEvent(tx, callOffered, callID, landingCall{landingOffer: landingOffer{CallID: callID, Commit: head, Base: base}, ItemID: c.ItemID, RunID: c.RunID}, l.cfg.Now())
		})
		outcome := LandOutcome{ConflictPaths: []string{"CONFLICT (content): Merge conflict in " + path}}
		if err := l.recordConflict(context.Background(), c, outcome, "", fmt.Sprintf("distinct-%d", i), false); err != nil {
			t.Fatal(err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			var raw []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=?`, callAnswered, callID).Scan(&raw); err != nil {
				return err
			}
			var answer landingAnswer
			if err := json.Unmarshal(raw, &answer); err != nil {
				return err
			}
			if answer.Kind != "conflict" || !strings.Contains(answer.Text, path) {
				t.Fatalf("conflict answer: %+v", answer)
			}
			return nil
		})
		if err := l.markExamined(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		if stop := l.abandon(context.Background(), lane, d.RunRequest.RunID, c.HeadSHA); stop != "" {
			t.Fatal(stop)
		}
		if c := itemConflict(t, f); c.ConflictID != "" {
			t.Fatalf("conflict %d raised a hold: %+v", i, c)
		}
		p = mustPlan(t, l)[0]
		if p.decision.Action != ActionDispatch || p.decision.WorkerSessionReason != "resumed-worker" || !p.decision.RunRequest.SessionTurn {
			t.Fatalf("return %d: %+v", i, p.decision)
		}
		if p.decision.Returned == nil || p.decision.Returned.Cause != RefusalConflict {
			t.Fatalf("return %d missing conflict cause: %+v", i, p.decision.Returned)
		}
		if !strings.Contains(p.decision.RunRequest.ResumePrompt, path) {
			t.Fatalf("missing path %s: %s", path, p.decision.RunRequest.ResumePrompt)
		}
		wantHead := head
		if i > 0 {
			// A returned RefusalConflict turn stages on a trunk-reset checkout
			// (spec.Continue == false) while continuing the worker's conversation.
			wantHead = base
		}
		if got := runGit(t, target, "rev-parse", "HEAD"); got != wantHead {
			t.Fatalf("return %d checkout = %s, want %s", i, got, wantHead)
		}
	}
	// The third returned dispatch is staged too, reset to trunk while resuming the conversation.
	d := applyReturnedTurn(t, l, p, base)
	if !strings.Contains(d.RunRequest.ResumePrompt, "conflict-2.txt") {
		t.Fatal(d.RunRequest.ResumePrompt)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != base {
		t.Fatalf("staging did not reset checkout to trunk %s: got %s", base, got)
	}
}

// Failure case: lane-unavailable and seat-changed select a fresh session, while a
// mismatched or lost worker session holds as session-lost.
