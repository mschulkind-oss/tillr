package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// On 2026-11-17 a run reported RESULT: blocked with new, uncommitted files in its lane. The
// settlement preserved them under refs/tillr/preserved/<run> and reset the lane, but the
// reset (checkout --force, reset --hard) keeps untracked files, so the lane was released
// with the run's files still in it. Once preserved, those bytes have a durable copy: the
// reset clears them, and the lane is clean for the next run.
func TestAbandonClearsTheUntrackedFilesItPreserved(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	if err := os.MkdirAll(filepath.Join(lane, "inside"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "inside/new.txt"), "inside\n")
	writeForkFile(t, filepath.Join(lane, "base.txt"), "edited\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id,state) VALUES ('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatches (decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES ('dec-a','item-a','lane-1','run-a','dispatch','ready',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES ('run-a','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
	writeForkFile(t, filepath.Join(f.laneRoot, "lane-1", FenceFile), "")
	if stop := l.abandon(context.Background(), "lane-1", "run-a", l.headOf(context.Background(), "lane-1"), "reported RESULT: blocked"); stop != "" {
		t.Fatal(stop)
	}
	if got := runGit(t, f.root, "show", "refs/tillr/preserved/run-a:inside/new.txt"); got != "inside" {
		t.Fatalf("the untracked file was not preserved: %q", got)
	}
	if status := runGit(t, lane, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the lane was released with the preserved run's files still in it:\n%s", status)
	}
}

// The same lane, released dirty by a build before the fix, was then assigned a pinned
// candidate, and the pinned staging refused it with a plain external error that stopped the
// loop every few minutes (2026-11-17, 20:07Z onward). A lane's own uncommitted files are
// that lane's condition: the lane leaves rotation with its files untouched, the candidate is
// released for another lane, and the loop runs on.
func TestPinnedCandidateOnALaneWithUncommittedFilesLeavesTheLoopRunning(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	examineHeldCandidate(t, l)
	sibling := planEntryFor(t, l, "item-b")
	if ok, _, err := l.applyPlan(context.Background(), sibling, c.BaseSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("take old lane: %v/%v", ok, err)
	}
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	if err := l.stageLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(l.lanePath("lane-2"), "leftover.go")
	writeForkFile(t, leftover, "package leftover\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		return ClearItemFault(tx, c.ItemID, faults[c.ItemID].Seq, l.cfg.Now())
	})
	p := planEntryFor(t, l, c.ItemID)
	if p.decision.Action != ActionJudge || p.decision.LaneID != "lane-2" {
		t.Fatalf("fixture: retry did not choose lane-2: %+v", p.decision)
	}
	ok, work, err := l.applyPlan(context.Background(), p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("claim examination: %v/%v", ok, err)
	}
	l.launchExamination(context.Background(), p.decision, work, l.cfg.Now(), &PassTiming{}, nil)
	var result LoopResult
	stop, err := l.takeCompletion(receiveHandoffCompletion(t, l), &result)
	if err != nil || stop != "" {
		t.Fatalf("one lane's uncommitted files stopped the loop: %q/%v (%s)", stop, err, result.Detail)
	}
	if raw, err := os.ReadFile(leftover); err != nil || string(raw) != "package leftover\n" {
		t.Fatalf("the refused lane's files were touched: %q/%v", raw, err)
	}
	if cond := l.laneConditions["lane-2"]; cond == nil || !cond.out || cond.reason != ReasonLaneUncommittedWork || !strings.Contains(cond.detail, "leftover.go") {
		t.Fatalf("lane-2 is not out of rotation for its uncommitted work: %+v", cond)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/runs/"+c.RunID); got != c.HeadSHA {
		t.Fatalf("candidate pin moved: %s", got)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works[c.ItemID]; w == nil || !w.LaneReleased || w.Done {
			t.Errorf("candidate is not released for another lane: %+v", w)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResetDetachesReleasedPoolLaneBranch(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	branch := LaneBranch(f.laneRoot, "lane-1")
	if got := runGit(t, lane, "symbolic-ref", "--short", "HEAD"); got != branch {
		t.Fatalf("fixture branch = %q, want %q", got, branch)
	}

	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if got, err := runGitOutput(lane, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		t.Fatalf("released pool lane still holds branch %q", strings.TrimSpace(got))
	}
	if got := runGit(t, f.root, "rev-parse", "refs/heads/"+branch); got != runGit(t, lane, "rev-parse", "HEAD") {
		t.Fatalf("detached lane moved its branch: branch=%s head=%s", got, runGit(t, lane, "rev-parse", "HEAD"))
	}
	other := filepath.Join(t.TempDir(), "other-worktree")
	runGit(t, f.root, "worktree", "add", "--force", "-B", branch, other, "HEAD")
	if holder, err := branchHolder(context.Background(), f.root, branch, lane); err != nil {
		t.Fatal(err)
	} else if holder != other {
		t.Fatalf("branch holder = %q, want reusable worktree %q", holder, other)
	}
	runGit(t, f.root, "worktree", "remove", "--force", other)
}

// The clear must not delete what the snapshot could not see. A run that adds a pattern to a
// tracked ignore file hides a new file from preservation; clearing after the reset restored
// the trunk's ignore rules would delete that file with no saved copy. The clear runs first,
// under the run's own rules, so the hidden file stays.
func TestAbandonKeepsAFileTheRunsOwnIgnoreEditHid(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), "*.log\n")
	runGit(t, f.root, "add", ".gitignore")
	runGit(t, f.root, "commit", "-qm", "ignore logs")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "*.log\nhidden.txt\n")
	writeForkFile(t, filepath.Join(lane, "hidden.txt"), "only copy\n")
	writeForkFile(t, filepath.Join(f.laneRoot, "lane-1", FenceFile), "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id,state) VALUES ('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatches (decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES ('dec-a','item-a','lane-1','run-a','dispatch','ready',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES ('run-a','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
	if stop := l.abandon(context.Background(), "lane-1", "run-a", l.headOf(context.Background(), "lane-1")); stop != "" {
		t.Fatal(stop)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, "hidden.txt")); err != nil || string(raw) != "only copy\n" {
		t.Fatalf("a file the snapshot could not see was deleted: %q/%v", raw, err)
	}
}

