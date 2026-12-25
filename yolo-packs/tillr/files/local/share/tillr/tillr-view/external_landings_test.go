package main_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
	_ "modernc.org/sqlite"
)

// kindWindowPayload is the part of view.events a kind-filter test reads.
type kindWindowPayload struct {
	Payload struct {
		NextSince int64 `json:"next_since"`
		Events    []struct {
			Seq  int64  `json:"seq"`
			Kind string `json:"kind"`
		} `json:"events"`
	} `json:"payload"`
}

// seedKindMix appends two external landings and two events of other kinds to a fresh
// store, interleaved so a filter cannot pass by accident of position.
func seedKindMix(t *testing.T) string {
	t.Helper()
	path := fixture(t)
	subject := &record.Subject{Kind: "item", ID: "item_001"}
	seed(t, path,
		envelope(t, "land.external-observed", "ext-1", subject),
		envelope(t, "view-test.other-kind", "oth-1", subject),
		envelope(t, "land.external-observed", "ext-2", subject),
		envelope(t, "view-test.third-kind", "thr-1", subject),
	)
	return path
}

func decodeKindWindow(t *testing.T, out []byte) kindWindowPayload {
	t.Helper()
	var p kindWindowPayload
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatalf("decoding events: %v: %s", err, out)
	}
	return p
}

// --kind keeps only the named event kind. Two --kind flags answer the union, and the
// unfiltered read still answers every event, so the filter is the only difference.
//
// Negative control: the unfiltered read holds the other kinds, so a face that ignored
// --kind would fail the first half.
func TestEventsKindFilterKeepsOnlyTheNamedKinds(t *testing.T) {
	path := seedKindMix(t)

	code, out := runView(t, "events", "--store", path, "--since", "0")
	if code != 0 {
		t.Fatalf("events exited %d: %s", code, out)
	}
	all := decodeKindWindow(t, out)
	if len(all.Payload.Events) < 4 {
		t.Fatalf("the unfiltered read returned %d events, want at least 4: %s", len(all.Payload.Events), out)
	}

	code, out = runView(t, "events", "--store", path, "--since", "0", "--kind", "land.external-observed")
	if code != 0 {
		t.Fatalf("events --kind exited %d: %s", code, out)
	}
	one := decodeKindWindow(t, out)
	if len(one.Payload.Events) != 2 {
		t.Fatalf("events --kind land.external-observed returned %d events, want 2: %s", len(one.Payload.Events), out)
	}
	for _, e := range one.Payload.Events {
		if e.Kind != "land.external-observed" {
			t.Fatalf("events --kind land.external-observed returned a %q event: %s", e.Kind, out)
		}
	}
	if one.Payload.NextSince != one.Payload.Events[1].Seq {
		t.Fatalf("next_since is %d, want the last returned seq %d", one.Payload.NextSince, one.Payload.Events[1].Seq)
	}

	code, out = runView(t, "events", "--store", path, "--since", "0",
		"--kind", "land.external-observed", "--kind", "view-test.other-kind")
	if code != 0 {
		t.Fatalf("events with two --kind flags exited %d: %s", code, out)
	}
	union := decodeKindWindow(t, out)
	if len(union.Payload.Events) != 3 {
		t.Fatalf("two --kind flags returned %d events, want the union of 3: %s", len(union.Payload.Events), out)
	}
	for _, e := range union.Payload.Events {
		if e.Kind == "view-test.third-kind" {
			t.Fatalf("two --kind flags returned an event of a kind neither names: %s", out)
		}
	}
}

// With no --kind the events answer is what it was before the flag existed: every event
// after --since, in seq order.
func TestEventsWithoutKindAnswersEveryEvent(t *testing.T) {
	path := seedKindMix(t)
	code, out := runView(t, "events", "--store", path, "--since", "0")
	if code != 0 {
		t.Fatalf("events exited %d: %s", code, out)
	}
	all := decodeKindWindow(t, out)
	kinds := map[string]bool{}
	for i, e := range all.Payload.Events {
		kinds[e.Kind] = true
		if i > 0 && e.Seq <= all.Payload.Events[i-1].Seq {
			t.Fatalf("events are not in seq order: %s", out)
		}
	}
	for _, want := range []string{"land.external-observed", "view-test.other-kind", "view-test.third-kind"} {
		if !kinds[want] {
			t.Fatalf("the unfiltered read has no %q event: %s", want, out)
		}
	}
}

