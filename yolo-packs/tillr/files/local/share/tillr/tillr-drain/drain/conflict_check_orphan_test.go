package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const orphanCheckRunID = "run-item-a-a2-n1"

// orphanCheck describes the state a passed conflict-answer check leaves when the lane has lost
// its pending candidate (conflict-check-pass-lost-candidate.md, D-CCPL4).
type orphanCheck struct {
	verdict    string // the check run's verdict file; empty means a settled pass
	outcome    string // the check node's node_runs outcome; empty means passed
	receipt    bool   // a final landed receipt for the check run
	conflict   func(*item.Conflict)
	leaseLane  bool // the examination's no-expiry lease is held on lane-1
	priorFault bool
	badDoc     bool // the item's block has no title, so syncing the answer's definition fails
}

const orphanPassVerdict = `{"verdict":"pass","read_paths":[],"contradictions":[]}`

func newOrphanCheck(t *testing.T, o orphanCheck) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l := designConflictFixture(t)
	if !o.badDoc {
		writeForkFile(t, filepath.Join(f.root, "briefs", "item-a.md"), "## Add the first thing\n\nAdd the first thing to the tree.\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the first criterion of item-a\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "a titled block for item-a")
	}
	if o.verdict == "" {
		o.verdict = orphanPassVerdict
	}
	if o.outcome == "" {
		o.outcome = "passed"
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID: orphanCheckRunID, ItemID: "item-a", LaneID: "lane-1", Backend: "designer",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: "2026-12-05T01:15:00Z", FinishedAt: "2026-12-05T01:18:56Z",
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',2,'check',?,?)`, orphanCheckRunID, o.outcome); err != nil {
			return err
		}
		if o.receipt {
			if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('land-check','item-a',?,'v','landed','base1','head1','t0','t1',1)`, orphanCheckRunID); err != nil {
				return err
			}
		}
		if o.leaseLane {
			if _, err := run.LeaseLane(tx, "lane-1", orphanCheckRunID, nil, l.cfg.Now()); err != nil {
				return err
			}
		}
		c := item.Conflict{
			ConflictID: "conflict-run-item-a-a1", ItemID: "item-a", RunID: "run-item-a-a1",
			BodyRef: "briefs/item-a.md", Text: "needs design",
			Status: "awaiting", WaitingOn: "design", DesignRunID: orphanCheckRunID,
		}
		if o.conflict != nil {
			o.conflict(&c)
		}
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	if o.priorFault {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return l.holdItemFaultTx(tx, Candidate{ItemID: "item-a", RunID: "run-item-a-a1", LaneID: "lane-1"}, ReasonSettleFailed, "unrelated")
		})
	}
	dir := nodeOutputsDir(f.root, orphanCheckRunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "verdict"), []byte(o.verdict), 0o644); err != nil {
		t.Fatal(err)
	}
	return f, l
}

func orphanConflict(t *testing.T, f refusalLoopFixture) item.Conflict {
	t.Helper()
	var c item.Conflict
	fixtureRead(t, f, func(r *store.Reader) error {
		all, err := item.ReadConflicts(r)
		c = all["item-a"]
		return err
	})
	return c
}

func orphanCount(t *testing.T, f refusalLoopFixture, query string, args ...any) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error { return r.QueryRow(query, args...).Scan(&n) })
	return n
}

func orphanRearmed(t *testing.T, f refusalLoopFixture) int {
	return orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_type='item' AND object_id='item-a'`, conflictCheckRearmedKind)
}

func orphanFault(t *testing.T, f refusalLoopFixture) (ItemFault, bool) {
	t.Helper()
	var fault ItemFault
	var ok bool
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		fault, ok = faults["item-a"]
		return err
	})
	return fault, ok
}

