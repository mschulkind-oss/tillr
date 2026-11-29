package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func stateTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func stateTableNames(t *testing.T, st WatchState) []string {
	t.Helper()
	var names []string
	err := st.ReadState(context.Background(), func(r StateReader) error {
		rows, err := r.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestSQLiteStateInitializesWALSchemaAndVersion(t *testing.T) {
	ctx := stateTestContext(t)
	path := filepath.Join(t.TempDir(), "nested", "watch.db")
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	want := slices.Clone(sqliteStateTables)
	slices.Sort(want)
	if got := stateTableNames(t, st); !slices.Equal(got, want) {
		t.Fatalf("tables = %v, want %v", got, want)
	}
	err = st.ReadState(ctx, func(r StateReader) error {
		var mode, version string
		if err := r.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
			return err
		}
		if mode != "wal" {
			t.Errorf("journal_mode = %q, want wal", mode)
		}
		if err := r.QueryRow(`SELECT value FROM watch_meta WHERE key='schema_version'`).Scan(&version); err != nil {
			return err
		}
		if version != "1" {
			t.Errorf("schema_version = %q, want 1", version)
		}
		// The settlement columns the store registers are part of the episode table.
		for _, col := range []string{"settlement_state", "investigated_by", "outcome", "settled_seq", "silence_id", "triage_state"} {
			var n int
			if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('alert_episodes') WHERE name=?`, col).Scan(&n); err != nil {
				return err
			}
			if n != 1 {
				t.Errorf("alert_episodes lacks column %s", col)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.ItemRefsMustExist() {
		t.Error("a state file must accept external item references")
	}
	if got := st.Tables(); got != (StateTables{Events: "watch_events", Delivery: "delivery_cursors"}) {
		t.Errorf("Tables() = %+v", got)
	}

	// Reopening an initialized file keeps its rows and version.
	if err := st.WriteState(ctx, func(w StateWriter) error {
		_, err := w.Exec(`INSERT INTO delivery_cursors(owner_handle, seen_seq, shown_seq) VALUES ('builder', 3, 4)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	again, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	var seen int64
	if err := again.ReadState(ctx, func(r StateReader) error {
		return r.QueryRow(`SELECT seen_seq FROM delivery_cursors WHERE owner_handle='builder'`).Scan(&seen)
	}); err != nil {
		t.Fatal(err)
	}
	if seen != 3 {
		t.Fatalf("seen_seq after reopen = %d, want 3", seen)
	}
}

func TestSQLiteStateNoticesShareOneIncreasingSequence(t *testing.T) {
	ctx := stateTestContext(t)
	st, err := OpenSQLiteState(ctx, filepath.Join(t.TempDir(), "watch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	var seqs []int64
	if err := st.WriteState(ctx, func(w StateWriter) error {
		for _, kind := range []string{openedKind, resolvedKind, reopenedKind} {
			seq, err := w.AppendNotice(StateEvent{Kind: kind, ObjectType: "alert", ObjectID: "a1", Payload: json.RawMessage(`{"k": 1}`), At: at})
			if err != nil {
				return err
			}
			seqs = append(seqs, seq)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.IsSorted(seqs) || seqs[0] >= seqs[2] {
		t.Fatalf("sequences %v are not increasing", seqs)
	}
	// A refused transaction leaves no notice.
	refused := st.WriteState(ctx, func(w StateWriter) error {
		if _, err := w.AppendNotice(StateEvent{Kind: openedKind, ObjectID: "a2", At: at}); err != nil {
			return err
		}
		return os.ErrInvalid
	})
	if refused == nil {
		t.Fatal("refused write committed")
	}
	if err := st.ReadState(ctx, func(r StateReader) error {
		all, err := r.NoticesSince(0)
		if err != nil {
			return err
		}
		if len(all) != 3 {
			t.Errorf("notices = %d, want 3", len(all))
		}
		some, err := r.NoticesSince(seqs[0], reopenedKind)
		if err != nil {
			return err
		}
		if len(some) != 1 || some[0].Kind != reopenedKind || some[0].ObjectID != "a1" || some[0].Seq != seqs[2] ||
			!some[0].At.Equal(at) || string(some[0].Payload) != `{"k":1}` {
			t.Errorf("NoticesSince(%d, reopened) = %+v", seqs[0], some)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteStateReadOnlyMissingPathCreatesNothing(t *testing.T) {
	ctx := stateTestContext(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "watch.db")
	st, err := OpenSQLiteStateReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(sqliteStateTables)
	slices.Sort(want)
	if got := stateTableNames(t, st); !slices.Equal(got, want) {
		t.Fatalf("empty state tables = %v, want %v", got, want)
	}
	if err := st.ReadState(ctx, func(r StateReader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM alert_episodes`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("empty state holds %d episodes", n)
		}
		notices, err := r.NoticesSince(0)
		if len(notices) != 0 {
			t.Errorf("empty state holds notices %v", notices)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteState(ctx, func(StateWriter) error { return nil }); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("WriteState on a read-only state = %v, want a read-only refusal", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if got := dirEntries(t, dir); len(got) != 0 {
		t.Fatalf("read-only open of a missing state created %v", got)
	}
	// Nor does it create a missing directory.
	nested := filepath.Join(dir, "absent", "watch.db")
	st, err = OpenSQLiteStateReadOnly(ctx, nested)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if got := dirEntries(t, dir); len(got) != 0 {
		t.Fatalf("read-only open of a missing directory created %v", got)
	}
}

func TestSQLiteStateReadOnlyExistingPathNeverWrites(t *testing.T) {
	ctx := stateTestContext(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "watch.db")
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteState(ctx, func(w StateWriter) error {
		_, err := w.AppendNotice(StateEvent{Kind: openedKind, ObjectID: "a1"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	before := dirEntries(t, dir)
	beforeBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	ro, err := OpenSQLiteStateReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.ReadState(ctx, func(r StateReader) error {
		notices, err := r.NoticesSince(0)
		if len(notices) != 1 {
			t.Errorf("read-only notices = %v, want one", notices)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := ro.WriteState(ctx, func(StateWriter) error { return nil }); err == nil {
		t.Fatal("WriteState on a read-only open succeeded")
	}
	// Even a statement run through the read surface cannot write.
	if err := ro.ReadState(ctx, func(r StateReader) error {
		_, err := r.Query(`INSERT INTO watch_meta(key, value) VALUES ('x', 'y')`)
		return err
	}); err == nil {
		t.Fatal("a read-only handle accepted an INSERT")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeBytes) != string(afterBytes) {
		t.Fatal("read-only open changed the state file")
	}
	// The directory is exactly as the read-only open found it.
	if after := dirEntries(t, dir); !slices.Equal(before, after) {
		t.Fatalf("read-only open changed the directory: before %v, after %v", before, after)
	}
}

func TestSQLiteStateSchemaVersionMismatchNamesBothVersions(t *testing.T) {
	ctx := stateTestContext(t)
	path := filepath.Join(t.TempDir(), "watch.db")
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE watch_meta SET value='99' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	for name, open := range map[string]func(context.Context, string) (*SQLiteState, error){
		"read-write": OpenSQLiteState,
		"read-only":  OpenSQLiteStateReadOnly,
	} {
		got, err := open(ctx, path)
		if err == nil {
			got.Close()
			t.Fatalf("%s open of a version-99 state succeeded", name)
		}
		msg := err.Error()
		if !strings.Contains(msg, "schema version 99") || !strings.Contains(msg, "schema version 1") || !strings.Contains(msg, path) {
			t.Errorf("%s open error %q must name the path and both versions", name, msg)
		}
	}
}

func TestSQLiteStateRefusesAForeignDatabase(t *testing.T) {
	ctx := stateTestContext(t)
	path := filepath.Join(t.TempDir(), "other.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE items (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for _, open := range []func(context.Context, string) (*SQLiteState, error){OpenSQLiteState, OpenSQLiteStateReadOnly} {
		if st, err := open(ctx, path); err == nil || !strings.Contains(err.Error(), "watch_meta") {
			if st != nil {
				st.Close()
			}
			t.Fatalf("opening a foreign database = %v, want a refusal naming watch_meta", err)
		}
	}
}

func TestStoreStateAdaptsTheStoreUnchanged(t *testing.T) {
	ctx := stateTestContext(t)
	s := watchStore(t)
	st := StoreState{Store: s}
	if !st.ItemRefsMustExist() {
		t.Error("the store adapter must require existing items")
	}
	if got := st.Tables(); got != (StateTables{Events: "events", Delivery: "foreground_delivery"}) {
		t.Errorf("Tables() = %+v", got)
	}
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	var seq int64
	if err := st.WriteState(ctx, func(w StateWriter) error {
		var err error
		seq, err = w.AppendNotice(StateEvent{Kind: openedKind, ObjectType: "alert", ObjectID: "a1", Payload: json.RawMessage(`{}`), At: at})
		if err != nil {
			return err
		}
		_, err = w.Exec(`INSERT INTO foreground_delivery(owner_handle, seen_seq, shown_seq) VALUES ('builder', 0, ?)`, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadState(ctx, func(r StateReader) error {
		notices, err := r.NoticesSince(0)
		if err != nil {
			return err
		}
		if len(notices) != 1 || notices[0].Seq != seq || notices[0].ObjectID != "a1" || notices[0].Kind != openedKind {
			t.Errorf("store notices = %+v", notices)
		}
		var shown int64
		if err := r.QueryRow(`SELECT shown_seq FROM foreground_delivery WHERE owner_handle='builder'`).Scan(&shown); err != nil {
			return err
		}
		if shown != seq {
			t.Errorf("shown_seq = %d, want %d", shown, seq)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
