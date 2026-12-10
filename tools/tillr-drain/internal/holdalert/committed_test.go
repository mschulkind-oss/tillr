package holdalert

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanCommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT, started_at INTEGER, seat TEXT)`,
			`INSERT INTO items (item_id, title) VALUES ('item-1', 'My Item Title')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state) VALUES ('run-1', 'item-1', 'lane-1', 'running')`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	commitAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := commitAt.Add(2 * time.Minute)
	state := LaneCommitState{BaseSHA: "base111", HeadSHA: "base111", Clean: true, CommitAt: commitAt}
	inspect := func(string) (LaneCommitState, error) { return state, nil }

	plan := func() []CommittedChange {
		t.Helper()
		var out []CommittedChange
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			out, err = PlanCommitted(r, inspect, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	apply := func(changes []CommittedChange) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return ApplyCommitted(tx, changes, now)
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Still at base SHA: nothing emitted.
	if got := plan(); len(got) != 0 {
		t.Fatalf("at base SHA: got %+v, want empty", got)
	}

	// Dirty worktree with commit: nothing emitted.
	state = LaneCommitState{BaseSHA: "base111", HeadSHA: "head222", Clean: false, CommitAt: commitAt}
	if got := plan(); len(got) != 0 {
		t.Fatalf("dirty worktree: got %+v, want empty", got)
	}

	// Clean worktree with own commit: emits drain.run-committed.
	state.Clean = true
	got := plan()
	if len(got) != 1 || got[0].Clear || got[0].CommitSHA != "head222" || got[0].ItemTitle != "My Item Title" {
		t.Fatalf("clean commit: got %+v", got)
	}
	apply(got)

	// Re-planning with same commit: idempotent, nothing emitted.
	if got := plan(); len(got) != 0 {
		t.Fatalf("idempotent: got %+v, want empty", got)
	}

	// New commit: emits new drain.run-committed with updated sha.
	state.HeadSHA = "head333"
	state.CommitAt = commitAt.Add(5 * time.Minute)
	got = plan()
	if len(got) != 1 || got[0].Clear || got[0].CommitSHA != "head333" {
		t.Fatalf("new commit: got %+v", got)
	}
	apply(got)

	// Run finishes: emits drain.run-committed-cleared.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET state = 'exited' WHERE run_id = 'run-1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got = plan()
	if len(got) != 1 || !got[0].Clear || got[0].RunID != "run-1" {
		t.Fatalf("exited run: got %+v, want clear", got)
	}
	apply(got)

	// Re-planning after clear: nothing emitted.
	if got := plan(); len(got) != 0 {
		t.Fatalf("after clear: got %+v, want empty", got)
	}
}

// A run that starts on a lane already holding an earlier run's clean commit must not
// inherit that commit's age: the not-ended clock starts at the run's own start.
func TestPlanCommittedSinceNotBeforeRunStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	commitAt := time.Date(2026, 12, 2, 8, 13, 4, 0, time.UTC)
	startedAt := commitAt.Add(time.Hour)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT, started_at INTEGER, seat TEXT)`,
			`INSERT INTO items (item_id, title) VALUES ('item-1', 'T')`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, state, started_at) VALUES ('run-2', 'item-1', 'lane-1', 'running', ?)`, startedAt.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	inspect := func(string) (LaneCommitState, error) {
		return LaneCommitState{BaseSHA: "base", HeadSHA: "head", Clean: true, CommitAt: commitAt}, nil
	}
	var got []CommittedChange
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = PlanCommitted(r, inspect, startedAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Since.Equal(startedAt) {
		t.Fatalf("Since = %+v, want the run start %v, not the commit time %v", got, startedAt, commitAt)
	}
}

// A verify, review or other judging run inspects a lane that already holds the build's
// clean commit and never commits itself, so it must not open a not-ended clock: a verify
// run on such a lane ran 32 minutes and was alerted at 15.
func TestPlanCommittedSkipsSeatsThatDoNotCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT, started_at INTEGER, seat TEXT)`,
			`INSERT INTO items (item_id, title) VALUES ('item-1', 'T')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-build', 'item-1', 'lane-1', 'running', 'build')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-verify', 'item-1', 'lane-1', 'running', 'verify')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-review', 'item-1', 'lane-1', 'running', 'review')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-testrun', 'item-1', 'lane-1', 'running', 'test-run')`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	inspect := func(string) (LaneCommitState, error) {
		return LaneCommitState{BaseSHA: "base", HeadSHA: "head", Clean: true, CommitAt: time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)}, nil
	}
	var got []CommittedChange
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = PlanCommitted(r, inspect, time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RunID != "run-build" {
		t.Fatalf("got %+v, want only the build run", got)
	}
}

func TestReadCommittedSnapshotAndPlanOutsideTx(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT, started_at INTEGER, seat TEXT)`,
			`INSERT INTO items (item_id, title) VALUES ('item-1', 'Item One')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-1', 'item-1', 'lane-1', 'running', 'build')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-verify', 'item-1', 'lane-2', 'running', 'verify')`,
		} {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var snap CommittedSnapshot
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		snap, err = ReadCommittedSnapshot(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(snap.Live) != 1 || snap.Live[0].RunID != "run-1" {
		t.Fatalf("snap.Live = %+v, want only run-1", snap.Live)
	}

	commitAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := commitAt.Add(time.Minute)
	// PlanCommittedSnapshot runs with NO open ReadTx: verify a WriteTx succeeds inside inspectLane.
	changes := PlanCommittedSnapshot(snap, func(laneID string) (LaneCommitState, error) {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET title = 'Updated While Inspecting' WHERE item_id = 'item-1'`)
			return err
		}); err != nil {
			t.Errorf("WriteTx during inspectLane failed (read tx still open?): %v", err)
		}
		return LaneCommitState{BaseSHA: "base111", HeadSHA: "head222", Clean: true, CommitAt: commitAt}, nil
	}, now)
	if len(changes) != 1 || changes[0].Clear || changes[0].RunID != "run-1" || changes[0].CommitSHA != "head222" {
		t.Fatalf("changes = %+v, want 1 run-committed change for run-1", changes)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return ApplyCommitted(tx, changes, now)
	}); err != nil {
		t.Fatal(err)
	}

	// Second snapshot sees run-1 open at head222; same commit emits nothing, dirty clears it.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		snap, err = ReadCommittedSnapshot(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if snap.Open["run-1"] != "head222" {
		t.Fatalf("snap.Open = %+v, want run-1=head222", snap.Open)
	}
	if got := PlanCommittedSnapshot(snap, func(string) (LaneCommitState, error) {
		return LaneCommitState{BaseSHA: "base111", HeadSHA: "head222", Clean: true, CommitAt: commitAt}, nil
	}, now); len(got) != 0 {
		t.Fatalf("idempotent plan = %+v, want empty", got)
	}
	if got := PlanCommittedSnapshot(snap, func(string) (LaneCommitState, error) {
		return LaneCommitState{BaseSHA: "base111", HeadSHA: "head222", Clean: false, CommitAt: commitAt}, nil
	}, now); len(got) != 1 || !got[0].Clear || got[0].RunID != "run-1" {
		t.Fatalf("dirty clear plan = %+v, want clear for run-1", got)
	}
}