func finishOrphanRecoveryCheck(t *testing.T, f refusalLoopFixture, l *Loop, runID string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{
			RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "designer",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: "2026-12-05T01:25:00Z", FinishedAt: "2026-12-05T01:28:56Z",
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',3,'check',?,'passed')`, runID); err != nil {
			return err
		}
		conflicts, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		c := conflicts["item-a"]
		c.Status, c.WaitingOn, c.DesignRunID = "awaiting", "design", runID
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	dir := nodeOutputsDir(f.root, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "verdict"), []byte(orphanPassVerdict), 0o644); err != nil {
		t.Fatal(err)
	}
}

// reconcileAcrossRestart runs one reconcile pass, then a second Loop on the same store.
func reconcileAcrossRestart(t *testing.T, f refusalLoopFixture, l *Loop) *Loop {
	t.Helper()
	ctx := context.Background()
	if err := l.reconcileOrphanedConflictChecks(ctx, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("reconcileOrphanedConflictChecks: %v", err)
	}
	restarted := f.loop(t, &recordingSteps{}, &itemContentStager{root: f.root, laneRoot: f.laneRoot})
	restarted.cfg.Policy = l.cfg.Policy
	if err := restarted.reconcileOrphanedConflictChecks(ctx, restarted.cfg.Now().UTC()); err != nil {
		t.Fatalf("reconcileOrphanedConflictChecks after restart: %v", err)
	}
	return restarted
}

