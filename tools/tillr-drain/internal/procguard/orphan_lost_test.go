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
		_, err := tx.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES (?, ?, ?, NULL)`,
			"lane-1", run.LaneStateLeased, "run-1")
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
