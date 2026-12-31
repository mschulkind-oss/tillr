package procguard

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// S13: each unconfirmed resumable session is named by the confirmation that failed.
func TestFailedSessionConfirmationNamesTheFailedConfirmation(t *testing.T) {
	t.Parallel()
	const session = "123e4567-e89b-12d3-a456-426614174000"
	setup := func(t *testing.T) (root, lane, target string) {
		root = t.TempDir()
		lane, target = filepath.Join(root, "lane"), filepath.Join(root, "worktree")
		for _, dir := range []string{lane, target, filepath.Join(root, ".tillr", "loop", "run-a")} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		write := func(path, body string) {
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(lane, "run-a.log"), "log\n")
		write(filepath.Join(lane, "BRIEF.md"), "brief\n")
		write(filepath.Join(lane, run.SessionIDFile), session+"\n")
		return
	}
	check := func(root, lane, target string) string {
		failed, err := FailedSessionConfirmation(root, "run-a", lane, target, "BRIEF.md")
		if err != nil {
			t.Fatal(err)
		}
		return failed
	}
	t.Run("worktree", func(t *testing.T) {
		root, lane, target := setup(t)
		os.RemoveAll(target)
		if got := check(root, lane, target); !strings.HasPrefix(got, "worktree:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("log", func(t *testing.T) {
		root, lane, target := setup(t)
		os.Remove(filepath.Join(lane, "run-a.log"))
		if got := check(root, lane, target); !strings.HasPrefix(got, "log:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("brief", func(t *testing.T) {
		root, lane, target := setup(t)
		os.Remove(filepath.Join(lane, "BRIEF.md"))
		if got := check(root, lane, target); !strings.HasPrefix(got, "brief:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("session_id", func(t *testing.T) {
		root, lane, target := setup(t)
		os.Remove(filepath.Join(lane, run.SessionIDFile))
		if got := check(root, lane, target); !strings.HasPrefix(got, "session_id:") {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("session_id not staged for this run", func(t *testing.T) {
		root, lane, target := setup(t)
		if got := check(root, lane, target); !strings.HasPrefix(got, "session_id:") {
			t.Fatalf("an unstaged session was confirmed: %q", got)
		}
	})
}

func TestNotRecordedSpelling(t *testing.T) {
	t.Parallel()
	if NotRecorded != "not recorded" {
		t.Fatalf("NotRecorded = %q", NotRecorded)
	}
}

func TestReapDeadLoopRunsPreservesLaneLeaseForDetachedGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "board.sqlite3")
	db, err := store.InitFixture(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, loop_owner BLOB, ended_at INTEGER)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'free', 0, ?, NULL)`,
			"lane-1", run.LaneStateLeased, "run-1"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET retention_state = 'leased', lease_epoch = 1 WHERE lane_id = 'lane-1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	deadOwner := LoopOwner{PID: 999991, Start: "12345", Domain: "local"}
	var effects []string
	ev := ReapEvidence[int]{
		Dead:          map[LoopOwner]bool{deadOwner: true},
		Faces:         map[string]bool{},
		Live:          map[string]bool{},
		DetachedGates: map[string]bool{"run-1": true},
	}
	host := ReapTxHost[int]{
		ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) {
			return []PendingWorkView[int]{{
				ItemID:    "item-1",
				LaneID:    "lane-1",
				RunID:     "run-1",
				Owner:     &deadOwner,
				Examiner:  &deadOwner,
				Examining: true,
			}}, nil
		},
		TerminalRecord: func(*store.Reader, string) (*run.Record, error) { return nil, nil },
		AppendEffect: func(_ *store.Tx, kind, _ string, _ any, _ time.Time) error {
			effects = append(effects, kind)
			return nil
		},
		ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
		RetractClaim: func(*store.Tx, int, time.Time) error { return nil },
		CloneRaw:     func(v int) int { return v },
	}

	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return ReapDeadLoopRuns(ctx, tx, time.Now().UTC(), ev, host)
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		var runID sql.NullString
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = ?`, "lane-1").Scan(&state, &runID); err != nil {
			return err
		}
		if state != run.LaneStateLeased || !runID.Valid || runID.String != "run-1" {
			t.Fatalf("lane after ReapDeadLoopRuns = (%q, %v), want leased to run-1", state, runID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range effects {
		if kind == LaneReleasedKind {
			t.Fatalf("unexpected %s effect for detached-gate candidate: %v", LaneReleasedKind, effects)
		}
	}
}

func TestReapDeadLoopRunsKeepsLiveExaminerWithDeadRunOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "board.sqlite3")
	db, err := store.InitFixture(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, loop_owner BLOB, ended_at INTEGER)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'leased', 1, ?, NULL)`,
			"lane-1", run.LaneStateLeased, "run-1"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	deadOwner := LoopOwner{PID: 999991, Start: "12345", Domain: "local"}
	liveExaminer := LoopOwner{PID: 999992, Start: "12346", Domain: "local"}
	var effects []string
	var reclaimed []string
	ev := ReapEvidence[int]{
		Dead:      map[LoopOwner]bool{deadOwner: true},
		Faces:     map[string]bool{},
		Live:      map[string]bool{},
		Reclaimed: &reclaimed,
	}
	host := ReapTxHost[int]{
		ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) {
			return []PendingWorkView[int]{{
				ItemID:    "item-1",
				LaneID:    "lane-1",
				RunID:     "run-1",
				Owner:     &deadOwner,
				Examiner:  &liveExaminer,
				Examining: true,
			}}, nil
		},
		TerminalRecord: func(*store.Reader, string) (*run.Record, error) { return nil, nil },
		AppendEffect: func(_ *store.Tx, kind, _ string, _ any, _ time.Time) error {
			effects = append(effects, kind)
			return nil
		},
		ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
		RetractClaim: func(*store.Tx, int, time.Time) error { return nil },
		CloneRaw:     func(v int) int { return v },
	}

	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return ReapDeadLoopRuns(ctx, tx, time.Now().UTC(), ev, host)
	}); err != nil {
		t.Fatal(err)
	}

	if len(effects) != 0 {
		t.Fatalf("unexpected effects for live examiner: %v", effects)
	}
	if len(reclaimed) != 0 {
		t.Fatalf("unexpected reclaimed messages for live examiner: %v", reclaimed)
	}
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		var runID sql.NullString
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = ?`, "lane-1").Scan(&state, &runID); err != nil {
			return err
		}
		if state != run.LaneStateLeased || !runID.Valid || runID.String != "run-1" {
			t.Fatalf("lane after ReapDeadLoopRuns = (%q, %v), want leased to run-1", state, runID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// OQ-FB8 Option A: S15, S16, and X3 record explicit interrupted-and-continued provenance.
func TestReapRecordsInterruptedAndContinuedProvenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("S15 ReclaimOrphanedResume", func(t *testing.T) {
		db, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "board.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		now := time.Now().UTC()
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'free', 0, ?, NULL)`, "lane-1", run.LaneStateLeased, "run-s15"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE lanes SET retention_state = 'leased', lease_epoch = 1 WHERE lane_id = 'lane-1'`); err != nil {
				return err
			}
			id := "run-s15"
			_, err := tx.Append(event.Event{Kind: run.ResumeKind, ObjectType: "run", ObjectID: &id, Payload: []byte(`{}`), At: now})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var gotPayload laneReleasedPayload
		host := ReapTxHost[int]{
			AppendEffect: func(_ *store.Tx, kind, _ string, payload any, _ time.Time) error {
				if kind == LaneReleasedKind {
					gotPayload = payload.(laneReleasedPayload)
				}
				return nil
			},
		}
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			return ReclaimOrphanedResume(tx, PendingWorkView[int]{RunID: "run-s15", LaneID: "lane-1"}, now, host)
		}); err != nil {
			t.Fatal(err)
		}
		if gotPayload.Cause != LaneReleaseReap || !strings.Contains(gotPayload.Evidence, "interrupted-and-continued") {
			t.Fatalf("laneReleasedPayload = %+v, want cause=reap and interrupted-and-continued evidence", gotPayload)
		}
	})

	t.Run("S16 RestartSessions", func(t *testing.T) {
		db, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "board.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		now := time.Now().UTC()
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, loop_owner BLOB, ended_at INTEGER)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS node_runs (run_id TEXT, outcome TEXT)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'free', 0, ?, NULL)`, "lane-1", run.LaneStateLeased, "run-s16"); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE lanes SET retention_state = 'leased', lease_epoch = 1 WHERE lane_id = 'lane-1'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var gotOrphaned orphanedRunEffectPayload
		reclaimed := []string{}
		ev := ReapEvidence[int]{
			Prior:           map[string]string{"run-s16": "old-loop"},
			RestartSessions: map[string]bool{"run-s16": true},
			Live:            map[string]bool{},
			Faces:           map[string]bool{},
			Reclaimed:       &reclaimed,
		}
		host := ReapTxHost[int]{
			ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) {
				return []PendingWorkView[int]{{
					ItemID:      "item-1",
					LaneID:      "lane-1",
					RunID:       "run-s16",
					LoopID:      "old-loop",
					HasWorkflow: true,
				}}, nil
			},
			AppendEffect: func(_ *store.Tx, kind, _ string, payload any, _ time.Time) error {
				if kind == LoopOrphanedKind {
					gotOrphaned = payload.(orphanedRunEffectPayload)
				}
				return nil
			},
			ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
			CloneRaw:     func(v int) int { return v },
		}
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			return ReapDeadLoopRuns(ctx, tx, now, ev, host)
		}); err != nil {
			t.Fatal(err)
		}
		if !gotOrphaned.ResumeAfterRestart || !strings.Contains(gotOrphaned.Provenance, "interrupted-and-continued") {
			t.Fatalf("orphaned effect = %+v, want ResumeAfterRestart and interrupted-and-continued provenance", gotOrphaned)
		}
		if len(reclaimed) == 0 || !strings.Contains(reclaimed[0], "interrupted-and-continued") {
			t.Fatalf("reclaimed = %v, want interrupted-and-continued message", reclaimed)
		}
	})

	t.Run("X3 ReclaimStuckLease and in-progress examination", func(t *testing.T) {
		db, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "board.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		now := time.Now().UTC()
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, loop_owner BLOB, ended_at INTEGER)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'free', 0, ?, NULL)`, "lane-1", run.LaneStateLeased, "run-x3"); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE lanes SET retention_state = 'leased', lease_epoch = 1 WHERE lane_id = 'lane-1'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		deadOwner := LoopOwner{PID: 999992, Start: "12345", Domain: "local"}
		reclaimed := []string{}
		var gotExamReleased examinationReleasedPayload
		var gotLaneReleased laneReleasedPayload
		ev := ReapEvidence[int]{
			Dead:      map[LoopOwner]bool{deadOwner: true},
			Faces:     map[string]bool{},
			Live:      map[string]bool{},
			Reclaimed: &reclaimed,
		}
		host := ReapTxHost[int]{
			ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) {
				return []PendingWorkView[int]{{
					ItemID:    "item-1",
					LaneID:    "lane-1",
					RunID:     "run-x3",
					Owner:     &deadOwner,
					Examining: true,
				}}, nil
			},
			AppendEffect: func(_ *store.Tx, kind, _ string, payload any, _ time.Time) error {
				switch kind {
				case ExaminationReleasedKind:
					gotExamReleased = payload.(examinationReleasedPayload)
				case LaneReleasedKind:
					gotLaneReleased = payload.(laneReleasedPayload)
				}
				return nil
			},
			ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
			CloneRaw:     func(v int) int { return v },
		}
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			return ReapDeadLoopRuns(ctx, tx, now, ev, host)
		}); err != nil {
			t.Fatal(err)
		}
		if gotExamReleased.Cause != LaneReleaseReap || !strings.Contains(gotExamReleased.Evidence, "interrupted-and-continued") {
			t.Fatalf("examinationReleasedPayload = %+v, want cause=reap and interrupted-and-continued", gotExamReleased)
		}
		if gotLaneReleased.Cause != LaneReleaseReap || !strings.Contains(gotLaneReleased.Evidence, "interrupted-and-continued") {
			t.Fatalf("laneReleasedPayload = %+v, want cause=reap and interrupted-and-continued", gotLaneReleased)
		}
		if len(reclaimed) == 0 || !strings.Contains(reclaimed[0], "reclaimed in-progress examination") {
			t.Fatalf("reclaimed = %v, want in-progress examination message", reclaimed)
		}
	})
}

