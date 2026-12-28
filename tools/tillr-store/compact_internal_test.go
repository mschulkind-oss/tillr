package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/telemetry"
)

func TestCompactInventoryReconcilesRetentionReasons(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE events (seq INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER, kind TEXT, object_id TEXT, payload TEXT)`,
		`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT)`,
		`INSERT INTO items VALUES ('open', 'in-queue')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup %q: %v", stmt, err)
		}
	}
	fixed := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	cutoff := fixed.Add(-14 * 24 * time.Hour).UnixMilli()
	for _, event := range []struct {
		ts                    int64
		kind, object, payload string
	}{
		{cutoff - 1, "drain.pass", "", `{"eligible":true}`},
		{cutoff, "drain.pass", "", `{"boundary":true}`},
		{cutoff - 1, "item.add", "open", `{"protected":true}`},
		{cutoff - 1, "unknown.event", "", `{"other":true}`},
	} {
		if _, err := db.Exec(`INSERT INTO events(ts,kind,object_id,payload) VALUES(?,?,?,?)`, event.ts, event.kind, event.object, event.payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	rep, err := compactStore(context.Background(), compactOptions{StorePath: path, RetainDays: 14, DryRun: true, Now: fixed})
	if err != nil {
		t.Fatal(err)
	}
	reasons := rep.RetainedReasons.NewerThanCutoff + rep.RetainedReasons.HeadAnchor + rep.RetainedReasons.ActiveItem + rep.RetainedReasons.NotEligible
	if rep.TotalEvents != 4 || rep.EligibleCount != 1 || rep.RetainedEvents != 3 || reasons != rep.RetainedEvents {
		t.Fatalf("inventory does not reconcile: %+v reasons=%d", rep, reasons)
	}
	if rep.CutoffSeq != 4 || rep.RetainedReasons.NewerThanCutoff != 1 || rep.RetainedReasons.ActiveItem != 1 || rep.RetainedReasons.HeadAnchor != 1 {
		t.Fatalf("unexpected cutoff/protection buckets: %+v cutoff_seq=%d", rep.RetainedReasons, rep.CutoffSeq)
	}
}

func TestCompactTelemetryDBIdempotentWithFixedNow(t *testing.T) {
	ctx := context.Background()
	telemetryPath := filepath.Join(t.TempDir(), "telemetry.db")
	tdb, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		t.Fatalf("opening telemetry.db: %v", err)
	}

	// Fixed Now inside :00-:09 at UTC midnight to prove boundary determinism.
	fixedNow := time.Date(2026, 5, 2, 0, 5, 0, 0, time.UTC)
	agedBase := fixedNow.Add(-48 * time.Hour).Truncate(time.Hour)
	recentTS := fixedNow.Add(-10 * time.Minute)
	err = telemetry.Append(ctx, tdb, []telemetry.Sample{
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(1 * time.Minute).UnixMilli(), Value: 100},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(2 * time.Minute).UnixMilli(), Value: 200},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: recentTS.UnixMilli(), Value: 50},
	})
	if err != nil {
		_ = tdb.Close()
		t.Fatalf("appending telemetry samples: %v", err)
	}
	if err := tdb.Close(); err != nil {
		t.Fatalf("closing telemetry.db: %v", err)
	}

	opt := telemetryCompactOptions{
		RawHours:     24,
		Rollup5mDays: 7,
		Rollup1hDays: 30,
		Now:          fixedNow,
	}
	rep1, err := compactTelemetryDB(ctx, telemetryPath, opt)
	if err != nil {
		t.Fatalf("first compactTelemetryDB: %v", err)
	}
	if !rep1.Present || rep1.RolledUp == 0 || rep1.PrunedRaw != 2 {
		t.Fatalf("unexpected first compactTelemetryDB report: %+v", rep1)
	}

	rep2, err := compactTelemetryDB(ctx, telemetryPath, opt)
	if err != nil {
		t.Fatalf("second compactTelemetryDB: %v", err)
	}
	if !rep2.Present || rep2.RolledUp != 0 || rep2.PrunedRaw != 0 || rep2.Pruned5m != 0 || rep2.Pruned1h != 0 {
		t.Fatalf("expected zero counts on idempotent second compactTelemetryDB run, got %+v", rep2)
	}
}

func TestCompactDryRunSnapshotReconcilesUnderConcurrentWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`CREATE TABLE events (seq INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER, kind TEXT, object_id TEXT, payload TEXT)`,
		`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT)`,
		`INSERT INTO items VALUES ('open', 'in-queue')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup %q: %v", stmt, err)
		}
	}
	fixed := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	cutoff := fixed.Add(-14 * 24 * time.Hour).UnixMilli()
	for i := 0; i < 20; i++ {
		if _, err := db.Exec(`INSERT INTO events(ts,kind,object_id,payload) VALUES(?,?,?,?)`, cutoff-1000, "drain.pass", "", `{"eligible":true}`); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ctx.Err() == nil; i++ {
			_, _ = db.Exec(`INSERT INTO events(ts,kind,object_id,payload) VALUES(?,?,?,?)`, cutoff+int64(i)+1, "drain.pass", "", `{"live":true}`)
		}
	}()

	for i := 0; i < 15; i++ {
		rep, err := compactStore(context.Background(), compactOptions{StorePath: path, RetainDays: 14, DryRun: true, Now: fixed})
		if err != nil {
			cancel()
			<-done
			t.Fatalf("dry-run iteration %d: %v", i, err)
		}
		reasons := rep.RetainedReasons.NewerThanCutoff + rep.RetainedReasons.HeadAnchor + rep.RetainedReasons.ActiveItem + rep.RetainedReasons.NotEligible
		if rep.TotalEvents != rep.EligibleEvents+rep.RetainedEvents || reasons != rep.RetainedEvents {
			cancel()
			<-done
			t.Fatalf("iteration %d failed atomic snapshot reconciliation: total=%d eligible=%d retained=%d reasons=%d (%+v)",
				i, rep.TotalEvents, rep.EligibleEvents, rep.RetainedEvents, reasons, rep.RetainedReasons)
		}
	}
	cancel()
	<-done
}
