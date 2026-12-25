package statepartitiontest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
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
		stmts = append([]string{
			"CREATE TABLE IF NOT EXISTS node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL UNIQUE, outcome TEXT NOT NULL, PRIMARY KEY(item_id,attempt,node_id))",
			"CREATE TABLE IF NOT EXISTS landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, verdict_id TEXT NOT NULL, result TEXT NOT NULL, base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL, trunk_after TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'final')",
			"CREATE TABLE IF NOT EXISTS backend_windows (backend TEXT PRIMARY KEY, kind TEXT NOT NULL, fraction REAL NOT NULL, status TEXT NOT NULL, reset_at INTEGER NOT NULL, run_id TEXT NOT NULL, closure_state TEXT NOT NULL DEFAULT 'closed', window_gen INTEGER NOT NULL DEFAULT 1)",
			"CREATE TABLE IF NOT EXISTS trunk_proofs (trunk_sha TEXT PRIMARY KEY, proof_epoch INTEGER NOT NULL DEFAULT 1, state TEXT NOT NULL DEFAULT 'unproved', updated_at INTEGER NOT NULL DEFAULT 0)",
		}, stmts...)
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
	if state == "in-queue" || state == "not-started" {
		return "INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "','t','" + state + "',1)"
	}
	if state == "paused" || state == "in-progress" {
		return "DROP TRIGGER IF EXISTS items_sm_insert; DROP TRIGGER IF EXISTS items_sm_update; DROP TRIGGER IF EXISTS items_sm_delete; INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "','t','" + state + "',1)"
	}
	return "INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "','t','in-queue',1); UPDATE items SET state = '" + state + "' WHERE item_id = '" + id + "'"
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
func readOnlyRun(runID, groupID, itemID, laneID, settled string) string {
	return "INSERT INTO read_only_runs (run_id,group_id,item_id,lane_id,settled) VALUES ('" + runID + "','" + groupID + "','" + itemID + "','" + laneID + "'," + settled + ")"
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

func kinds(fs []statepartition.Fault) map[string]string {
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
		snapshot, err := statepartition.ReadSnapshotForItems(r, []string{"blocked-run", "paused-lease", "landed-bare", "open-final", "held-new"})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"blocked-run": statepartition.FaultBlockedRunning, "paused-lease": statepartition.FaultBlockedLeased,
			"landed-bare": statepartition.FaultLandedNoReceipt, "open-final": statepartition.FaultFinalReceiptOpen, "held-new": statepartition.FaultHoldViolatedByRun,
		}
		fs := statepartition.Reconcile(snapshot)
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
		fs, err := statepartition.ReconcileSnapshot(r)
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
		if _, err := statepartition.ReconcileSnapshot(r); err != nil {
			t.Fatal(err)
		}
		if _, err := statepartition.PartitionSnapshot(r); err != nil {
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
		"terminal": statepartition.BucketTerminal, "active": statepartition.BucketActive, "settling": statepartition.BucketSettling, "held": statepartition.BucketHeld,
		"ready": statepartition.BucketReady, "waits": statepartition.BucketNotReady, "fresh": statepartition.BucketNotReady, "bad": statepartition.BucketInvalid,
	}
	read(t, path, func(r *store.Reader) {
		p, err := statepartition.PartitionSnapshotForItems(r, []string{"terminal", "active", "settling", "held", "ready", "waits", "fresh", "bad"})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Placements) != len(want) {
			t.Fatalf("placements = %d, want %d", len(p.Placements), len(want))
		}
		seen := map[string]bool{}
		valid := map[string]bool{}
		for _, b := range statepartition.Buckets {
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
		p, err := statepartition.PartitionSnapshot(r)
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
		if err := statepartition.Observe(ctx, path, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	read(t, path, func(r *store.Reader) {
		var n int
		var state string
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, statepartition.MismatchKind).Scan(&n); err != nil || n != 1 {
			t.Fatalf("mismatch events = %d, err %v; an unchanged mismatch records once", n, err)
		}
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='a'`).Scan(&state); err != nil || state != "blocked" {
			t.Fatalf("state = %q, err %v", state, err)
		}
	})
}

func TestReconcileDetectsSharedStateContradictions(t *testing.T) {
	t.Parallel()
	t.Run("cross-item-lease-collision", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-a", "in-queue"), run("r1", "item-a", "l1", "running"),
			item("item-b", "in-queue"), run("r2", "item-b", "l1", "running"),
			lane("l1", "r1", "99"),
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if !blast.GlobalHalt {
				t.Fatalf("expected GlobalHalt on cross-item lease collision, got %+v", blast)
			}
			found := false
			for _, f := range blast.Faults {
				if f.Kind == statepartition.FaultCrossItemLeaseCollision && f.Scope == statepartition.ScopeShared {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected statepartition.FaultCrossItemLeaseCollision with statepartition.ScopeShared, got %+v", blast.Faults)
			}
		})
	})

	t.Run("trunk-proof-contradiction", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-ok", "in-queue"),
			`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('deadbeef', 0, 'corrupt', 1)`,
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if !blast.GlobalHalt || blast.AllowsItem("item-ok") {
				t.Fatalf("expected GlobalHalt on trunk_proofs contradiction, got %+v", blast)
			}
			if len(blast.Faults) != 1 || blast.Faults[0].Kind != statepartition.FaultTrunkProofContradiction || blast.Faults[0].Scope != statepartition.ScopeShared {
				t.Fatalf("faults = %+v", blast.Faults)
			}
		})
	})

	t.Run("backend-closure-contradiction", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-ok", "in-queue"),
			`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('pi', 'five_hour', 1.0, 'rejected', 0, 'r1', 'closed', 1)`,
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if !blast.GlobalHalt || blast.AllowsItem("item-ok") {
				t.Fatalf("expected GlobalHalt on backend_windows contradiction, got %+v", blast)
			}
			if len(blast.Faults) != 1 || blast.Faults[0].Kind != statepartition.FaultBackendClosureContradiction || blast.Faults[0].Scope != statepartition.ScopeShared {
				t.Fatalf("faults = %+v", blast.Faults)
			}
		})
	})
}

func TestAssessBlastRadiusOQTSM3(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("bad", "blocked"), run("r1", "bad", "l1", "running"),
		item("dep", "in-queue"), `INSERT INTO item_edges (item_id, blocked_by) VALUES ('dep', 'bad')`,
		item("ok", "in-queue"),
	)
	read(t, path, func(r *store.Reader) {
		blast, err := statepartition.AssessSnapshot(r)
		if err != nil {
			t.Fatal(err)
		}
		if blast.GlobalHalt {
			t.Fatalf("per-item contradiction must not trigger GlobalHalt: %+v", blast)
		}
		if blast.AllowsItem("bad") {
			t.Fatalf("faulty item 'bad' must be quarantined")
		}
		if blast.AllowsItem("dep") {
			t.Fatalf("dependent item 'dep' in faulty subgraph must be quarantined")
		}
		if !blast.AllowsItem("ok") {
			t.Fatalf("independent item 'ok' must be allowed under OQ-TSM3 Option B")
		}
	})
}

func TestAssessBlastRadiusIgnoresTerminalAndUnrelatedFaults(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("historical", "landed"),
		item("dependent", "in-queue"),
		`INSERT INTO item_edges (item_id, blocked_by) VALUES ('dependent', 'historical')`,
		item("unrelated", "blocked"), run("unrelated-run", "unrelated", "lane-other", "running"),
	)
	read(t, path, func(r *store.Reader) {
		blast, err := statepartition.AssessSnapshot(r)
		if err != nil {
			t.Fatal(err)
		}
		if !blast.AllowsItem("dependent") {
			t.Fatalf("terminal historical fault quarantined dependent: %s", blast.RefusalReason("dependent"))
		}
		if blast.AllowsItem("unrelated") {
			t.Fatal("active unrelated fault was not quarantined at its own root")
		}
	})
}

func TestEvaluateAndRecordEmitsStructuredEventAndClearsWithoutMutation(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("bad", "blocked"), run("r1", "bad", "l1", "running"),
		item("ok", "in-queue"),
	)
	ctx := context.Background()
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	blast, err := statepartition.EvaluateAndRecord(ctx, s, "test-source", now)
	if err != nil {
		t.Fatal(err)
	}
	if !blast.HasFaults() || blast.GlobalHalt || blast.AllowsItem("bad") || !blast.AllowsItem("ok") {
		t.Fatalf("unexpected blast radius: %+v", blast)
	}
	// Repeat evaluation with identical faults must not append a duplicate event.
	if _, err := statepartition.EvaluateAndRecord(ctx, s, "test-source", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var count int
	var raw string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, statepartition.ReconciliationFaultKind).Scan(&count); err != nil {
			return err
		}
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, statepartition.ReconciliationFaultKind).Scan(&raw)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("reconciliation event count = %d, want 1", count)
	}
	var payload statepartition.ReconciliationEventPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Source != "test-source" || payload.GlobalHalt || len(payload.Faults) != 1 || len(payload.QuarantinedItems) != 1 || payload.QuarantinedItems[0] != "bad" {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	// Clear the contradiction and verify statepartition.EvaluateAndRecord emits a cleared event.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET state='done' WHERE run_id='r1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	blast2, err := statepartition.EvaluateAndRecord(ctx, s, "test-source", now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if blast2.HasFaults() || !blast2.AllowsItem("bad") {
		t.Fatalf("expected cleared blast radius, got %+v", blast2)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, statepartition.ReconciliationFaultKind).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("reconciliation event count after clear = %d, want 2", count)
	}
}

// An attempt row left `running` after its run exited (a settle failure never closed it)
// is not a live attempt: the item must not be partitioned active, or clear-fault and
// retry refuse it forever.
func TestExitedRunWithUnclosedAttemptIsNotActive(t *testing.T) {
	t.Parallel()
	path := newStore(t,
		item("stuck", "in-queue"), run("nr-stuck1", "stuck", "l1", "exited"), attempt("stuck", "1"),
		item("live", "in-queue"), run("nr-live1", "live", "l2", "running"), attempt("live", "1"),
	)
	read(t, path, func(r *store.Reader) {
		for name, snap := range map[string]func() (statepartition.Partition, error){
			"full": func() (statepartition.Partition, error) { return statepartition.PartitionSnapshot(r) },
			"scoped": func() (statepartition.Partition, error) {
				return statepartition.PartitionSnapshotForItems(r, []string{"stuck", "live"})
			},
		} {
			p, err := snap()
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Of("stuck"); got == statepartition.BucketActive {
				t.Errorf("%s: stuck item bucket = %q, want not active", name, got)
			}
			if got := p.Of("live"); got != statepartition.BucketActive {
				t.Errorf("%s: live item bucket = %q, want active", name, got)
			}
		}
	})
}

func TestReconcileAllowsReadOnlyGroupMembersAndFlagsCollisions(t *testing.T) {
	t.Parallel()

	t.Run("concurrent-post-gate-readers-in-shared-group", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-review", "in-queue"),
			item("item-other", "in-queue"),
			lane("l1", "item-review-pgr-abc-judge", "NULL"),
			run("item-review-pgr-compliance-1", "item-review", "l1", "running"),
			run("item-review-pgr-landing-1", "item-review", "l1", "running"),
			readOnlyRun("item-review-pgr-compliance-1", "item-review-pgr-abc-judge", "item-review", "l1", "0"),
			readOnlyRun("item-review-pgr-landing-1", "item-review-pgr-abc-judge", "item-review", "l1", "0"),
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if blast.GlobalHalt || blast.HasFaults() || !blast.AllowsItem("item-other") {
				t.Fatalf("expected no faults for concurrent readers in shared group, got %+v", blast)
			}
			for name, snap := range map[string]func() (statepartition.Partition, error){
				"full": func() (statepartition.Partition, error) { return statepartition.PartitionSnapshot(r) },
				"scoped": func() (statepartition.Partition, error) {
					return statepartition.PartitionSnapshotForItems(r, []string{"item-review"})
				},
			} {
				p, err := snap()
				if err != nil {
					t.Fatal(err)
				}
				if got := p.Of("item-review"); got != statepartition.BucketActive {
					t.Errorf("%s: item-review bucket = %q, want %q (faults=%+v)", name, got, statepartition.BucketActive, p.Faults)
				}
			}
		})
	})

	t.Run("single-reader-in-group-lease", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-review", "in-queue"),
			lane("l1", "item-review-pgr-abc-judge", "NULL"),
			run("item-review-pgr-compliance-1", "item-review", "l1", "running"),
			readOnlyRun("item-review-pgr-compliance-1", "item-review-pgr-abc-judge", "item-review", "l1", "0"),
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if blast.GlobalHalt || blast.HasFaults() {
				t.Fatalf("expected no faults for single reader in leased group, got %+v", blast)
			}
		})
	})

	t.Run("paired-post-gate-readers-without-lane-lease", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-review", "in-queue"),
			item("item-other", "in-queue"),
			`INSERT INTO lanes (lane_id,state,run_id,leased_until) VALUES ('desk-fast-gate-runtime','idle',NULL,NULL)`,
			`INSERT INTO runs (run_id,item_id,lane_id,backend,seat,state,started_at,finished_at) VALUES ('item-review-pgr-landing-1-judge-fresh','item-review','desk-fast-gate-runtime','b','review','running',1,0)`,
			`INSERT INTO runs (run_id,item_id,lane_id,backend,seat,state,started_at,finished_at) VALUES ('item-review-pgr-compliance-1-judge-fresh','item-review','desk-fast-gate-runtime','b','compliance','running',1,0)`,
			readOnlyRun("item-review-pgr-landing-1-judge-fresh", "item-review-pgr-abc-judge", "item-review", "desk-fast-gate-runtime", "0"),
			readOnlyRun("item-review-pgr-compliance-1-judge-fresh", "item-review-pgr-abc-judge", "item-review", "desk-fast-gate-runtime", "0"),
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if blast.GlobalHalt || blast.HasFaults() || !blast.AllowsItem("item-other") {
				t.Fatalf("expected no faults for paired post-gate readers without lane lease, got %+v", blast)
			}
		})
	})

	t.Run("paired-review-and-compliance-seats-without-read-only-group-or-lease", func(t *testing.T) {
		t.Parallel()
		path := newStore(t,
			item("item-review", "in-queue"),
			item("item-other", "in-queue"),
			`INSERT INTO runs (run_id,item_id,lane_id,backend,seat,state,started_at,finished_at) VALUES ('pgr-review-1','item-review','l1','b','review','running',1,0)`,
			`INSERT INTO runs (run_id,item_id,lane_id,backend,seat,state,started_at,finished_at) VALUES ('pgr-compliance-1','item-review','l1','b','compliance','running',1,0)`,
		)
		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if blast.GlobalHalt || blast.HasFaults() || !blast.AllowsItem("item-other") {
				t.Fatalf("expected no faults for paired review+compliance runs on same item without lease, got %+v", blast)
			}
		})
	})

	cases := []struct {
		name  string
		stmts []string
	}{
		{
			name: "writer-alongside-reader",
			stmts: []string{
				item("item-a", "in-queue"),
				lane("l1", "grp-a", "NULL"),
				run("reader-1", "item-a", "l1", "running"),
				run("writer-1", "item-a", "l1", "running"),
				readOnlyRun("reader-1", "grp-a", "item-a", "l1", "0"),
			},
		},
		{
			name: "mismatched-group-reader",
			stmts: []string{
				item("item-a", "in-queue"),
				lane("l1", "grp-a", "NULL"),
				run("reader-1", "item-a", "l1", "running"),
				run("reader-2", "item-a", "l1", "running"),
				readOnlyRun("reader-1", "grp-a", "item-a", "l1", "0"),
				readOnlyRun("reader-2", "grp-b", "item-a", "l1", "0"),
			},
		},
		{
			name: "same-group-cross-item-readers",
			stmts: []string{
				item("item-a", "in-queue"),
				item("item-b", "in-queue"),
				lane("l1", "grp-a", "NULL"),
				run("reader-1", "item-a", "l1", "running"),
				run("reader-2", "item-b", "l1", "running"),
				readOnlyRun("reader-1", "grp-a", "item-a", "l1", "0"),
				readOnlyRun("reader-2", "grp-a", "item-b", "l1", "0"),
			},
		},
		{
			name: "settled-reader-still-running",
			stmts: []string{
				item("item-a", "in-queue"),
				lane("l1", "grp-a", "NULL"),
				run("reader-1", "item-a", "l1", "running"),
				readOnlyRun("reader-1", "grp-a", "item-a", "l1", "1"),
			},
		},
		{
			name: "readers-on-lane-leased-to-other-run",
			stmts: []string{
				item("item-a", "in-queue"),
				lane("l1", "other-run", "99"),
				run("reader-1", "item-a", "l1", "running"),
				run("reader-2", "item-a", "l1", "running"),
				readOnlyRun("reader-1", "grp-a", "item-a", "l1", "0"),
				readOnlyRun("reader-2", "grp-a", "item-a", "l1", "0"),
			},
		},
		{
			name: "distinct-items-without-lane-lease",
			stmts: []string{
				item("item-a", "in-queue"),
				item("item-b", "in-queue"),
				`INSERT INTO runs (run_id,item_id,lane_id,backend,seat,state,started_at,finished_at) VALUES ('pgr-review-a','item-a','l1','b','review','running',1,0)`,
				`INSERT INTO runs (run_id,item_id,lane_id,backend,seat,state,started_at,finished_at) VALUES ('pgr-compliance-b','item-b','l1','b','compliance','running',1,0)`,
			},
		},
		{
			name: "two-writers-same-item-without-lane-lease",
			stmts: []string{
				item("item-a", "in-queue"),
				run("writer-1", "item-a", "l1", "running"),
				run("writer-2", "item-a", "l1", "running"),
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := newStore(t, tc.stmts...)
			read(t, path, func(r *store.Reader) {
				blast, err := statepartition.AssessSnapshot(r)
				if err != nil {
					t.Fatal(err)
				}
				if !blast.GlobalHalt {
					t.Fatalf("expected GlobalHalt for %s, got %+v", tc.name, blast)
				}
				found := false
				for _, f := range blast.Faults {
					if f.Kind == statepartition.FaultCrossItemLeaseCollision && f.Scope == statepartition.ScopeShared {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected %s with statepartition.ScopeShared for %s, got %+v", statepartition.FaultCrossItemLeaseCollision, tc.name, blast.Faults)
				}
			})
		})
	}
}

func splitPartID(parentID, label string) string {
	sum := sha256.Sum256([]byte(parentID + "\x00" + label))
	return fmt.Sprintf("item-part-%x", sum)
}

func splitRow(parentID, stmtJSON string) string {
	return fmt.Sprintf("INSERT INTO item_splits (parent_id, statement) VALUES ('%s', '%s')", parentID, stmtJSON)
}

func TestReconcileSplitParentLandedWithoutReceipt(t *testing.T) {
	t.Parallel()

	t.Run("landed-split-parent-with-open-dependent-and-non-split-landed-item", func(t *testing.T) {
		t.Parallel()
		parentID := "item-split-parent"
		part1 := splitPartID(parentID, "part-1")
		part2 := splitPartID(parentID, "part-2")
		optPart := splitPartID(parentID, "opt-part")

		stmt := `{"parts":[{"label":"part-1","required":true},{"label":"part-2","required":true},{"label":"opt-part","required":false}]}`
		path := newStore(t,
			item(parentID, "landed"),
			item(part1, "landed"), landing("l-p1", part1, "final"),
			item(part2, "landed"), landing("l-p2", part2, "final"),
			item(optPart, "in-queue"),
			splitRow(parentID, stmt),
			item("item-dependent", "in-queue"),
			`INSERT INTO item_edges (item_id, blocked_by) VALUES ('item-dependent', '`+parentID+`')`,
			item("item-bare-landed", "landed"),
		)

		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshotForItems(r, []string{parentID, "item-dependent", "item-bare-landed"})
			if err != nil {
				t.Fatal(err)
			}
			if blast.GlobalHalt {
				t.Fatalf("unexpected GlobalHalt: %+v", blast)
			}
			if !blast.AllowsItem(parentID) {
				t.Fatalf("landed split parent %s must not be quarantined; faults=%+v", parentID, blast.Faults)
			}
			if !blast.AllowsItem("item-dependent") {
				t.Fatalf("open dependent item-dependent must not be quarantined; reason=%q", blast.RefusalReason("item-dependent"))
			}
			if !blast.AllowsItem("item-bare-landed") {
				t.Fatalf("terminal historical fault must not quarantine item-bare-landed")
			}
			if len(blast.Faults) != 1 || blast.Faults[0].Kind != statepartition.FaultLandedNoReceipt || blast.Faults[0].ItemID != "item-bare-landed" {
				t.Fatalf("faults = %+v, want only statepartition.FaultLandedNoReceipt for item-bare-landed", blast.Faults)
			}

			for name, snap := range map[string]func() (statepartition.Partition, error){
				"active": func() (statepartition.Partition, error) { return statepartition.PartitionSnapshot(r) },
				"scoped": func() (statepartition.Partition, error) {
					return statepartition.PartitionSnapshotForItems(r, []string{parentID, "item-dependent"})
				},
			} {
				p, err := snap()
				if err != nil {
					t.Fatal(err)
				}
				wantParent := statepartition.BucketTerminal
				if name == "active" {
					wantParent = "" // The active sweep does not place finished blockers.
				}
				if got := p.Of(parentID); got != wantParent {
					t.Errorf("%s: parent bucket = %q, want %q (faults=%+v)", name, got, wantParent, p.Faults)
				}
				if got := p.Of("item-dependent"); got != statepartition.BucketReady {
					t.Errorf("%s: dependent bucket = %q, want %q (faults=%+v)", name, got, statepartition.BucketReady, p.Faults)
				}
			}
		})
	})

	t.Run("landed-split-parent-with-unlanded-required-part-still-faults", func(t *testing.T) {
		t.Parallel()
		parentID := "item-split-unlanded-part"
		part1 := splitPartID(parentID, "part-1")
		part2 := splitPartID(parentID, "part-2")

		stmt := `{"parts":[{"label":"part-1","required":true},{"label":"part-2","required":true}]}`
		path := newStore(t,
			item(parentID, "landed"),
			item(part1, "landed"), landing("l-p1", part1, "final"),
			item(part2, "in-queue"),
			splitRow(parentID, stmt),
			item("item-dependent", "in-queue"),
			`INSERT INTO item_edges (item_id, blocked_by) VALUES ('item-dependent', '`+parentID+`')`,
		)

		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshotForItems(r, []string{parentID, "item-dependent"})
			if err != nil {
				t.Fatal(err)
			}
			if !blast.AllowsItem(parentID) || !blast.AllowsItem("item-dependent") {
				t.Fatalf("terminal parent fault quarantined the terminal subgraph, got %+v", blast)
			}
			if len(blast.Faults) != 1 || blast.Faults[0].Kind != statepartition.FaultLandedNoReceipt || blast.Faults[0].ItemID != parentID {
				t.Fatalf("faults = %+v, want statepartition.FaultLandedNoReceipt for %s", blast.Faults, parentID)
			}
		})
	})

	t.Run("landed-split-parent-with-required-part-missing-receipt-still-faults", func(t *testing.T) {
		t.Parallel()
		parentID := "item-split-part-no-receipt"
		part1 := splitPartID(parentID, "part-1")

		stmt := `{"parts":[{"label":"part-1","required":true}]}`
		path := newStore(t,
			item(parentID, "landed"),
			item(part1, "landed"),
			splitRow(parentID, stmt),
		)

		read(t, path, func(r *store.Reader) {
			snapshot, err := statepartition.ReadSnapshotForItems(r, []string{parentID, part1})
			if err != nil {
				t.Fatal(err)
			}
			got := kinds(statepartition.Reconcile(snapshot))
			if got[parentID] != statepartition.FaultLandedNoReceipt || got[part1] != statepartition.FaultLandedNoReceipt {
				t.Fatalf("got faults %v, want %s for both %s and %s", got, statepartition.FaultLandedNoReceipt, parentID, part1)
			}
		})
	})

	t.Run("nested-split-parent-and-replaced-part", func(t *testing.T) {
		t.Parallel()
		rootID := "item-root-split"
		replacedPart := splitPartID(rootID, "old-part")
		childSplit := splitPartID(rootID, "child-split")
		grandChild := splitPartID(childSplit, "leaf")

		rootStmt := `{"parts":[{"label":"old-part","required":true,"replaced_by":["child-split"]},{"label":"child-split","required":true}]}`
		childStmt := `{"parts":[{"label":"leaf","required":true}]}`
		path := newStore(t,
			item(rootID, "landed"),
			item(replacedPart, "closed"),
			item(childSplit, "landed"),
			item(grandChild, "landed"), landing("l-gc", grandChild, "final"),
			splitRow(rootID, rootStmt),
			splitRow(childSplit, childStmt),
			item("item-dep", "in-queue"),
			`INSERT INTO item_edges (item_id, blocked_by) VALUES ('item-dep', '`+rootID+`')`,
		)

		read(t, path, func(r *store.Reader) {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				t.Fatal(err)
			}
			if blast.HasFaults() || !blast.AllowsItem(rootID) || !blast.AllowsItem("item-dep") {
				t.Fatalf("expected zero faults for nested landed split, got %+v", blast)
			}
			p, err := statepartition.PartitionSnapshotForItems(r, []string{rootID, "item-dep"})
			if err != nil {
				t.Fatal(err)
			}
			if p.Of(rootID) != statepartition.BucketTerminal || p.Of("item-dep") != statepartition.BucketReady {
				t.Fatalf("scoped partition = %+v, want %s terminal and item-dep ready", p, rootID)
			}
		})
	})
}
