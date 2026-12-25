package projections_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/projections"
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

var base = time.UnixMilli(1_800_000_000_000).UTC()

func init() {
	// A kind must be registered before an append may write it. Kinds already registered by
	// another owner in this binary keep that owner, so the error is ignored.
	for _, kind := range []string{"drain.item-fault", "drain.item-fault-cleared", "boundary.check", "drain.heavy-progress"} {
		_ = event.Register(kind, "projections-test")
	}
}

func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// seedItem inserts an item row in the given state. Terminal items are the ones the
// projections must never give fault rows.
func seedItem(t *testing.T, st *store.Store, id, state string) {
	t.Helper()
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,?,?)`, id, id, state, base.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func appendOne(t *testing.T, st *store.Store, e event.Event) {
	t.Helper()
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(e)
		return err
	}); err != nil {
		t.Fatalf("appending %s: %v", e.Kind, err)
	}
}

func itemEvent(kind, objectID string, at time.Time, payload string) event.Event {
	return event.Event{Kind: kind, ObjectType: "item", ObjectID: &objectID, At: at, Payload: json.RawMessage(payload)}
}

func heavyEvent(phase, tip, fixer string, at time.Time) event.Event {
	obj := "main"
	payload, _ := json.Marshal(map[string]string{"phase": phase, "tip_sha": tip, "fixer_id": fixer})
	return event.Event{Kind: "drain.heavy-progress", ObjectType: "trunk", ObjectID: &obj, At: at, Payload: payload}
}

// rawDB opens the same file through database/sql, the handle a first-writable migration
// runs on, so Rebuild can be exercised as tillr-store will call it.
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func faultRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT item_id, reason, run_id, detail FROM active_item_faults ORDER BY item_id, reason`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var item, reason, run, detail string
		if err := rows.Scan(&item, &reason, &run, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s", item, reason, run, detail))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type heavyRow struct {
	headSeq   int64
	inFlight  int
	sha       string
	startMS   int64
	lastEnded string
	fixer     string
	durations string
}

func heavy(t *testing.T, db *sql.DB) heavyRow {
	t.Helper()
	var h heavyRow
	if err := db.QueryRow(`SELECT head_seq,in_flight,in_flight_sha,in_flight_start_ms,last_ended_sha,last_fixer_id,durations_ms FROM heavy_proof_summary WHERE id=1`).
		Scan(&h.headSeq, &h.inFlight, &h.sha, &h.startMS, &h.lastEnded, &h.fixer, &h.durations); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestFaultRowsFollowHoldsClearsAndTerminalItems(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openStore(t, path)
	defer st.Close()
	seedItem(t, st, "live", "running")
	seedItem(t, st, "done", "landed")

	appendOne(t, st, itemEvent("drain.item-fault", "live", base, `{"item_id":"live","run_id":"r1","reason":"stage-failed","detail":"broke"}`))
	// A terminal item never gets a fault row.
	appendOne(t, st, itemEvent("drain.item-fault", "done", base, `{"item_id":"done","run_id":"r9","reason":"stage-failed","detail":"late"}`))
	appendOne(t, st, event.Event{Kind: "boundary.check", ObjectType: "trunk", ObjectID: strPtr("main"), At: base,
		Payload: json.RawMessage(`{"clean":false,"runs":[{"item_id":"live","run_id":"r2"}],"first_violation":{"kind":"k","target":"t","detail":"d"}}`)})
	// A clean check convicts nothing.
	appendOne(t, st, event.Event{Kind: "boundary.check", ObjectType: "trunk", ObjectID: strPtr("main"), At: base,
		Payload: json.RawMessage(`{"clean":true,"runs":[{"item_id":"live","run_id":"r3"}]}`)})
	appendOne(t, st, itemEvent("drain.item-fault-cleared", "live", base, `{"item_id":"live","reason":"stage-failed"}`))

	db := rawDB(t, path)
	want := []string{"live|host-boundary-violation|r2|k: t: d"}
	if got := faultRows(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("active_item_faults is %v, want %v", got, want)
	}
}

func TestHeavySummaryKeepsOnlyFiftyDurations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openStore(t, path)
	defer st.Close()
	const cycles = projections.DurationRingSize + 10
	for i := 0; i < cycles; i++ {
		tip := fmt.Sprintf("tip-%d", i)
		start := base.Add(time.Duration(i) * time.Hour)
		appendOne(t, st, heavyEvent("started", tip, "", start))
		appendOne(t, st, heavyEvent("ended", tip, "fixer-1", start.Add(time.Duration(i+1)*time.Millisecond)))
	}
	appendOne(t, st, heavyEvent("started", "live-tip", "", base.Add(time.Duration(cycles+1)*time.Hour)))

	db := rawDB(t, path)
	h := heavy(t, db)
	if h.inFlight != 1 || h.sha != "live-tip" || h.lastEnded != fmt.Sprintf("tip-%d", cycles-1) || h.fixer != "fixer-1" {
		t.Fatalf("summary state is %+v, want the live tip in flight and the last ended tip recorded", h)
	}
	var durations []int64
	if err := json.Unmarshal([]byte(h.durations), &durations); err != nil {
		t.Fatal(err)
	}
	if len(durations) != projections.DurationRingSize {
		t.Fatalf("kept %d durations, want %d", len(durations), projections.DurationRingSize)
	}
	// The ring keeps the newest 50: the oldest kept is cycle 10, which lasted 11 ms.
	if durations[0] != 11 || durations[len(durations)-1] != int64(cycles) {
		t.Fatalf("durations span %d..%d, want 11..%d", durations[0], durations[len(durations)-1], cycles)
	}
}