// openOriginCursorStore opens the store's SQLite file directly, so a test can shape the
// origin cursor table the way a store written by tillr-drain (or one that predates it) has it.
func openOriginCursorStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// status reports origin_cursor and external_landings_recent on a store that has the
// origin_reconcile_cursor table, and external_landings_recent counts the landing events.
//
// Negative control: the same store without the table, in the next test, omits origin_cursor.
func TestStatusReportsOriginCursorAndExternalLandings(t *testing.T) {
	path := seedKindMix(t)
	db := openOriginCursorStore(t, path)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS origin_reconcile_cursor (
  id         INTEGER PRIMARY KEY CHECK (id = 1),
  cursor_sha TEXT    NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL DEFAULT 0
)`); err != nil {
		t.Fatalf("creating the origin cursor table: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO origin_reconcile_cursor (id, cursor_sha, updated_at) VALUES (1, 'abc123def', 42)`); err != nil {
		t.Fatalf("seeding the origin cursor: %v", err)
	}

	code, out := runView(t, "status", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("status exited %d: %s", code, out)
	}
	var p struct {
		Payload struct {
			OriginCursor *struct {
				CursorSHA string `json:"cursor_sha"`
				UpdatedAt int64  `json:"updated_at"`
			} `json:"origin_cursor"`
			ExternalLandingsRecent *int `json:"external_landings_recent"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatalf("decoding status: %v: %s", err, out)
	}
	if p.Payload.OriginCursor == nil {
		t.Fatalf("status omitted origin_cursor on a store that has the table: %s", out)
	}
	if p.Payload.OriginCursor.CursorSHA != "abc123def" || p.Payload.OriginCursor.UpdatedAt != 42 {
		t.Fatalf("origin_cursor is %+v, want cursor_sha abc123def at 42: %s", *p.Payload.OriginCursor, out)
	}
	if p.Payload.ExternalLandingsRecent == nil || *p.Payload.ExternalLandingsRecent != 2 {
		t.Fatalf("external_landings_recent is %v, want 2: %s", p.Payload.ExternalLandingsRecent, out)
	}

	code, out = runView(t, "status", "--store", path, "--text")
	if code != 0 {
		t.Fatalf("status --text exited %d: %s", code, out)
	}
	for _, want := range []string{"origin cursor: abc123def at 42", "external landings recent: 2"} {
		if !strings.Contains(string(out), want+"\n") {
			t.Fatalf("status --text does not carry %q: %s", want, out)
		}
	}
}

// A store that predates the origin cursor table answers status without error and omits
// origin_cursor; external_landings_recent still answers from the events.
//
// Negative control: the table-present test above answers origin_cursor for the same
// events, so the omission here is the table's absence and not the events'.
func TestStatusOmitsOriginCursorWhenTheTableIsAbsent(t *testing.T) {
	path := seedKindMix(t)
	db := openOriginCursorStore(t, path)
	if _, err := db.ExecContext(context.Background(), `DROP TABLE IF EXISTS origin_reconcile_cursor`); err != nil {
		t.Fatalf("dropping the origin cursor table: %v", err)
	}

	code, out := runView(t, "status", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("status on a store without the origin cursor table exited %d: %s", code, out)
	}
	var raw struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatalf("decoding status: %v: %s", err, out)
	}
	if _, ok := raw.Payload["origin_cursor"]; ok {
		t.Fatalf("status carries origin_cursor without the table: %s", out)
	}
	var recent int
	if err := json.Unmarshal(raw.Payload["external_landings_recent"], &recent); err != nil || recent != 2 {
		t.Fatalf("external_landings_recent is %s, want 2: %s", raw.Payload["external_landings_recent"], out)
	}
}
