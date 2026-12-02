package statepartition

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-land/land"
	_ "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func newStore(t *testing.T, stmts ...string) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts = append([]string{"CREATE TABLE IF NOT EXISTS node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL UNIQUE, outcome TEXT NOT NULL, PRIMARY KEY(item_id,attempt,node_id))"}, stmts...)
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	return path
}

func item(id, state string) string {
	return "INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "','t','" + state + "',1)"
}
func run(id, itemID, lane, state string) string {
	return "INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('" + id + "','" + itemID + "','" + lane + "','b','" + state + "',1,0)"
}
func lane(id, runID, until string) string {
	return "INSERT INTO lanes (lane_id,state,run_id,leased_until) VALUES ('" + id + "','leased','" + runID + "'," + until + ")"
}
func landing(id, itemID, kind string) string {
	return "INSERT INTO landings (landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,kind) VALUES ('" + id + "','" + itemID + "','r','v','landed','b','h','t','a','" + kind + "')"
}
func attempt(itemID string, n string) string {
	return "INSERT INTO node_runs (item_id,attempt,node_id,run_id,outcome) VALUES ('" + itemID + "'," + n + ",'build','nr-" + itemID + n + "','running')"
}

func read(t *testing.T, path string, fn func(*store.Reader)) {
	t.Helper()
	s, err := store.Open(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { fn(r); return nil }); err != nil {
		t.Fatal(err)
	}
}

func kinds(fs []Fault) map[string]string {
	out := map[string]string{}
	for _, f := range fs {
		out[f.ItemID] = f.Kind
	}
	return out
}

func TestReconcileFlagsContradictoryTuples(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("blocked-run", "blocked"), run("r1", "blocked-run", "l1", "running"),
		item("paused-lease", "paused"), run("r2", "paused-lease", "l2", "done"), lane("l2", "r2", "99"),
		item("landed-bare", "landed"),
		item("open-final", "in-queue"), landing("g1", "open-final", "final"),
		item("held-new", "in-queue"), attempt("held-new", "3"),
		"INSERT INTO holds (hold_id, item_id, state, cause, authorized_mover, release_after_attempt, created_at, updated_at) VALUES ('h1','held-new','active','gate-stall','operator',2,1,1)",
	)
	read(t, path, func(r *store.Reader) {
		fs, err := ReconcileSnapshot(r)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"blocked-run": FaultBlockedRunning, "paused-lease": FaultBlockedLeased,
			"landed-bare": FaultLandedNoReceipt, "open-final": FaultFinalReceiptOpen, "held-new": FaultHoldViolatedByRun,
		}
		got := kinds(fs)
		for id, k := range want {
			if got[id] != k {
				t.Errorf("%s: kind %q, want %q (all %v)", id, got[id], k, got)
			}
		}
		if len(fs) != len(want) {
			t.Errorf("faults = %d, want %d: %+v", len(fs), len(want), fs)
		}
	})
}

func TestReconcilePassesLegitimateInFlightTuples(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("worker", "in-queue"), run("r1", "worker", "l1", "running"), lane("l1", "r1", "99"), attempt("worker", "1"),
		item("verify", "in-queue"), run("r2", "verify", "l2", "done"), lane("l2", "r2", "NULL"),
		item("early", "in-queue"), landing("g1", "early", "early"),
		item("examine", "blocked"), run("r3", "examine", "l3", "done"), lane("l3", "r3", "NULL"),
		item("done", "landed"), landing("g2", "done", "final"),
		"INSERT INTO holds (hold_id, item_id, state, cause, authorized_mover, release_after_attempt, created_at, updated_at) VALUES ('h1','worker','active','gate-stall','operator',1,1,1)",
	)
	read(t, path, func(r *store.Reader) {
		fs, err := ReconcileSnapshot(r)
		if err != nil {
			t.Fatal(err)
		}
		if len(fs) != 0 {
			t.Fatalf("legitimate tuples flagged: %+v", fs)
		}
	})
}

func TestReconcileDoesNotMutateTheStore(t *testing.T) {
	t.Parallel()
	path := newStore(t, item("a", "blocked"), run("r1", "a", "l1", "running"))
	count := func() (n int) {
		read(t, path, func(r *store.Reader) {
			if err := r.QueryRow(`SELECT (SELECT count(*) FROM events)*1000+(SELECT count(*) FROM items)*100+(SELECT count(*) FROM runs)`).Scan(&n); err != nil {
				t.Fatal(err)
			}
		})
		return n
	}
	before := count()
	read(t, path, func(r *store.Reader) {
		if _, err := ReconcileSnapshot(r); err != nil {
			t.Fatal(err)
		}
		if _, err := PartitionSnapshot(r); err != nil {
			t.Fatal(err)
		}
	})
	if after := count(); after != before {
		t.Fatalf("store changed: %d -> %d", before, after)
	}
}

func TestPartitionPlacesEveryItemInOneBucket(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("terminal", "closed"),
		item("active", "in-queue"), run("r1", "active", "l1", "running"),
		item("settling", "in-queue"), run("r2", "settling", "l2", "done"), lane("l2", "r2", "NULL"),
		item("held", "blocked"),
		item("ready", "in-queue"),
		item("waits", "in-queue"), "INSERT INTO item_edges (item_id, blocked_by) VALUES ('waits','ready')",
		item("fresh", "not-started"),
		item("bad", "landed"),
	)
	want := map[string]string{
		"terminal": BucketTerminal, "active": BucketActive, "settling": BucketSettling, "held": BucketHeld,
		"ready": BucketReady, "waits": BucketNotReady, "fresh": BucketNotReady, "bad": BucketInvalid,
	}
	read(t, path, func(r *store.Reader) {
		p, err := PartitionSnapshot(r)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Placements) != len(want) {
			t.Fatalf("placements = %d, want %d", len(p.Placements), len(want))
		}
		seen := map[string]bool{}
		valid := map[string]bool{}
		for _, b := range Buckets {
			valid[b] = true
		}
		for _, pl := range p.Placements {
			if seen[pl.ItemID] || !valid[pl.Bucket] || pl.Reason == "" || len(pl.Evidence) == 0 {
				t.Errorf("bad placement %+v", pl)
			}
			seen[pl.ItemID] = true
			if pl.Bucket != want[pl.ItemID] {
				t.Errorf("%s in %s, want %s", pl.ItemID, pl.Bucket, want[pl.ItemID])
			}
		}
	})
}

func TestPartitionReadsAnEmptyStore(t *testing.T) {
	t.Parallel()
	path := newStore(t)
	read(t, path, func(r *store.Reader) {
		p, err := PartitionSnapshot(r)
		if err != nil || len(p.Placements) != 0 {
			t.Fatalf("p=%+v err=%v", p, err)
		}
	})
}

func TestObserveRecordsAMismatchOnceAndLeavesItemsAlone(t *testing.T) {
	t.Parallel()
	path := newStore(t, item("a", "blocked"), run("r1", "a", "l1", "running"))
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := Observe(ctx, path, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	read(t, path, func(r *store.Reader) {
		var n int
		var state string
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, MismatchKind).Scan(&n); err != nil || n != 1 {
			t.Fatalf("mismatch events = %d, err %v; an unchanged mismatch records once", n, err)
		}
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='a'`).Scan(&state); err != nil || state != "blocked" {
			t.Fatalf("state = %q, err %v", state, err)
		}
	})
}
