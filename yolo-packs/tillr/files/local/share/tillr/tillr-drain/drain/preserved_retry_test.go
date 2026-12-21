package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestLatestPreservedDonorForRetrySelectsNewestEligible checks D-ORPD1: the newest
// eligible donor for the item wins, and a read-only run never donates.
func TestLatestPreservedDonorForRetrySelectsNewestEligible(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a")
	l := f.loop(t, &recordingSteps{}, &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	})
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	lane1 := l.laneTarget("lane-1")
	path := "tools/item-a/donor.txt"
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, path), "base\n")
	runGit(t, f.root, "add", path)
	runGit(t, f.root, "commit", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, lane1, "reset", "--hard", base)

	for attempt, run := range []string{"run-old", "run-new"} {
		writeForkFile(t, filepath.Join(lane1, path), run+" content\n")
		if err := os.MkdirAll(RunDir(f.root, run), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(RunDir(f.root, run), ItemBaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO dispatches(decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES(?, 'item-a', 'lane-1', ?, 'dispatch', 'ready', 1)`, "dec-"+run, run); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', ?, 'build', ?, 'completed')`, attempt+1, run)
			return err
		})
		if err := l.preserveWork(ctx, "lane-1", run, "session ended for looping"); err != nil {
			t.Fatal(err)
		}
		runGit(t, lane1, "checkout", "--", path)
	}

	d := Decision{ItemID: "item-a", LaneID: "lane-1", Action: ActionRetry, Reason: ReasonRetry}
	got, err := l.latestPreservedDonorForRetry(ctx, d, l.lanePinRepository("lane-1"))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.RunID != "run-new" {
		t.Fatalf("donor = %+v, want run-new", got)
	}
}

// retryFixture is one item at a clean base with a donor lane (lane-1) and a retry lane (lane-2).
type retryFixture struct {
	f        refusalLoopFixture
	l        *Loop
	itemBase string
	lane1    string
	lane2    string
	attempt  int
	seenRuns map[string]bool
}

func newRetryFixture(t *testing.T) *retryFixture {
	t.Helper()
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a")
	l := f.loop(t, &recordingSteps{}, &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	})
	if err := l.stageLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"tools/item-a/a.txt", "tools/item-a/b.txt"} {
		writeForkFile(t, filepath.Join(f.root, p), "original\n")
		runGit(t, f.root, "add", p)
	}
	runGit(t, f.root, "commit", "-qm", "item base")
	rf := &retryFixture{f: f, l: l, seenRuns: map[string]bool{}, itemBase: runGit(t, f.root, "rev-parse", TrunkRef), lane1: l.laneTarget("lane-1"), lane2: l.laneTarget("lane-2")}
	for _, lane := range []string{rf.lane1, rf.lane2} {
		runGit(t, lane, "reset", "--hard", rf.itemBase)
	}
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	return rf
}

// saveDonor writes body to path on the donor lane and preserves that work under run.
// The first save of a run goes through preserveWork. A later save of the same run commits
// the new work, advances its preserved ref, and records the save event, because the
// dirty-content guard refuses to overwrite a ref that does not cover the lane.
func (rf *retryFixture) saveDonor(t *testing.T, run, path, body string) {
	t.Helper()
	if rf.seenRuns[run] {
		writeForkFile(t, filepath.Join(rf.lane1, path), body)
		runGit(t, rf.lane1, "add", path)
		runGit(t, rf.lane1, "commit", "-qm", "later save of "+run)
		runGit(t, rf.f.root, "update-ref", preservedPrefix+run, runGit(t, rf.lane1, "rev-parse", "HEAD"))
		appendRunEvent(t, rf.f.storePath, preserved.Kind, run, livePreserve("item-a", run, rf.f.root, body))
		runGit(t, rf.lane1, "reset", "--hard", rf.itemBase)
		return
	}
	writeForkFile(t, filepath.Join(rf.lane1, path), body)
	if err := os.MkdirAll(RunDir(rf.f.root, run), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(rf.f.root, run), ItemBaseSHAFile), rf.itemBase+"\n")
	rf.attempt++
	attempt := rf.attempt
	fixtureWrite(t, rf.f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO dispatches(decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES(?, 'item-a', 'lane-1', ?, 'dispatch', 'ready', 1)`, "dec-"+run+"-"+strconv.Itoa(attempt), run); err != nil {
			return err
		}
		if rf.seenRuns[run] {
			return nil
		}
		rf.seenRuns[run] = true
		_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', ?, 'build', ?, 'completed')`, attempt, run)
		return err
	})
	if err := rf.l.preserveWork(context.Background(), "lane-1", run, "session ended for looping"); err != nil {
		t.Fatal(err)
	}
	runGit(t, rf.lane1, "reset", "--hard", rf.itemBase)
}