// A candidate that adds ignore entries (node_modules/) and builds into them leaves ignored
// files on disk. Preserving and resetting the lane to a trunk without those entries turned
// the files untracked, and the next stage refused the lane as lane-holds-uncommitted-work.
// The reset removes the files the candidate's committed rules hid; the file no rule hid is
// preserved first and then left to the same reset.
func TestAbandonCleansCandidateIgnoredFilesThatTheTrunkDoesNotIgnore(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "node_modules/\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore node_modules")
	if err := os.MkdirAll(filepath.Join(lane, "node_modules/pkg"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "node_modules/pkg/index.js"), "built\n")
	writeForkFile(t, filepath.Join(lane, "loose.txt"), "not ignored\n")
	writeForkFile(t, filepath.Join(f.laneRoot, "lane-1", FenceFile), "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id,state) VALUES ('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatches (decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES ('dec-a','item-a','lane-1','run-a','dispatch','ready',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES ('run-a','item-a','lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
	if stop := l.abandon(context.Background(), "lane-1", "run-a", l.headOf(context.Background(), "lane-1")); stop != "" {
		t.Fatal(stop)
	}
	if got := runGit(t, f.root, "show", "refs/tillr/preserved/run-a:loose.txt"); got != "not ignored" {
		t.Fatalf("the non-ignored untracked file was not preserved: %q", got)
	}
	if _, err := os.Stat(filepath.Join(lane, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("the candidate-ignored build output survived the reset: %v", err)
	}
	if status := runGit(t, lane, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the lane holds uncommitted work after the reset:\n%s", status)
	}
}

// A candidate ignoring a nested output directory (/web/dist/) whose trunk has no tracked
// file under web/ must still clear the nested files: listing collapsed to directories would
// report web/ and miss them.
func TestResetCleansNestedCandidateIgnoredOutputWithNoTrackedSibling(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "/web/dist/\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore web/dist")
	if err := os.MkdirAll(filepath.Join(lane, "web/dist"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "web/dist/bundle.js"), "built\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lane, "web/dist/bundle.js")); !os.IsNotExist(err) {
		t.Fatalf("the nested candidate-ignored output survived the reset: %v", err)
	}
	if status := runGit(t, lane, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the lane holds uncommitted work after the reset:\n%s", status)
	}
}

// A candidate's new directory rule (dist/) can hold a file the trunk still ignores (build.log
// under *.log). Only the file the reset makes visible is removed; the one the trunk still
// ignores stays with its directory.
func TestResetKeepsFileTheTrunkStillIgnoresInsideACandidateIgnoredDirectory(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), "*.log\n")
	runGit(t, f.root, "add", ".gitignore")
	runGit(t, f.root, "commit", "-qm", "ignore logs")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "*.log\ndist/\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore dist")
	if err := os.MkdirAll(filepath.Join(lane, "dist"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "dist/build.log"), "still ignored\n")
	writeForkFile(t, filepath.Join(lane, "dist/bundle.js"), "built\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, "dist/build.log")); err != nil || string(raw) != "still ignored\n" {
		t.Fatalf("a file the trunk still ignores was deleted: %q/%v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(lane, "dist/bundle.js")); !os.IsNotExist(err) {
		t.Fatalf("the candidate-ignored bundle survived the reset: %v", err)
	}
}

// The clean of candidate-ignored files runs only for paths the committed rules hid. A file
// the trunk's rules still ignore stays, and a lane whose .gitignore is edited uncommitted
// keeps everything it hid, because that edit's files have no preserved copy.
func TestResetKeepsIgnoredFilesThatTheTrunkStillIgnores(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), "*.log\n")
	runGit(t, f.root, "add", ".gitignore")
	runGit(t, f.root, "commit", "-qm", "ignore logs")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, "build.log"), "still ignored\n")
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "*.log\nhidden.txt\n")
	writeForkFile(t, filepath.Join(lane, "hidden.txt"), "only copy\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, "hidden.txt")); err != nil || string(raw) != "only copy\n" {
		t.Fatalf("a file hidden by an uncommitted ignore edit was deleted: %q/%v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, "build.log")); err != nil || string(raw) != "still ignored\n" {
		t.Fatalf("a file the trunk still ignores was deleted: %q/%v", raw, err)
	}
}

