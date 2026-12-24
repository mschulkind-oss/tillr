package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// absentPinItem is a continued item whose refs/tillr/items pin is absent: the state the drain
// leaves after it deletes an unfinished item's pin. Test 13 of
// docs/design/invalidate-stale-donor-on-trunk-update.md (Section 6).
const absentPinItem = "item-absent-pin"

// absentPinRepo is a pinVerdictRepo with a second commit on top of its first. It returns the
// first commit (the spec's base) and the second (a kept head), with the collected lane's
// directory and worktree path, which do not exist yet.
func absentPinRepo(t *testing.T) (s *LaneStager, root, base, next, laneDir, worktree string) {
	t.Helper()
	s, root = pinVerdictRepo(t)
	base = strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(root, "g.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "g.txt")
	runGit(t, root, "commit", "-q", "-m", "two")
	next = strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	laneDir = filepath.Join(s.LaneRoot, absentPinItem)
	worktree = filepath.Join(laneDir, WorktreeDir)
	return s, root, base, next, laneDir, worktree
}

// An absent pin on a continued, collected lane starts clean at the spec's base, as a dropped
// pin does, instead of returning the missing-pin error.
func TestAbsentPinContinuedLaneStartsCleanAtBase(t *testing.T) {
	ctx := context.Background()
	s, _, base, _, laneDir, wt := absentPinRepo(t)
	spec := StageSpec{
		ItemID:     absentPinItem,
		LaneID:     absentPinItem,
		BaseSHA:    base,
		PinVerdict: PinVerdict{Kind: PinVerdictAbsent},
	}
	if err := s.restoreCollectedWorktree(ctx, spec, laneDir, wt); err != nil {
		t.Fatalf("absent pin with a base commit: want a clean start, got %v", err)
	}
	if got := strings.TrimSpace(runGit(t, wt, "rev-parse", "HEAD")); got != base {
		t.Fatalf("HEAD = %s, want the base %s", got, base)
	}
}

// With a kept head set, an absent pin starts the lane at that head, not at the base.
func TestAbsentPinContinuedLaneStartsAtKeptHead(t *testing.T) {
	ctx := context.Background()
	s, _, base, next, laneDir, wt := absentPinRepo(t)
	spec := StageSpec{
		ItemID:      absentPinItem,
		LaneID:      absentPinItem,
		BaseSHA:     base,
		KeptHeadSHA: next,
		PinVerdict:  PinVerdict{Kind: PinVerdictAbsent},
	}
	if err := s.restoreCollectedWorktree(ctx, spec, laneDir, wt); err != nil {
		t.Fatalf("absent pin with a kept head: want a clean start, got %v", err)
	}
	if got := strings.TrimSpace(runGit(t, wt, "rev-parse", "HEAD")); got != next {
		t.Fatalf("HEAD = %s, want the kept head %s", got, next)
	}
}

// The missing-pin error stays when there is no commit to start from: no base and no kept head.
func TestAbsentPinWithoutStartCommitStillErrors(t *testing.T) {
	ctx := context.Background()
	s, _, _, _, laneDir, wt := absentPinRepo(t)
	spec := StageSpec{ItemID: absentPinItem, LaneID: absentPinItem, PinVerdict: PinVerdict{Kind: PinVerdictAbsent}}
	err := s.restoreCollectedWorktree(ctx, spec, laneDir, wt)
	if err == nil || !strings.Contains(err.Error(), "no item pin ref recorded") {
		t.Fatalf("absent pin with no start commit: want the missing-pin error, got %v", err)
	}
	if _, statErr := os.Stat(wt); !os.IsNotExist(statErr) {
		t.Fatalf("worktree %s must not be created, stat err=%v", wt, statErr)
	}
}

// The missing-pin error stays on a lane that delivers to a fork, even with a base to start from.
func TestAbsentPinForkLaneStillErrors(t *testing.T) {
	ctx := context.Background()
	s, _, base, _, laneDir, wt := absentPinRepo(t)
	spec := StageSpec{
		ItemID:     absentPinItem,
		LaneID:     absentPinItem,
		BaseSHA:    base,
		ForkLane:   true,
		PinVerdict: PinVerdict{Kind: PinVerdictAbsent},
	}
	err := s.restoreCollectedWorktree(ctx, spec, laneDir, wt)
	if err == nil || !strings.Contains(err.Error(), "no item pin ref recorded") {
		t.Fatalf("absent pin on a fork lane: want the missing-pin error, got %v", err)
	}
	if _, statErr := os.Stat(wt); !os.IsNotExist(statErr) {
		t.Fatalf("worktree %s must not be created, stat err=%v", wt, statErr)
	}
}

// A pin that exists but names a blob is an error, not an absent pin, so it still holds.
func TestUnresolvablePinStillErrorsOnCollectedLane(t *testing.T) {
	ctx := context.Background()
	s, root, base, _, laneDir, wt := absentPinRepo(t)
	blob := strings.TrimSpace(runGit(t, root, "hash-object", "-w", "f.txt"))
	runGit(t, root, "update-ref", itemPinRef(absentPinItem), blob)
	spec := StageSpec{ItemID: absentPinItem, LaneID: absentPinItem, BaseSHA: base}
	if err := s.restoreCollectedWorktree(ctx, spec, laneDir, wt); err == nil {
		t.Fatal("a pin that names a blob must return an error")
	}
	if _, statErr := os.Stat(wt); !os.IsNotExist(statErr) {
		t.Fatalf("worktree %s must not be created, stat err=%v", wt, statErr)
	}
}

// End to end through Stage: a continued item with no pin and no lane worktree stages cleanly at
// the trunk base, and the recorded item base is that base even though an earlier run directory
// holds an older item base.
func TestAbsentPinContinuedStageStartsAtBaseAndRecordsItemBase(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)

	itemID := absentPinItem
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
			itemID, itemID, StateInQueue, 1000, ""); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'criterion 1', 'open')`, itemID)
		return err
	})

	older := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(f.root, "later.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-q", "-m", "later")
	base := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))

	prevRun := "run-item-absent-pin-a0-n1"
	if err := os.MkdirAll(RunDir(f.root, prevRun), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, prevRun), ItemBaseSHAFile), []byte(older+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tpl := filepath.Join(f.root, "brief-template.md")
	writeCollectFile(t, tpl, "# {{ITEM_ID}}\n{{TASK}}\n")
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: tpl}
	runID := "run-item-absent-pin-a1-n2"
	spec := StageSpec{
		ItemID:        itemID,
		RunID:         runID,
		PreviousRunID: prevRun,
		LaneID:        itemID,
		WorkingDir:    WorktreeDir,
		BaseSHA:       base,
		ItemBaseSHA:   base,
		Continue:      true,
		Node:          &WorkflowStage{ID: "verify", Seat: "verify", Access: "write"},
	}
	if err := stager.Stage(ctx, spec); err != nil {
		t.Fatalf("Stage(Continue: true) with an absent pin: want no error, got %v", err)
	}
	wt := filepath.Join(f.laneRoot, itemID, WorktreeDir)
	if got := strings.TrimSpace(runGit(t, wt, "rev-parse", "HEAD")); got != base {
		t.Fatalf("staged HEAD = %s, want the base %s", got, base)
	}
	raw, err := os.ReadFile(filepath.Join(RunDir(f.root, runID), ItemBaseSHAFile))
	if err != nil {
		t.Fatalf("reading the staged item base: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != base {
		t.Fatalf("recorded item base = %s, want the base %s, not the earlier run's %s", got, base, older)
	}
}