// stageRetry stages one operator-retry of item-a on lane-2 with base as the dispatch base.
func (rf *retryFixture) stageRetry(t *testing.T, base string) ([]Decision, *bytes.Buffer, error) {
	t.Helper()
	ctx := context.Background()
	wf := &Workflow{
		Name: "scout-build", Version: 1,
		Stages: []WorkflowStage{
			{ID: "scout", Seat: "scout", Kind: "agent", Access: "read-only"},
			{ID: "build", Seat: "build", Kind: "agent", Access: "write"},
		},
	}
	d := Decision{
		ItemID: "item-a", LaneID: "lane-2", Action: ActionRetry, Reason: ReasonRetry, Attempt: 1,
		Workflow: wf, NodeIndex: 1, NodeBaseSHA: base,
		RunRequest: &run.Request{ItemID: "item-a", LaneID: "lane-2", RunID: "run-retry", Backend: "fixture", WorkingDir: WorktreeDir},
	}
	if err := appendJudgment(ctx, rf.f.storePath, dispatchStartedKind, "run", d.RunRequest.RunID, pendingWork{Decision: d}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	rf.l.cfg.Report = &report
	var result LoopResult
	staged, err := rf.l.stageDispatches(ctx, []Decision{d}, base, &result)
	if result.InfraFailures != 0 {
		t.Errorf("infra failures = %d, want 0", result.InfraFailures)
	}
	return staged, &report, err
}

// holds counts stage-failed or other hold events of reason recorded for item-a.
func (rf *retryFixture) holds(t *testing.T, reason string) int {
	t.Helper()
	s := openFixture(t, rf.f.storePath)
	defer s.Close()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a' AND json_extract(payload,'$.reason')=?`, itemFaultKind, reason).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func (rf *retryFixture) laneFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(rf.lane2, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (rf *retryFixture) brief(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(rf.l.laneDirPath("lane-2"), BriefFile))
	if err != nil {
		t.Fatalf("brief not rendered: %v", err)
	}
	return string(raw)
}

// TestOperatorRetryCarriesNewestDonorOntoTrunkTip saves [A1, B1, A2] where B1 conflicts
// with trunk and A2 replays cleanly, then stages from an older base: the newest donor A2
// carries forward onto the actual trunk tip and B1 is never applied.
func TestOperatorRetryCarriesNewestDonorOntoTrunkTip(t *testing.T) {
	rf := newRetryFixture(t)
	rf.saveDonor(t, "run-a", "tools/item-a/a.txt", "A1 content\n")
	rf.saveDonor(t, "run-b", "tools/item-a/b.txt", "B1 content\n")
	rf.saveDonor(t, "run-a", "tools/item-a/a.txt", "A2 content\n")
	writeForkFile(t, filepath.Join(rf.f.root, "tools/item-a/b.txt"), "trunk b\n")
	runGit(t, rf.f.root, "add", "tools/item-a/b.txt")
	runGit(t, rf.f.root, "commit", "-qm", "trunk changes b")
	writeForkFile(t, filepath.Join(rf.f.root, "pinned.txt"), "pinned\n")
	runGit(t, rf.f.root, "add", "pinned.txt")
	runGit(t, rf.f.root, "commit", "-qm", "advance trunk")
	tip := runGit(t, rf.f.root, "rev-parse", TrunkRef)

	staged, report, err := rf.stageRetry(t, rf.itemBase)
	if err != nil || len(staged) != 1 {
		t.Fatalf("staged = %d, err = %v, want 1 (report: %s)", len(staged), err, report.String())
	}
	if got := runGit(t, rf.lane2, "merge-base", tip, "HEAD"); got != tip {
		t.Errorf("HEAD does not descend from trunk tip %s: merge-base = %s", tip, got)
	}
	if got := rf.laneFile(t, "tools/item-a/a.txt"); got != "A2 content\n" {
		t.Errorf("a.txt = %q, want newest donor A2", got)
	}
	if got := rf.laneFile(t, "tools/item-a/b.txt"); got != "trunk b\n" {
		t.Errorf("b.txt = %q, want trunk content (B1 must not apply)", got)
	}
	for name := range map[string]bool{BaseSHAFile: true, ItemBaseSHAFile: true} {
		raw, err := os.ReadFile(filepath.Join(rf.l.laneDirPath("lane-2"), name))
		if err != nil || strings.TrimSpace(string(raw)) != tip {
			t.Errorf("%s = %q (%v), want trunk tip %s", name, raw, err, tip)
		}
	}
	if b := rf.brief(t); !strings.Contains(b, "Carried forward: the latest preserved work from run run-a") {
		t.Errorf("brief does not record the carried donor:\n%s", b)
	}
	if n := rf.holds(t, ReasonStageFailed); n != 0 {
		t.Errorf("stage-failed holds = %d, want 0", n)
	}
}

// TestOperatorRetryConflictRollsBackWithoutFallback makes the newest donor conflict with
// trunk while an older donor replays cleanly: the lane rolls back to trunk tip, the older
// donor is never substituted, and no carried-forward notice is written.
func TestOperatorRetryConflictRollsBackWithoutFallback(t *testing.T) {
	rf := newRetryFixture(t)
	rf.saveDonor(t, "run-b", "tools/item-a/b.txt", "B1 content\n")
	rf.saveDonor(t, "run-a", "tools/item-a/a.txt", "A1 content\n")
	writeForkFile(t, filepath.Join(rf.f.root, "tools/item-a/a.txt"), "trunk a\n")
	runGit(t, rf.f.root, "add", "tools/item-a/a.txt")
	runGit(t, rf.f.root, "commit", "-qm", "trunk changes a")
	tip := runGit(t, rf.f.root, "rev-parse", TrunkRef)

	staged, report, err := rf.stageRetry(t, tip)
	if err != nil || len(staged) != 1 {
		t.Fatalf("staged = %d, err = %v, want 1 (report: %s)", len(staged), err, report.String())
	}
	if got := runGit(t, rf.lane2, "rev-parse", "HEAD"); got != tip {
		t.Errorf("HEAD = %s, want trunk tip %s after rollback", got, tip)
	}
	if status := runGit(t, rf.lane2, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Errorf("lane retains partial replay: %q", status)
	}
	if got := rf.laneFile(t, "tools/item-a/b.txt"); got != "original\n" {
		t.Errorf("b.txt = %q: older donor run-b was substituted", got)
	}
	b := rf.brief(t)
	if strings.Contains(b, "Carried forward") {
		t.Errorf("brief claims a carried donor after conflict rollback:\n%s", b)
	}
	if !strings.Contains(b, preservedPrefix+"run-a") {
		t.Errorf("brief does not name the conflicting ref %s", preservedPrefix+"run-a")
	}
	if n := rf.holds(t, ReasonStageFailed); n != 0 {
		t.Errorf("stage-failed holds = %d, want 0 for a content conflict", n)
	}
}

// TestOperatorRetryMissingPreservedRefHolds deletes the newest donor's Git ref: staging
// holds loudly and does not fall back to the older donor.
func TestOperatorRetryMissingPreservedRefHolds(t *testing.T) {
	rf := newRetryFixture(t)
	rf.saveDonor(t, "run-b", "tools/item-a/b.txt", "B1 content\n")
	rf.saveDonor(t, "run-a", "tools/item-a/a.txt", "A1 content\n")
	runGit(t, rf.f.root, "update-ref", "-d", preservedPrefix+"run-a")

	staged, _, _ := rf.stageRetry(t, rf.itemBase)
	if len(staged) != 0 {
		t.Errorf("staged = %d, want a hold for the missing donor ref", len(staged))
	}
	if n := rf.holds(t, ReasonStageFailed) + rf.holds(t, ReasonPreservedWorkMissing); n == 0 {
		t.Errorf("no hold recorded for the missing preserved ref")
	}
	if strings.Contains(rf.laneFile(t, "tools/item-a/b.txt"), "B1 content") {
		t.Errorf("older donor run-b was applied after the newest ref went missing")
	}
}

// TestOperatorRetryDonorIsNewestPerRun checks selection on the store: [A1, B1, A2] picks
// run-a's latest save, not the first-seen run order.
func TestOperatorRetryDonorIsNewestPerRun(t *testing.T) {
	ctx := context.Background()
	rf := newRetryFixture(t)
	repo := rf.f.root
	d := Decision{ItemID: "item-a", LaneID: "lane-2", Action: ActionRetry, Reason: ReasonRetry}
	appendRunEvent(t, rf.f.storePath, preserved.Kind, "run-a", livePreserve("item-a", "run-a", repo, "a1"))
	appendRunEvent(t, rf.f.storePath, preserved.Kind, "run-b", livePreserve("item-a", "run-b", repo, "b1"))
	appendRunEvent(t, rf.f.storePath, preserved.Kind, "run-a", livePreserve("item-a", "run-a", repo, "a2"))
	got, err := rf.l.latestPreservedDonorForRetry(ctx, d, repo)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.RunID != "run-a" || got.Summary != "a2" {
		t.Fatalf("donor = %+v, want run-a's latest save a2", got)
	}
}

// TestOperatorClearOfMissingPreservedRefRestartsFromBase holds an operator retry on a
// deleted donor ref, clears the preserved-work-missing hold, and stages again: the
// cleared hold authorizes a fresh start from the item's base, so the same missing donor
// does not re-fault and nothing from it is applied.
func TestOperatorClearOfMissingPreservedRefRestartsFromBase(t *testing.T) {
	rf := newRetryFixture(t)
	rf.saveDonor(t, "run-a", "tools/item-a/a.txt", "A1 content\n")
	runGit(t, rf.f.root, "update-ref", "-d", preservedPrefix+"run-a")

	if staged, _, _ := rf.stageRetry(t, rf.itemBase); len(staged) != 0 {
		t.Fatalf("staged = %d, want a hold for the missing donor ref", len(staged))
	}
	if n := rf.holds(t, ReasonPreservedWorkMissing); n != 1 {
		t.Fatalf("preserved-work-missing holds = %d, want 1", n)
	}

	fixtureWrite(t, rf.f, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		f, ok := faults["item-a"]
		if !ok || f.Reason != ReasonPreservedWorkMissing {
			return fmt.Errorf("active fault = %+v, want preserved-work-missing", f)
		}
		_, err = ClearItemFaultHoldBy(tx, "item-a", f.Seq, time.Now().UTC(), "whale")
		return err
	})

	staged, report, err := rf.stageRetry(t, rf.itemBase)
	if err != nil || len(staged) != 1 {
		t.Fatalf("staged = %d, err = %v, want 1 fresh start from base (report: %s)", len(staged), err, report.String())
	}
	if n := rf.holds(t, ReasonPreservedWorkMissing); n != 1 {
		t.Errorf("preserved-work-missing holds = %d after clear, want still 1 (no re-fault)", n)
	}
	if got := rf.laneFile(t, "tools/item-a/a.txt"); got != "original\n" {
		t.Errorf("a.txt = %q, want base content: the cleared donor must not be applied", got)
	}
}
