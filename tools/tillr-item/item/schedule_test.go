package item_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestScheduleMigrationFromPreviousSchemaVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(scratch(t), "board.sqlite3")
	created, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("creating store: %v", err)
	}
	exec(t, created, `INSERT INTO items(item_id,title,state,updated_at) VALUES ('item-legacy','Legacy','in-queue',1000)`)
	if err := created.Close(); err != nil {
		t.Fatalf("closing store: %v", err)
	}

	restorePreScheduleShape(t, path, store.SchemaVersion-1)

	repaired, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("opening store at previous schema version: %v", err)
	}
	for _, col := range []string{"due_at", "recur_interval_ms"} {
		if got := columnDeclaration(t, repaired, "items", col); got != "INTEGER|null|" {
			repaired.Close()
			t.Fatalf("repaired items.%s = %q, want INTEGER|null|", col, got)
		}
	}
	version, err := repaired.SchemaVersion()
	if err != nil {
		repaired.Close()
		t.Fatalf("reading repaired schema version: %v", err)
	}
	if version != store.SchemaVersion {
		repaired.Close()
		t.Fatalf("repaired schema version = %d, want %d", version, store.SchemaVersion)
	}
	if err := repaired.ReadTx(ctx, func(r *store.Reader) error {
		env, err := item.ReadStored(r, "item-legacy", t.TempDir())
		if err != nil {
			return err
		}
		var got map[string]any
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			return err
		}
		if _, ok := got["due_at"]; ok {
			t.Fatalf("legacy item has due_at = %v, want omitted", got["due_at"])
		}
		if _, ok := got["recur_interval_ms"]; ok {
			t.Fatalf("legacy item has recur_interval_ms = %v, want omitted", got["recur_interval_ms"])
		}
		summaries, err := item.ListSummaries(r, nil)
		if err != nil {
			return err
		}
		if len(summaries) != 1 || summaries[0].DueAt != nil || summaries[0].RecurIntervalMs != nil {
			t.Fatalf("legacy summary = %+v, want nil schedule fields", summaries)
		}
		return nil
	}); err != nil {
		repaired.Close()
		t.Fatalf("reading legacy item after migration: %v", err)
	}
	if err := repaired.Close(); err != nil {
		t.Fatalf("closing repaired store: %v", err)
	}

	// Second open is idempotent.
	again, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("second open failed: %v", err)
	}
	defer again.Close()
	for _, col := range []string{"due_at", "recur_interval_ms"} {
		var cols int
		if err := again.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM pragma_table_info('items') WHERE name = ?`, col).Scan(&cols)
		}); err != nil {
			t.Fatalf("counting %s: %v", col, err)
		}
		if cols != 1 {
			t.Fatalf("second open left %d %s columns, want 1", cols, col)
		}
	}
}

func restorePreScheduleShape(t *testing.T, path string, prevVersion int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	defer db.Close()
	// The plannable-terminal index names recur_interval_ms, so SQLite refuses to drop the
	// column until the index is gone; the previous schema did not have that index.
	if _, err := db.Exec(`DROP INDEX IF EXISTS items_plannable_terminal`); err != nil {
		t.Fatalf("dropping items_plannable_terminal: %v", err)
	}
	for _, col := range []string{"due_at", "recur_interval_ms"} {
		if _, err := db.Exec(`ALTER TABLE items DROP COLUMN ` + col); err != nil {
			t.Fatalf("dropping items.%s: %v", col, err)
		}
	}
	if _, err := db.Exec(`DELETE FROM schema_migrations`); err != nil {
		t.Fatalf("clearing schema_migrations: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, 0)`, prevVersion); err != nil {
		t.Fatalf("recording version %d: %v", prevVersion, err)
	}
}

func TestScheduleApplyValidationAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(scratch(t), "apply.sqlite3")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	dueMs := at.Add(7 * 24 * time.Hour).UnixMilli()
	sevenDaysMs, err := item.ParseScheduleDurationMs("7d")
	if err != nil {
		t.Fatal(err)
	}
	if sevenDaysMs != 604800000 {
		t.Fatalf("ParseScheduleDurationMs(7d) = %d, want 604800000", sevenDaysMs)
	}

	makeEnv := func(payload map[string]any) record.Envelope {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.RecordKind,
			ID:            "item-sched-1",
			CreatedAt:     at,
			Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
			Payload:       raw,
		}
	}

	basePayload := func() map[string]any {
		return map[string]any{
			"item_id":       "item-sched-1",
			"title":         "Scheduled item",
			"body_ref":      "",
			"state":         "in-queue",
			"criteria":      []map[string]any{{"criterion_id": "c1", "text": "done", "state": ""}},
			"blocked_by":    []string{},
			"allowed_paths": []string{},
			"rank":          "a",
			"workflow":      "single-worker@v1",
			"judge_mode":    "",
			"express":       true,
			"exclusive":     false,
		}
	}

	assertReject := func(err error, wantReason string) {
		t.Helper()
		var rej *item.ExitError
		if !errors.As(err, &rej) {
			t.Fatalf("expected ExitError(%q), got %v", wantReason, err)
		}
		if rej.Rule != wantReason {
			t.Fatalf("rejection rule = %q, want %q (%s)", rej.Rule, wantReason, rej.Msg)
		}
	}

	// 1. recur-without-due
	p := basePayload()
	p["recur_interval_ms"] = sevenDaysMs
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: "owner"})
		return err
	})
	assertReject(err, "recur-without-due")

	// 2. invalid-recur-interval (zero and negative)
	for _, bad := range []int64{0, -1000} {
		p = basePayload()
		p["due_at"] = dueMs
		p["recur_interval_ms"] = bad
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: "owner"})
			return err
		})
		assertReject(err, "invalid-recur-interval")
	}

	// 3. schedule-authority on create without owner/whale
	for _, actor := range []string{"", "worker", "sync"} {
		p = basePayload()
		p["due_at"] = dueMs
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: actor})
			return err
		})
		assertReject(err, "schedule-authority")
	}

	// 4. Create with owner succeeds
	p = basePayload()
	p["due_at"] = dueMs
	p["recur_interval_ms"] = sevenDaysMs
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: "owner"})
		return err
	}); err != nil {
		t.Fatalf("owner create failed: %v", err)
	}

	// 5. Unchanged apply round-trip without extra authority succeeds
	var shown record.Envelope
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		shown, err = item.ReadStored(r, "item-sched-1", t.TempDir())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var roundTripPayload map[string]any
	if err := json.Unmarshal(shown.Payload, &roundTripPayload); err != nil {
		t.Fatal(err)
	}
	roundTripPayload["rank"] = "a"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, makeEnv(roundTripPayload))
		return err
	}); err != nil {
		t.Fatalf("unchanged apply round-trip failed: %v", err)
	}

	// 6. Omitting due_at/recur_interval_ms (like sync) preserves stored schedule without authority error
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, makeEnv(basePayload()))
		return err
	}); err != nil {
		t.Fatalf("apply omitting schedule fields failed: %v", err)
	}

	// 7. Changing due_at without owner/whale is refused
	p = basePayload()
	p["due_at"] = dueMs + 1000
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: "worker"})
		return err
	})
	assertReject(err, "schedule-authority")

	// 8. Clearing due_at explicitly with null without owner/whale is refused
	p = basePayload()
	p["due_at"] = nil
	p["recur_interval_ms"] = nil
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: "worker"})
		return err
	})
	assertReject(err, "schedule-authority")

	// 9. Clearing with whale succeeds
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(ctx, tx, makeEnv(p), item.MoveReceipt{By: "whale"})
		return err
	})
	if err != nil {
		t.Fatalf("whale clear failed: %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		env, err := item.ReadStored(r, "item-sched-1", t.TempDir())
		if err != nil {
			return err
		}
		var got map[string]any
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			return err
		}
		if _, ok := got["due_at"]; ok {
			t.Fatalf("cleared item still has due_at: %v", got["due_at"])
		}
		if _, ok := got["recur_interval_ms"]; ok {
			t.Fatalf("cleared item still has recur_interval_ms: %v", got["recur_interval_ms"])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSetSchedule(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(scratch(t), "setschedule.sqlite3")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	exec(t, s, `INSERT INTO items(item_id,title,state,updated_at) VALUES ('item-s1','S1','in-queue',0)`)

	due1, err := item.ParseDue("+7d", at)
	if err != nil {
		t.Fatal(err)
	}
	wantDue1 := at.Add(7 * 24 * time.Hour).UnixMilli()
	if due1 != wantDue1 {
		t.Fatalf("ParseDue(+7d) = %d, want %d", due1, wantDue1)
	}
	every7d, err := item.ParseScheduleDurationMs("7d")
	if err != nil {
		t.Fatal(err)
	}
	if every7d != 604800000 {
		t.Fatalf("7d = %d, want 604800000", every7d)
	}

	// Refused for non-authority
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetSchedule(ctx, tx, "item-s1", item.ScheduleUpdate{SetDueAt: true, DueAt: &due1}, "worker", at)
		return err
	})
	var rej *item.ExitError
	if !errors.As(err, &rej) || rej.Rule != "schedule-authority" {
		t.Fatalf("expected schedule-authority, got %v", err)
	}

	// Set due_at and recur_interval_ms via owner
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetSchedule(ctx, tx, "item-s1", item.ScheduleUpdate{
			SetDueAt: true, DueAt: &due1,
			SetRecurIntervalMs: true, RecurIntervalMs: &every7d,
		}, "owner", at)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Clearing due_at while recur_interval_ms remains set -> recur-without-due
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetSchedule(ctx, tx, "item-s1", item.ScheduleUpdate{SetDueAt: true, DueAt: nil}, "whale", at)
		return err
	})
	if !errors.As(err, &rej) || rej.Rule != "recur-without-due" {
		t.Fatalf("expected recur-without-due, got %v", err)
	}

	// Clearing both succeeds
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetSchedule(ctx, tx, "item-s1", item.ScheduleUpdate{
			SetDueAt: true, DueAt: nil,
			SetRecurIntervalMs: true, RecurIntervalMs: nil,
		}, "whale", at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