func TestReconcileOrphanedConflictChecksReleasesReadBeforeVerdictIO(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{})
	now := time.Date(2026, 12, 5, 1, 20, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	if err := l.refreshSession(context.Background(), now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	old := orphanedConflictVerdictPass
	orphanedConflictVerdictPass = func(l *Loop, runID string) bool {
		once.Do(func() { close(entered) })
		<-release
		return old(l, runID)
	}
	defer func() { orphanedConflictVerdictPass = old }()

	var cycles []store.Checkpointed
	l.checkpointed = func(c store.Checkpointed) { cycles = append(cycles, c) }
	done := make(chan error, 1)
	go func() {
		done <- l.reconcileOrphanedConflictChecks(context.Background(), now)
	}()
	select {
	case <-entered:
	case <-time.After(hangGuard):
		t.Fatal("reconcile never reached verdict I/O")
	}
	writeMetaFrameForTest(t, f.storePath, "orphan-verdict-read-scope")
	now = now.Add(CheckpointInterval)
	if err := l.checkpointIfDue(context.Background()); err != nil {
		close(release)
		t.Fatalf("checkpointIfDue: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("reconcileOrphanedConflictChecks: %v", err)
	}
	if len(cycles) != 1 || !cycles[0].Restarted || cycles[0].FenceTimedOut {
		t.Fatalf("checkpoint cycles = %+v, want one restart without a read fence timeout", cycles)
	}
}

func TestOrphanedConflictCheckWedgeWithoutReconcile(t *testing.T) {
	f, _ := newOrphanCheck(t, orphanCheck{})
	fixtureRead(t, f, func(r *store.Reader) error {
		if _, err := recoveryWork(r, orphanCheckRunID); err == nil || !strings.Contains(err.Error(), "has no pending candidate in its lane") {
			t.Fatalf("recoveryWork error = %v, want no pending candidate", err)
		}
		return nil
	})
}

func TestOrphanedConflictCheckNoReceiptRaisesAgainAcrossRestart(t *testing.T) {
	for _, withRefusal := range []bool{false, true} {
		f, l := newOrphanCheck(t, orphanCheck{leaseLane: true})
		if withRefusal {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,reason,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('land-refused','item-a',?,'v','refused','already-on-trunk','b','h','t','t',1)`, orphanCheckRunID)
				return err
			})
		}
		l = reconcileAcrossRestart(t, f, l)
		c := orphanConflict(t, f)
		wantOrigin := ""
		if withRefusal {
			wantOrigin = orphanCheckRunID
		}
		if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != wantOrigin {
			t.Fatalf("conflict = %s/%s/%q, want raised on design with origin %q", c.Status, c.WaitingOn, c.DesignRunID, wantOrigin)
		}
		if n := orphanRearmed(t, f); n != 1 {
			t.Fatalf("rearmed events = %d, want 1", n)
		}
		if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, examinationDoneKind, orphanCheckRunID); n != 1 {
			t.Fatalf("examined effects = %d, want 1", n)
		}
		if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, laneReleasedKind, orphanCheckRunID); n != 1 {
			t.Fatalf("lane-released effects = %d, want 1", n)
		}
		if n := orphanCount(t, f, `SELECT COUNT(*) FROM lanes WHERE lane_id='lane-1' AND run_id IS NOT NULL`); n != 0 {
			t.Fatalf("lane-1 is still leased")
		}
		if d := planFor(t, l, "item-a"); d.Action != ActionDispatch || d.BlockConflict == nil {
			t.Fatalf("plan = %s/%s, want the design seat dispatched with the conflict", d.Action, d.Reason)
		}
	}
}

func TestOrphanedConflictCheckPreservesPlanFenceRefusalAndCandidate(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{leaseLane: true})
	candidateBase := runGit(t, f.root, "rev-parse", TrunkRef)
	candidateHead := candidateBase
	const detail = `plan-task-invalid: docs/design/custom-flows-live-e2e-bench-plan.md:396 (Task cfb2b): After names "cfb5; the Wands half also needs cfb0e", which is neither a task of this plan nor an item id`
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, RefusalKind, orphanCheckRunID, refusalPayload{
			Step: RefusalFence, ItemID: "item-a", LaneID: "lane-1", Detail: detail,
			BaseSHA: candidateBase, HeadSHA: candidateHead,
			WorkerSession: &flowgraph.WorkerSession{RunID: orphanCheckRunID, LaneID: "lane-1", BaseSHA: candidateBase, HeadSHA: candidateHead},
		}, l.cfg.Now())
	})
	l = reconcileAcrossRestart(t, f, l)
	if err := l.pin(context.Background(), orphanCheckRunID, candidateHead); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(orphanCheckRunID)); got != candidateHead {
		t.Fatalf("pin = %s, want %s", got, candidateHead)
	}
	c := orphanConflict(t, f)
	if c.Status != "raised" || !strings.Contains(c.Text, "step=fence") || !strings.Contains(c.Text, detail) {
		t.Fatalf("recovered conflict = %+v, want exact fence refusal %q", c, detail)
	}
	var eventDetail, refusalStep string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'),''), COALESCE(json_extract(payload,'$.refusal_step'),'') FROM events WHERE kind=? AND object_id='item-a' ORDER BY seq DESC LIMIT 1`, conflictCheckRearmedKind).Scan(&eventDetail, &refusalStep)
	})
	if refusalStep != RefusalFence || eventDetail != detail {
		t.Fatalf("rearmed refusal = step %q detail %q, want %q %q", refusalStep, eventDetail, RefusalFence, detail)
	}
	if c.DesignRunID != orphanCheckRunID {
		t.Fatalf("recovered conflict origin = %q, want candidate-producing run %q", c.DesignRunID, orphanCheckRunID)
	}
	work := &pendingWork{Decision: Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: orphanCheckRunID, Backend: "fixture"}}}
	next := Decision{ItemID: "item-a", LaneID: "lane-1", BlockConflict: &c, RunRequest: &run.Request{RunID: "run-item-a-a3-n1", Backend: "fixture"}}
	l.actors.Active.Store(true)
	base := ""
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.prepareDesignContinuation(context.Background(), tx.Reader(), &next, work, &base)
	})
	if next.DesignContinuationHead != candidateHead || base != candidateBase {
		t.Fatalf("continuation = head %q base %q, want candidate %q on %q", next.DesignContinuationHead, base, candidateHead, candidateBase)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		c := orphanConflict(t, f)
		c.Status, c.WaitingOn, c.DesignRunID = "awaiting", "design", orphanCheckRunID
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	if err := l.reconcileOrphanedConflictChecks(context.Background(), l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	fault, ok := orphanFault(t, f)
	if !ok || fault.Reason != ReasonSettleFailed || !strings.Contains(fault.Detail, "step=fence") || !strings.Contains(fault.Detail, detail) {
		t.Fatalf("recovery fault = %+v (%v), want exact fence refusal %q", fault, ok, detail)
	}
}

func TestOrphanedConflictCheckPreservesLandFenceRefusalDetail(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{leaseLane: true})
	const outsidePath = "tools/other/outside.go"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,reason,base_sha,head_sha,trunk_before,trunk_after,conflict_paths,event_seq) VALUES('land-fence','item-a',?,'v','refused','scope-violation','b','h','t','t','["tools/other/outside.go"]',1)`, orphanCheckRunID)
		return err
	})
	l = reconcileAcrossRestart(t, f, l)
	c := orphanConflict(t, f)
	if c.Status != "raised" || !strings.Contains(c.Text, "scope-violation") || !strings.Contains(c.Text, outsidePath) {
		t.Fatalf("recovered conflict = %+v, want preserved scope-violation for %s", c, outsidePath)
	}
	var eventDetail string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'),'') FROM events WHERE kind=? AND object_id='item-a' ORDER BY seq DESC LIMIT 1`, conflictCheckRearmedKind).Scan(&eventDetail)
	})
	if !strings.Contains(eventDetail, "scope-violation") || !strings.Contains(eventDetail, outsidePath) {
		t.Fatalf("rearmed detail = %q, want land fence reason and %s", eventDetail, outsidePath)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		c := orphanConflict(t, f)
		c.Status, c.WaitingOn, c.DesignRunID = "awaiting", "design", orphanCheckRunID
		return item.RecordConflict(tx, c, l.cfg.Now())
	})
	reconcileAcrossRestart(t, f, l)
	fault, ok := orphanFault(t, f)
	if !ok || fault.Reason != ReasonSettleFailed || !strings.Contains(fault.Detail, "scope-violation") || !strings.Contains(fault.Detail, outsidePath) {
		t.Fatalf("recovery fault = %+v (%v), want preserved land fence refusal", fault, ok)
	}
}