// A candidate's committed rule (/web/dist/) and an uncommitted edit to the same .gitignore
// (/local-output/) hide two directories. The reset removes the committed-rule output and keeps
// the one only the uncommitted edit hides, which has no preserved copy.
func TestResetCleansCommittedIgnoredFilesBesideAnUncommittedIgnoreEdit(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "/web/dist/\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore web/dist")
	if err := os.MkdirAll(filepath.Join(lane, "web/dist"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "web/dist/bundle.js"), "built\n")
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "/web/dist/\n/local-output/\n")
	if err := os.MkdirAll(filepath.Join(lane, "local-output"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "local-output/x"), "uncommitted ignore\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lane, "web/dist/bundle.js")); !os.IsNotExist(err) {
		t.Fatalf("the committed-rule output survived the reset: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, "local-output/x")); err != nil || string(raw) != "uncommitted ignore\n" {
		t.Fatalf("a file hidden only by the uncommitted edit was deleted: %q/%v", raw, err)
	}
}

// Git quotes a name with unusual bytes in its text output, so a verdict parsed from that text
// skipped the file and left it behind. The candidate's build output is named with a quote and
// a non-ASCII byte; the reset removes all of it.
func TestResetCleansCandidateIgnoredFilesWhoseNamesGitQuotes(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "/web/dist/\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore web/dist")
	if err := os.MkdirAll(filepath.Join(lane, "web/dist"), 0755); err != nil {
		t.Fatal(err)
	}
	quoted := []string{"web/dist/café.js", "web/dist/q\"x.js"}
	for _, name := range quoted {
		writeForkFile(t, filepath.Join(lane, name), "built\n")
	}
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range quoted {
		if _, err := os.Stat(filepath.Join(lane, name)); !os.IsNotExist(err) {
			t.Fatalf("candidate-ignored %q with a name Git quotes survived the reset: %v", name, err)
		}
	}
	if status := runGit(t, lane, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the lane holds uncommitted work after the reset:\n%s", status)
	}
}

// The candidate commits "*.txt" then "!keep.txt", so keep.txt is not ignored. An uncommitted
// edit reverses the two lines, which makes the working tree hide keep.txt. The clean is decided
// by the candidate's committed rules, not by the edit, so keep.txt is kept while gone.txt,
// which only the committed "*.txt" hides, is removed.
func TestResetKeepsAFileTheCommittedRuleOrderDoesNotIgnore(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "*.txt\n!keep.txt\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore txt but keep keep.txt")
	writeForkFile(t, filepath.Join(lane, "keep.txt"), "kept\n")
	writeForkFile(t, filepath.Join(lane, "gone.txt"), "ignored\n")
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "!keep.txt\n*.txt\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(lane, "keep.txt")); err != nil || string(raw) != "kept\n" {
		t.Fatalf("a file the committed rules do not ignore was deleted: %q/%v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(lane, "gone.txt")); !os.IsNotExist(err) {
		t.Fatalf("the candidate-ignored file survived the reset: %v", err)
	}
}

// A candidate's ignore rule can name a file the reset must clean even when that name looks
// like an internal probe. No path is reserved in the repository: the file is removed like any
// other candidate-ignored file.
func TestResetCleansCandidateIgnoredFileNamedLikeAProbe(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), ".tillr-committed-rules-probe\n")
	runGit(t, lane, "add", ".gitignore")
	runGit(t, lane, "commit", "-qm", "ignore the probe name")
	writeForkFile(t, filepath.Join(lane, ".tillr-committed-rules-probe"), "built\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lane, ".tillr-committed-rules-probe")); !os.IsNotExist(err) {
		t.Fatalf("the candidate-ignored file survived the reset: %v", err)
	}
}

// A candidate that commits a symlink named .gitignore must not have its link target read as
// ignore rules, and the symlink must not be materialized as a regular file. Git does not read
// a symlinked .gitignore either, so the root rule alone decides the candidate-ignored output.
func TestResetSkipsSymlinkGitignoreEntries(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, ".gitignore"), "/web/dist/\n")
	if err := os.MkdirAll(filepath.Join(lane, "web"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside-rules", filepath.Join(lane, "web/.gitignore")); err != nil {
		t.Fatal(err)
	}
	runGit(t, lane, "add", ".gitignore", "web/.gitignore")
	runGit(t, lane, "commit", "-qm", "ignore web/dist and link a nested gitignore")
	if err := os.MkdirAll(filepath.Join(lane, "web/dist"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "web/dist/bundle.js"), "built\n")
	if err := l.resetLane(context.Background(), "lane-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lane, "web/dist/bundle.js")); !os.IsNotExist(err) {
		t.Fatalf("the root-rule output survived the reset: %v", err)
	}
	if status := runGit(t, lane, "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("the lane holds uncommitted work after the reset:\n%s", status)
	}
}