func TestRollbackTakesProjectionRowsWithTheEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openStore(t, path)
	defer st.Close()
	seedItem(t, st, "live", "running")
	boom := errors.New("abort")
	err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Append(itemEvent("drain.item-fault", "live", base, `{"item_id":"live","reason":"stage-failed","detail":"x"}`)); err != nil {
			return err
		}
		if _, err := tx.Append(heavyEvent("started", "tip", "", base)); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("write returned %v, want the abort", err)
	}
	db := rawDB(t, path)
	if got := faultRows(t, db); len(got) != 0 {
		t.Fatalf("rolled-back write left fault rows %v", got)
	}
	if h := heavy(t, db); h.headSeq != 0 || h.inFlight != 0 {
		t.Fatalf("rolled-back write left summary %+v", h)
	}
}

func TestRebuildIsIdempotentAndReplacesDriftedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openStore(t, path)
	seedItem(t, st, "live", "running")
	seedItem(t, st, "done", "landed")
	appendOne(t, st, itemEvent("drain.item-fault", "live", base, `{"item_id":"live","run_id":"r1","reason":"stage-failed","detail":"x"}`))
	appendOne(t, st, heavyEvent("started", "tip", "", base))
	appendOne(t, st, heavyEvent("ended", "tip", "", base.Add(7*time.Millisecond)))
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db := rawDB(t, path)
	before := heavy(t, db)
	wantFaults := faultRows(t, db)
	// Drift every projection, then rebuild twice from the log.
	if _, err := db.Exec(`DELETE FROM active_item_faults; UPDATE heavy_proof_summary SET durations_ms='[1,2,3]', in_flight=1, head_seq=-5`); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := projections.Rebuild(context.Background(), tx); err != nil {
			tx.Rollback()
			t.Fatalf("rebuild pass %d: %v", pass, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := faultRows(t, db); !reflect.DeepEqual(got, wantFaults) {
			t.Fatalf("pass %d fault rows %v, want %v", pass, got, wantFaults)
		}
		if got := heavy(t, db); got != before {
			t.Fatalf("pass %d summary %+v, want %+v", pass, got, before)
		}
	}
}

func TestExistingStoreBackfillsNewTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openStore(t, path)
	seedItem(t, st, "live", "running")
	appendOne(t, st, itemEvent("drain.item-fault", "live", base, `{"item_id":"live","run_id":"r1","reason":"stage-failed","detail":"x"}`))
	appendOne(t, st, heavyEvent("started", "tip", "", base))
	appendOne(t, st, heavyEvent("ended", "tip", "", base.Add(5*time.Millisecond)))
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// A store written before these tables existed: drop them and reopen for writing.
	db := rawDB(t, path)
	if _, err := db.Exec(`DROP TABLE active_item_faults; DROP TABLE heavy_proof_summary`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st = openStore(t, path)
	defer st.Close()
	db = rawDB(t, path)
	if got, want := faultRows(t, db), []string{"live|stage-failed|r1|x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("backfilled fault rows %v, want %v", got, want)
	}
	if h := heavy(t, db); h.lastEnded != "tip" || h.durations != "[5]" {
		t.Fatalf("backfilled summary %+v, want tip ended with one 5 ms duration", h)
	}
}

func TestEmptyStoreHasEmptyProjections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st := openStore(t, path)
	defer st.Close()
	db := rawDB(t, path)
	if got := faultRows(t, db); len(got) != 0 {
		t.Fatalf("empty store has fault rows %v", got)
	}
	if h := heavy(t, db); h.headSeq != 0 || h.durations != "[]" || h.inFlight != 0 {
		t.Fatalf("empty store summary is %+v", h)
	}
}

func strPtr(s string) *string { return &s }
