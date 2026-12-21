package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyProjectsActiveDependencyQuarantineRoot(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-root", "item-dependent")
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, q := range []string{
			`UPDATE items SET state='blocked' WHERE item_id='item-root'`,
			`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('run-root','item-root','lane-root','fixture','running',1,0)`,
			`INSERT INTO item_edges (item_id,blocked_by,kind) VALUES ('item-dependent','item-root','blocked_by')`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	})

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var ans WhyAnswer
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		ans, err = Why(rd, Pass{StorePath: f.storePath, Root: f.root, Now: now.Format(time.RFC3339)}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var dependent *WhyRow
	for i := range ans.Rows {
		if ans.Rows[i].ItemID == "item-dependent" {
			dependent = &ans.Rows[i]
		}
	}
	if dependent == nil {
		t.Fatalf("Why omitted item-dependent: %+v", ans.Rows)
	}
	if dependent.Decision.Action != ActionHold || dependent.StatusBucket == statepartition.BucketReady || ans.Summary.CouldRun != 0 {
		t.Fatalf("Why projected quarantined dependency as runnable: row=%+v summary=%+v", dependent, ans.Summary)
	}
	if !strings.Contains(dependent.Why, "item-root") || !strings.Contains(dependent.Why, "faulty dependency subgraph") {
		t.Fatalf("Why did not name faulty root: %+v", dependent)
	}
}

func TestWhyUsesSharedPartition(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var ans WhyAnswer
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		ans, err = Why(rd, Pass{StorePath: f.storePath, Root: f.root, Now: now.Format(time.RFC3339)}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(ans.Rows) != 1 || ans.Rows[0].StatusBucket != statepartition.BucketReady {
		t.Fatalf("Why rows = %+v, want item-a in bucket %q", ans.Rows, statepartition.BucketReady)
	}
	if ans.Summary.BucketCounts[statepartition.BucketReady] != 1 {
		t.Fatalf("BucketCounts = %+v, want ready=1", ans.Summary.BucketCounts)
	}

	// Create an impossible cross-table tuple: item-a blocked while a run is running.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-live', 'item-a', 'lane-1', 'fixture', 'running', ?, 0)`, now.UnixMilli())
		return err
	})

	// AuthorizeRetry must refuse on BucketInvalid.
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID:    "item-a",
			RunID:     "run-live",
			By:        "operator",
			Why:       "test",
			At:        now,
			StorePath: f.storePath,
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "invalid cross-table state tuple") {
		t.Fatalf("AuthorizeRetry on invalid tuple = %v, want invalid cross-table state tuple refusal", err)
	}

	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		ans, err = Why(rd, Pass{StorePath: f.storePath, Root: f.root, Now: now.Format(time.RFC3339)}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(ans.Rows) != 1 || ans.Rows[0].StatusBucket != statepartition.BucketInvalid {
		t.Fatalf("Why rows on invalid tuple = %+v, want bucket %q", ans.Rows, statepartition.BucketInvalid)
	}
}