// A conflict-check candidate refused at fence keeps its committed head under the run pin before
// any lane reset, so the answer stays discoverable for recovery.
func TestFenceRefusedConflictCheckCandidateStaysPinned(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{leaseLane: true})
	head := runGit(t, f.root, "rev-parse", "--verify", "HEAD^{commit}")
	pinRef := "refs/tillr/runs/" + orphanCheckRunID
	if out, err := runGitOutput(f.root, "rev-parse", "--verify", "--quiet", pinRef); err == nil {
		t.Fatalf("run %s already pinned at %s before the refusal", orphanCheckRunID, out)
	}
	c := orphanConflict(t, f)
	ctx := context.Background()
	if err := l.refuse(ctx, Candidate{ItemID: "item-a", RunID: orphanCheckRunID, LaneID: "lane-1", BaseSHA: head, HeadSHA: head, BlockConflict: &c, RefusalDetail: "plan-task-invalid: Task cfb2b names no task"}, &LoopResult{}, RefusalFence); err != nil {
		t.Fatalf("refuse: %v", err)
	}
	if pinned := runGit(t, f.root, "rev-parse", "--verify", pinRef+"^{commit}"); pinned != head {
		t.Fatalf("run pin = %s, want the refused candidate head %s", pinned, head)
	}
}

