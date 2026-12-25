package planner

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPendingProjectionColdReadParityAndTerminalEviction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const terminalKind = "test.pending-projection-terminal"
	if err := event.Register(terminalKind, "planner-test"); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	work := PendingWork{Decision: Decision{
		ItemID: "item-active", LaneID: "lane-active", Seat: "build", Attempt: 1,
		RunRequest: &run.Request{RunID: "run-active", ItemID: "item-active", LaneID: "lane-active", Backend: "pi"},
	}}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-active','active','in-queue',1),('item-ended','ended','in-queue',1)`); err != nil {
			return err
		}
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, "run-active", work, now); err != nil {
			return err
		}
		ended := work
		ended.Decision.ItemID = "item-ended"
		ended.Decision.LaneID = "lane-ended"
		ended.Decision.RunRequest = &run.Request{RunID: "run-ended", ItemID: "item-ended", LaneID: "lane-ended", Backend: "pi"}
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, "run-ended", ended, now.Add(time.Second)); err != nil {
			return err
		}
		if err := runhistory.AppendEffect(tx, runhistory.ExaminationDoneKind, "run-ended", struct{}{}, now.Add(time.Second)); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-ended'`); err != nil {
			return err
		}
		id := "item-ended"
		_, err := tx.Append(event.Event{Kind: terminalKind, ObjectType: "item", ObjectID: &id, At: now.Add(2 * time.Second), Payload: []byte(`{}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		projected, _, err := ReadPendingHistory(r)
		if err != nil {
			return err
		}
		if projected["item-active"] == nil || projected["item-ended"] != nil {
			t.Fatalf("projected works = %v", projected)
		}
		var workRows, eventRows int
		if err := r.QueryRow(`SELECT count(*) FROM active_item_work`).Scan(&workRows); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM active_item_pending_events`).Scan(&eventRows); err != nil {
			return err
		}
		if workRows != 1 || eventRows != 1 {
			t.Fatalf("projection rows work=%d events=%d, want 1/1", workRows, eventRows)
		}
		events, err := r.EventsOfKind(0, PendingHistoryKinds...)
		if err != nil {
			return err
		}
		state := NewPendingHistoryState()
		if err := FoldPendingHistory(r, 0, state, events[:1]); err != nil {
			return err
		}
		if state.Works["item-active"].Decision.RunRequest.RunID != projected["item-active"].Decision.RunRequest.RunID {
			t.Fatal("projected fold diverged from source-event fold")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingProjectionRollbackAndMigrationIdempotence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := event.Register("test.pending-projection-rollback", "planner-test"); err != nil {
		t.Fatal(err)
	}
	id := "run-rollback"
	wantErr := errors.New("rollback")
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "test.pending-projection-rollback", ObjectType: "run", ObjectID: &id, At: time.Now(), Payload: []byte(`{"decision":{"item_id":"item-rollback"}}`)})
		if err != nil {
			return err
		}
		return wantErr
	}); !errors.Is(err, wantErr) {
		t.Fatalf("WriteTx = %v", err)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM active_item_work WHERE item_id='item-rollback'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("rolled-back projection rows = %d", n)
		}
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if version != 10 {
			t.Fatalf("schema version = %d, want 10", version)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var n int
		return r.QueryRow(`SELECT count(*) FROM active_item_work`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPendingProjectionMigrationBackfillIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	work := PendingWork{Decision: Decision{ItemID: "item-migrate", LaneID: "lane-migrate", RunRequest: &run.Request{RunID: "run-migrate", ItemID: "item-migrate", LaneID: "lane-migrate", Backend: "pi"}}}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-migrate','migrate','in-queue',1)`); err != nil {
			return err
		}
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, "run-migrate", work, time.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TABLE active_item_pending_events`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TABLE active_item_work`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM schema_migrations WHERE version=10`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		st, err = store.Open(ctx, path, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			works, _, err := ReadPendingHistory(r)
			if err != nil {
				return err
			}
			if works["item-migrate"] == nil {
				t.Fatal("migrated projection missing active work")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPendingProjectionQueryWorkIsActiveBounded(t *testing.T) {
	// Sequential: it takes deltas of the process-wide runhistory.PendingEventsFolded counter.
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := event.Register("test.pending-projection-scale", "planner-test"); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 200; i++ {
			itemID := "ended-item-" + time.Unix(int64(i), 0).Format("150405")
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,'in-queue',1)`, itemID, itemID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, itemID); err != nil {
				return err
			}
			payload := []byte(`{"decision":{"item_id":"` + itemID + `"}}`)
			if _, err := tx.Append(event.Event{Kind: runhistory.DispatchStartedKind, ObjectType: "run", ObjectID: &itemID, At: time.Now(), Payload: payload}); err != nil {
				return err
			}
		}
		for _, itemID := range []string{"active-a", "active-b"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,'in-queue',1)`, itemID, itemID); err != nil {
				return err
			}
			id := itemID
			if _, err := tx.Append(event.Event{Kind: "test.pending-projection-scale", ObjectType: "item", ObjectID: &id, At: time.Now(), Payload: []byte(`{}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var rows int
		if err := r.QueryRow(`SELECT count(*) FROM active_item_work`).Scan(&rows); err != nil {
			return err
		}
		if rows != 2 {
			t.Fatalf("active projection rows = %d, want 2", rows)
		}
		before := runhistory.PendingEventsFolded.Load()
		works, _, err := ReadPendingHistory(r)
		if err != nil {
			return err
		}
		if len(works) != 0 {
			t.Fatalf("cold pending work = %d, want empty active work", len(works))
		}
		if folded := runhistory.PendingEventsFolded.Load() - before; folded != 0 {
			t.Fatalf("cold read folded %d terminal events, want 0", folded)
		}
		rows2, err := r.Query(`EXPLAIN QUERY PLAN SELECT p.seq FROM active_item_pending_events p WHERE p.item_id IN ('active-a','active-b') ORDER BY p.seq`)
		if err != nil {
			return err
		}
		defer rows2.Close()
		var plans []string
		for rows2.Next() {
			var id, parent, unused int
			var detail string
			if err := rows2.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plans = append(plans, detail)
		}
		if len(plans) == 0 || !strings.Contains(strings.Join(plans, " "), "active_item_pending_events_item_seq") {
			t.Fatalf("projection query plan = %v", plans)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