func TestGatherReapEvidenceReapsExitedPredecessorLeaseBlockingSequentialNextNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "board.sqlite3")
	db, err := store.InitFixture(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, end_cause, started_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			"run-item-1-a2-n1", "item-1", "lane-1", "pi", run.StateExited, "normal-exit", now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'free', 0, ?, NULL)`,
			"lane-1", run.LaneStateLeased, "run-item-1-a2-n1"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE lanes SET retention_state = 'leased', lease_epoch = 1 WHERE lane_id = 'lane-1'`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	here := LoopOwner{PID: 4242, Start: "100", Domain: "local"}
	ev, err := GatherReapEvidence(ctx, db, GatherHost[int]{
		StorePath: dbPath,
		ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) {
			return []PendingWorkView[int]{{
				ItemID:      "item-1",
				LaneID:      "lane-1",
				RunID:       "run-item-1-a2-n2",
				ParentRunID: "run-item-1-a2-n1",
				Owner:       &here,
				Ready:       true,
				HasWorkflow: true,
			}}, nil
		},
		IsActive:       func(string) bool { return false },
		RunOutputFiles: func(string) []string { return nil },
	})
	if err != nil {
		t.Fatalf("GatherReapEvidence error = %v", err)
	}
	if len(ev.StaleLeases) != 1 || ev.StaleLeases[0].LaneID != "lane-1" || ev.StaleLeases[0].RunID != "run-item-1-a2-n1" {
		t.Fatalf("StaleLeases = %+v, want exited predecessor run-item-1-a2-n1 on lane-1 to be reaped", ev.StaleLeases)
	}
}