func TestOrphanedConflictCheckLandedReceiptSettles(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true})
	reconcileAcrossRestart(t, f, l)
	c := orphanConflict(t, f)
	if c.Status != "answered" || c.WaitingOn != "build" || c.AnswerHead != "head1" || c.DesignBranchHeadSHA != "" {
		t.Fatalf("conflict = %s/%s answer %q branch %q, want answered on build at head1", c.Status, c.WaitingOn, c.AnswerHead, c.DesignBranchHeadSHA)
	}
	if n := orphanRearmed(t, f); n != 0 {
		t.Fatalf("rearmed events = %d, want 0", n)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, examinationDoneKind, orphanCheckRunID); n != 1 {
		t.Fatalf("examined effects = %d, want 1", n)
	}
}

func TestOrphanedConflictCheckLandedQuestionPublishesOwnerQuestion(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true, conflict: func(c *item.Conflict) { c.QuestionRef, c.QuestionRunID = "item-a#q1", "run-item-a-a1" }})
	l = reconcileAcrossRestart(t, f, l)
	c := orphanConflict(t, f)
	if c.Status != "question" || c.WaitingOn != "owner" || c.QuestionHead != "head1" || c.AnswerHead != "" || c.AnswerDetail != "" {
		t.Fatalf("conflict = %+v, want a published owner question at head1", c)
	}
	if d := planFor(t, l, "item-a"); d.Reason != ReasonQuestionOpen {
		t.Fatalf("plan reason = %s, want question-open", d.Reason)
	}
}

func TestOrphanedConflictCheckTriageWithObjectorHeadRaisesTrunkReadingUnknown(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true, conflict: func(c *item.Conflict) { c.TriageVersion = "v1"; c.ObjectorHeadSHA = "obj" }})
	reconcileAcrossRestart(t, f, l)
	if c := orphanConflict(t, f); c.Status != "raised" || c.DesignRunID != "" {
		t.Fatalf("conflict = %s design run %q, want raised", c.Status, c.DesignRunID)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.cause')='trunk-reading-unknown'`, conflictCheckRearmedKind); n != 1 {
		t.Fatalf("trunk-reading-unknown events = %d, want 1", n)
	}
}

func TestOrphanedConflictCheckTriageWithoutObjectorHeadSettles(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true, conflict: func(c *item.Conflict) { c.TriageVersion = "v1" }})
	reconcileAcrossRestart(t, f, l)
	if c := orphanConflict(t, f); c.Status != "answered" || c.WaitingOn != "build" {
		t.Fatalf("conflict = %s/%s, want answered on build", c.Status, c.WaitingOn)
	}
}

func TestOrphanedConflictCheckEarlyCutBranchHoldIsLeftAlone(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true, conflict: func(c *item.Conflict) { c.DesignBranchHeadSHA = "branch" }})
	reconcileAcrossRestart(t, f, l)
	if c := orphanConflict(t, f); c.Status != "awaiting" || c.DesignBranchHeadSHA != "branch" {
		t.Fatalf("conflict = %s branch %q, want unchanged", c.Status, c.DesignBranchHeadSHA)
	}
}

