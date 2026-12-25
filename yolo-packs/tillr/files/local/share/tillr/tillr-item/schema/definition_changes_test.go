package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func TestDefinitionChangesBackfillAndIndexedReads(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(event.EventsDDL); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insert := func(id, kind string, at int64, body string) int64 {
		t.Helper()
		result, err := tx.Exec(`INSERT INTO events(object_id,kind,ts,payload) VALUES (?,?,?,?)`, id, kind, at, body)
		if err != nil {
			t.Fatal(err)
		}
		seq, err := result.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	insert("active", AddKind, 1, `{"title":"original","express":1,"criteria":[]}`)
	insert("active", UpdateKind, 2, `{"title":"original","express":true,"criteria":null,"rank":"2"}`)
	insert("active", UpdateKind, 30, `{"title":"changed","express":true}`)
	// Later seq with the same timestamp wins; one with an older timestamp does not.
	want := DefinitionChange{AtMS: 30, Seq: insert("active", UpdateKind, 30, `{"title":"new","express":true}`)}
	insert("active", UpdateKind, 29, `{"title":"current","express":true}`)
	for i := range 3000 {
		insert("active", UpdateKind, int64(31+i), fmt.Sprintf(`{"title":"current","express":1,"state":"queued","rank":"%d"}`, i))
		insert("unrelated", UpdateKind, int64(i), `{"title":"not requested"}`)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// The source was built without the registration; a read-only face still gets the same result.
	legacy, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	check := func(s *store.Store, indexed bool) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			before := store.SQLRowsRead()
			got, err := ReadDefinitionChanges(r, []string{"active", "missing"})
			if err != nil {
				return err
			}
			read := store.SQLRowsRead() - before
			if len(got) != 1 || got["active"] != want {
				t.Fatalf("changes = %v, want active=%+v", got, want)
			}
			if !indexed {
				return nil
			}
			if read > 3 {
				t.Fatalf("projected lookup read %d SQL rows for two IDs with 6000 history rows", read)
			}
			rows, err := r.Query("EXPLAIN QUERY PLAN "+readDefinitionChangesSQL, `["active","missing"]`)
			if err != nil {
				return err
			}
			defer rows.Close()
			var plan strings.Builder
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					return err
				}
				fmt.Fprintln(&plan, detail)
			}
			details := plan.String()
			if strings.Count(details, "SEARCH events USING COVERING INDEX idx_events_object_kind_seq (object_id=? AND kind=?)") != 2 ||
				!strings.Contains(details, "SEARCH p USING PRIMARY KEY (item_id=?)") || strings.Contains(details, "USE TEMP B-TREE") {
				t.Fatalf("lookup did not seek the projection and its two event heads:\n%s", details)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(legacy, false)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := store.OpenMigrated(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	check(migrated, true)
}

func TestDefinitionChangesAppendAndRepairSkippedHook(t *testing.T) {
	ctx := context.Background()
	if err := event.Register(AddKind, "item"); err != nil {
		t.Fatal(err)
	}
	if err := event.Register(UpdateKind, "item"); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := "item"
	appendSnapshot := func(kind, body string, at int64) int64 {
		t.Helper()
		var seq int64
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			seq, err = tx.Append(event.Event{Kind: kind, ObjectID: &id, At: time.UnixMilli(at), Payload: json.RawMessage(body)})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	appendSnapshot(AddKind, `{"title":"before"}`, 1)
	normal := appendSnapshot(UpdateKind, `{"title":"normal"}`, 2)
	check := func(want DefinitionChange, wantFresh bool) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var head, latest int64
			var rowID string
			var at, seq int64
			if err := r.QueryRow(readDefinitionChangesSQL, `["item"]`).Scan(&rowID, &at, &seq, &head, &latest); err != nil {
				return err
			}
			if (head == latest) != wantFresh {
				t.Fatalf("projected head=%d, source head=%d; want fresh=%t", head, latest, wantFresh)
			}
			got, err := ReadDefinitionChanges(r, []string{id})
			if err != nil {
				return err
			}
			if got[id] != want {
				t.Fatalf("changes = %v, want %+v", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(DefinitionChange{AtMS: 2, Seq: normal}, true)
	var oldWriter int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		result, err := tx.Exec(`INSERT INTO events(object_id,kind,ts,payload) VALUES (?,?,?,?)`, id, UpdateKind, 3, `{"title":"unprojected"}`)
		if err != nil {
			return err
		}
		oldWriter, err = result.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(DefinitionChange{AtMS: 3, Seq: oldWriter}, false)
	afterOldWriter := appendSnapshot(UpdateKind, `{"title":"unprojected","rank":"4"}`, 4)
	check(DefinitionChange{AtMS: 3, Seq: oldWriter}, true)

	// A compaction may delete a definition change but leave a newer snapshot.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TRIGGER events_no_delete`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM events WHERE seq=?`, oldWriter)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(DefinitionChange{AtMS: 4, Seq: afterOldWriter}, false)
}