func TestReapDeadLoopRunsReleasesClosedItemReadOnlyGroupLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "board.sqlite3")
	db, err := store.InitFixture(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, started_at INTEGER NOT NULL, refreshed_at INTEGER NOT NULL, next_pass_at INTEGER NOT NULL, ended_at INTEGER, loop_owner TEXT)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT, item_id TEXT, lane_id TEXT, settled INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, kind, title, body_ref, state, updated_at) VALUES (?, 'idea', 'Closed idea', 'items/closed.md', 'in-queue', ?)`,
			"item-closed-ro", now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-closed-ro'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq, runner_pid, runner_start) VALUES (?, ?, ?, ?, ?, ?, 0, '[]', 1, ?, ?)`,
			"run-ro-1", "item-closed-ro", "lane-1", "pi", run.StateRunning, now.UnixMilli(), 99999999, "100"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES (?, ?, ?, ?, 0)`,
			"run-ro-1", "group-ro-1", "item-closed-ro", "lane-1"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'leased', 1, ?, NULL)`,
			"lane-1", run.LaneStateLeased, "group-ro-1"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	here := LoopOwner{PID: 4242, Start: "100", Domain: "local"}
	ev, err := GatherReapEvidence(ctx, db, GatherHost[int]{
		StorePath: dbPath,
		ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) {
			return []PendingWorkView[int]{{
				ItemID:        "item-closed-ro",
				LaneID:        "lane-1",
				RunID:         "run-ro-1",
				ReadOnlyGroup: "group-ro-1",
				Owner:         &here,
				Ready:         true,
				HasParallel:   true,
			}}, nil
		},
		IsActive:       func(string) bool { return false },
		RunOutputFiles: func(string) []string { return nil },
	})
	if err != nil {
		t.Fatalf("GatherReapEvidence error = %v", err)
	}
	if len(ev.StaleLeases) != 1 || ev.StaleLeases[0].LaneID != "lane-1" || ev.StaleLeases[0].RunID != "group-ro-1" {
		t.Fatalf("StaleLeases = %+v, want group-ro-1 on lane-1", ev.StaleLeases)
	}

	var releasedEvents int
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return ReapDeadLoopRuns(ctx, tx, now, ev, ReapTxHost[int]{
			ReadPending: func(*store.Reader) ([]PendingWorkView[int], error) { return nil, nil },
			AppendEffect: func(tx *store.Tx, kind, objectID string, payload any, at time.Time) error {
				if kind == LaneReleasedKind && objectID == "group-ro-1" {
					releasedEvents++
				}
				return nil
			},
			ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
			RetractClaim: func(*store.Tx, int, time.Time) error { return nil },
			CloneRaw:     func(v int) int { return v },
		})
	}); err != nil {
		t.Fatalf("ReapDeadLoopRuns error = %v", err)
	}

	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var laneState string
		var runID sql.NullString
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = 'lane-1'`).Scan(&laneState, &runID); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle || runID.Valid {
			t.Fatalf("lane-1 = (%q, %v), want idle with NULL run_id", laneState, runID)
		}
		var unsettled int
		if err := r.QueryRow(`SELECT COUNT(*) FROM read_only_runs WHERE group_id = 'group-ro-1' AND settled = 0`).Scan(&unsettled); err != nil {
			return err
		}
		if unsettled != 0 {
			t.Fatalf("unsettled read_only_runs = %d, want 0", unsettled)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if releasedEvents == 0 {
		t.Fatalf("expected drain.lane-released event for group-ro-1")
	}
}