func TestOrphanedConflictCheckFiledRequestWithoutStatementRaisesNoStatement(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true, conflict: func(c *item.Conflict) { c.BodyRef = "" }})
	reconcileAcrossRestart(t, f, l)
	if c := orphanConflict(t, f); c.Status != "raised" {
		t.Fatalf("conflict status = %s, want raised", c.Status)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.cause')='no-statement'`, conflictCheckRearmedKind); n != 1 {
		t.Fatalf("no-statement events = %d, want 1", n)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM request_amendments`); n != 0 {
		t.Fatalf("amendments = %d, want 0", n)
	}
}

func TestOrphanedConflictCheckAlreadyDoneRecordAndForeignLease(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, examinationDoneKind, orphanCheckRunID, struct{}{}, l.cfg.Now()); err != nil {
			return err
		}
		_, err := run.LeaseLane(tx, "lane-1", "run-other", nil, l.cfg.Now())
		return err
	})
	reconcileAcrossRestart(t, f, l)
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, examinationDoneKind, orphanCheckRunID); n != 1 {
		t.Fatalf("examined effects = %d, want 1", n)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=?`, laneReleasedKind); n != 0 {
		t.Fatalf("lane-released effects = %d, want 0 for a lane leased to another run", n)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM lanes WHERE lane_id='lane-1' AND run_id='run-other'`); n != 1 {
		t.Fatalf("the other run's lease was released")
	}
	if c := orphanConflict(t, f); c.Status != "raised" {
		t.Fatalf("conflict status = %s, want raised", c.Status)
	}
}

func TestOrphanedConflictCheckRepeatHoldsOnceAndRetryClearsIt(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{})
	l = reconcileAcrossRestart(t, f, l)
	firstRecovery := planFor(t, l, "item-a")
	if firstRecovery.Action != ActionDispatch || firstRecovery.BlockConflict == nil || firstRecovery.BlockConflict.ConflictID != "conflict-run-item-a-a1" {
		t.Fatalf("first recovery plan = %+v, want one conflict dispatch", firstRecovery)
	}

	// A fresh restart run loses the same conflict's candidate too. The planner and
	// reconciler must stop this second generation by its conflict and run identity,
	// rather than dispatching a third identical recovery.
	secondCheckRunID := firstRecovery.RunRequest.RunID
	if secondCheckRunID == orphanCheckRunID {
		t.Fatalf("recovery reused the orphaned run ID %q", secondCheckRunID)
	}
	finishOrphanRecoveryCheck(t, f, l, secondCheckRunID)
	l = reconcileAcrossRestart(t, f, l)
	fault, ok := orphanFault(t, f)
	if !ok || fault.Reason != ReasonSettleFailed || fault.RunID != secondCheckRunID || !strings.Contains(fault.Detail, retryCommand("item-a", secondCheckRunID, "")) {
		t.Fatalf("fault = %+v (%v), want settle-failed naming the second check run and its retry command", fault, ok)
	}
	if c := orphanConflict(t, f); c.Status != "awaiting" || c.DesignRunID != secondCheckRunID {
		t.Fatalf("conflict = %s run %q, want awaiting on the second check run", c.Status, c.DesignRunID)
	}
	stopped := planFor(t, l, "item-a")
	if stopped.Action != ActionHold || stopped.Reason != ReasonSettleFailed || stopped.SupersedesRunID != secondCheckRunID || stopped.ConflictID != "conflict-run-item-a-a1" || stopped.BlockConflict == nil || stopped.BlockConflict.DesignRunID != secondCheckRunID {
		t.Fatalf("second loss plan = %+v, want hold naming conflict and missing candidate", stopped)
	}
	before := orphanCount(t, f, `SELECT COUNT(*) FROM events`)
	reconcileAcrossRestart(t, f, l)
	if after := orphanCount(t, f, `SELECT COUNT(*) FROM events`); after != before {
		t.Fatalf("events grew %d -> %d across a pass and a restart while the hold stands", before, after)
	}
	if again := planFor(t, l, "item-a"); again.Action != ActionHold || again.Reason != ReasonSettleFailed {
		t.Fatalf("third planner pass = %+v, want the second-loss hold", again)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := desk.AuthorizeDesignRetry(context.Background(), tx, runhistory.RetryRequest{ItemID: "item-a", RunID: secondCheckRunID, By: "op", Why: "retry"}, l.cfg.Now(), refuseTerminalItem, nil, "")
		return err
	})
	if c := orphanConflict(t, f); c.Status != "raised" {
		t.Fatalf("conflict status after retry = %s, want raised", c.Status)
	}
}

func TestOrphanedConflictCheckTriageRepeatRoutesToOwner(t *testing.T) {
	for _, landed := range []bool{false, true} {
		f, l := newOrphanCheck(t, orphanCheck{conflict: func(c *item.Conflict) { c.TriageVersion = "v1" }})
		if landed {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('land-earlier','item-a','run-earlier','v','landed','b','h','t','t',1)`)
				return err
			})
		}
		l = reconcileAcrossRestart(t, f, l)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			c := orphanConflict(t, f)
			c.Status, c.WaitingOn, c.DesignRunID = "awaiting", "design", orphanCheckRunID
			return item.RecordConflict(tx, c, l.cfg.Now())
		})
		reconcileAcrossRestart(t, f, l)
		c := orphanConflict(t, f)
		if c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" || c.DesignRunID != orphanCheckRunID {
			t.Fatalf("conflict = %s/%s run %q, want raised for design naming the check run", c.Status, c.WaitingOn, c.DesignRunID)
		}
		var remedy string
		fixtureRead(t, f, func(r *store.Reader) error { remedy = desk.TriageConflictRemedy(r, "item-a"); return nil })
		if !strings.Contains(c.Text, remedy) || strings.Contains(remedy, "or close") == landed {
			t.Fatalf("conflict text lacks the triage remedy %q (landed=%v)", remedy, landed)
		}
		if _, ok := orphanFault(t, f); ok {
			t.Fatalf("a triage repeat wrote an item fault")
		}
		if d := planFor(t, l, "item-a"); d.Action != ActionDispatch || d.Seat != "design" {
			t.Fatalf("plan = %+v, want design dispatch", d)
		}
	}
}

func TestOrphanedConflictCheckNotASettledPassChangesNothing(t *testing.T) {
	cases := map[string]orphanCheck{
		"contradiction verdict":   {verdict: `{"verdict":"contradiction","read_paths":[],"contradictions":[{"path":"a"}]}`},
		"failed node outcome":     {outcome: "failed"},
		"unknown verdict field":   {verdict: `{"verdict":"pass","read_paths":[],"contradictions":[],"extra":1}`},
		"unrelated active fault":  {priorFault: true},
		"missing verdict content": {verdict: `not json`},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			f, l := newOrphanCheck(t, o)
			before := orphanCount(t, f, `SELECT COUNT(*) FROM events`)
			reconcileAcrossRestart(t, f, l)
			if c := orphanConflict(t, f); c.Status != "awaiting" || c.DesignRunID != orphanCheckRunID {
				t.Fatalf("conflict = %s run %q, want unchanged", c.Status, c.DesignRunID)
			}
			if after := orphanCount(t, f, `SELECT COUNT(*) FROM events`); after != before {
				t.Fatalf("events grew %d -> %d", before, after)
			}
		})
	}
}

func TestOrphanedConflictCheckLeavesActiveRunAlone(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{})
	l.mu.Lock()
	l.active[orphanCheckRunID] = true
	l.mu.Unlock()
	if err := l.reconcileOrphanedConflictChecks(context.Background(), l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if c := orphanConflict(t, f); c.Status != "awaiting" {
		t.Fatalf("an active run's conflict was changed: %s", c.Status)
	}
}

func TestOrphanedConflictCheckDefinitionSyncFailureHoldsAndClosesExamination(t *testing.T) {
	f, l := newOrphanCheck(t, orphanCheck{receipt: true, badDoc: true, leaseLane: true})
	reconcileAcrossRestart(t, f, l)
	fault, ok := orphanFault(t, f)
	if !ok || fault.Reason != ReasonDefinitionSyncFailed {
		t.Fatalf("fault = %+v (%v), want definition-sync-failed", fault, ok)
	}
	if c := orphanConflict(t, f); c.Status != "awaiting" {
		t.Fatalf("conflict status = %s, want awaiting", c.Status)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, examinationDoneKind, orphanCheckRunID); n != 1 {
		t.Fatalf("examined effects = %d, want 1", n)
	}
	if n := orphanCount(t, f, `SELECT COUNT(*) FROM lanes WHERE lane_id='lane-1' AND run_id IS NOT NULL`); n != 0 {
		t.Fatalf("lane-1 is still leased")
	}
}
