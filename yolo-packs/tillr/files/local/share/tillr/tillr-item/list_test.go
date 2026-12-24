package main_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

type listedItem struct {
	ItemID    string   `json:"item_id"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	DesignDoc string   `json:"design_doc,omitempty"`
	Seat      string   `json:"seat,omitempty"`
	BlockedBy []string `json:"blocked_by"`
	After     []string `json:"after,omitempty"`
	UpdatedAt string   `json:"updated_at"`
}

func listItems(t *testing.T, db string, states ...string) []listedItem {
	t.Helper()
	args := []string{"list", "--store", db}
	for _, state := range states {
		args = append(args, "--state", state)
	}
	code, out := run(t, args...)
	if code != 0 {
		t.Fatalf("list exited %d: %s", code, out)
	}
	var got struct {
		Kind    string `json:"kind"`
		Payload struct {
			Items []listedItem `json:"items"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("list did not emit one record: %v\n%s", err, out)
	}
	if got.Kind != "item.list" || got.Payload.Items == nil {
		t.Fatalf("list needs an item.list record with an array: %s", out)
	}
	return got.Payload.Items
}

func TestListItemsOrderedAndFiltered(t *testing.T) {
	db := filepath.Join(scratch(t, "list"), "board.sqlite3")
	// Insert out of id order and keep a dependency on an item: list
	// reports stored blockers.
	for _, id := range []string{"item-c", "item-a", "item-b"} {
		in := base(id, "title "+id)
		if id == "item-b" {
			in.BlockedBy = []string{"item-a"}
		}
		if code, out := apply(t, db, envelope(t, "item.record", id, in)); code != 0 {
			t.Fatalf("apply exited %d: %s", code, out)
		}
	}
	if code, out := run(t, "state", "--store", db, "--item", "item-b", "--state", "in-queue", "--now", "2026-11-11T01:02:03Z"); code != 0 {
		t.Fatalf("state exited %d: %s", code, out)
	}
	if code, out := run(t, "close", "--store", db, "--item", "item-c", "--reason", "not needed", "--by", "owner", "--now", "2026-11-12T00:00:00Z"); code != 0 {
		t.Fatalf("close exited %d: %s", code, out)
	}
	want := []listedItem{
		{ItemID: "item-a", Title: "title item-a", State: "not-started", BlockedBy: []string{}, UpdatedAt: "2026-11-10T00:00:00Z"},
		{ItemID: "item-b", Title: "title item-b", State: "in-queue", BlockedBy: []string{"item-a"}, UpdatedAt: "2026-11-11T01:02:03Z"},
		{ItemID: "item-c", Title: "title item-c", State: "closed", BlockedBy: []string{}, UpdatedAt: "2026-11-12T00:00:00Z"},
	}
	before := eventsOfKind(t, db, "item.update")
	for _, tc := range []struct {
		name   string
		states []string
		want   []listedItem
	}{
		{"all", nil, want},
		{"one state", []string{"in-queue"}, want[1:2]},
		{"repeated states", []string{"closed", "not-started"}, []listedItem{want[0], want[2]}},
		{"duplicate state", []string{"closed", "closed"}, want[2:]},
		{"no matches", []string{"landed"}, []listedItem{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := listItems(t, db, tc.states...); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("list = %#v, want %#v", got, tc.want)
			}
		})
	}
	if after := eventsOfKind(t, db, "item.update"); after != before {
		t.Fatalf("list appended events: before %d, after %d", before, after)
	}
}

func TestListItemsEmptyStore(t *testing.T) {
	db := filepath.Join(scratch(t, "list-empty"), "board.sqlite3")
	s, err := store.InitFixture(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := listItems(t, db); len(got) != 0 {
		t.Fatalf("empty store returned %#v", got)
	}
}

func TestPositionalItemIDShowAndConflict(t *testing.T) {
	db := filepath.Join(scratch(t, "positional-show"), "board.sqlite3")
	seed, err := store.InitFixture(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := apply(t, db, envelope(t, "item.record", "item-pos", base("item-pos", "positional title"))); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	if code, out := run(t, "show", "--store", db, "item-pos"); code != 0 || !strings.Contains(string(out), `"item_id":"item-pos"`) {
		t.Fatalf("positional show: %d %s", code, out)
	}
	if code, _ := run(t, "show", "--store", db, "--item", "item-pos", "item-other"); code != 2 {
		t.Fatalf("conflicting show ids exit=%d, want 2", code)
	}
	if code, _ := run(t, "show", "--store", db, "item-pos", "item-other"); code != 2 {
		t.Fatalf("two positional ids exit=%d, want 2", code)
	}
}

func TestLifecyclePositionalAndReasonWhy(t *testing.T) {
	db := filepath.Join(scratch(t, "positional-lifecycle"), "board.sqlite3")
	seed, err := store.InitFixture(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := apply(t, db, envelope(t, "item.record", "item-life", base("item-life", "lifecycle title"))); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	if code, out := run(t, "close", "item-life", "--store", db, "--why", "no longer needed", "--by", "owner", "--now", "2026-12-15T00:00:00Z"); code != 0 {
		t.Fatalf("positional close --why: %d %s", code, out)
	}
	if code, _ := run(t, "reopen", "--store", db, "--item", "item-life", "item-other", "--reason", "work returns", "--by", "owner"); code != 2 {
		t.Fatalf("conflicting lifecycle ids exit=%d, want 2", code)
	}
	if code, _ := run(t, "close", "item-life", "--store", db, "--reason", "a", "--why", "b", "--by", "owner"); code != 2 {
		t.Fatalf("conflicting reason flags exit=%d, want 2", code)
	}
}

func TestListItemsUsageAndMissingStore(t *testing.T) {
	// Run outside any repository: the checkout's own store must not answer for a missing --store.
	outside := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	for _, args := range [][]string{{"list"}, {"list", "--store", "unused", "extra"}, {"list", "--unknown"}} {
		if code, out := run(t, args...); code != 2 || len(out) != 0 {
			t.Fatalf("%v exited %d: %s", args, code, out)
		}
	}
	db := filepath.Join(scratch(t, "list-missing"), "absent.sqlite3")
	if code, out := run(t, "list", "--store", db); code != 2 || len(out) != 0 {
		t.Fatalf("missing store exited %d: %s", code, out)
	}
	if code, out := run(t, "list", "--help"); code != 0 || len(out) == 0 {
		t.Fatalf("help exited %d: %s", code, out)
	}
}

func TestListItemsExplicitJSONAndAll(t *testing.T) {
	db := filepath.Join(scratch(t, "list-json-all"), "board.sqlite3")
	seed, err := store.InitFixture(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := apply(t, db, envelope(t, "item.record", "item-a", base("item-a", "title item-a"))); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	if code, out := run(t, "list", "--store", db, "--json", "--all"); code != 0 {
		t.Fatalf("list --json --all: %d %s", code, out)
	} else {
		var got struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(out, &got); err != nil || got.Kind != "item.list" {
			t.Fatalf("list record: %v %s", err, out)
		}
	}
	for _, args := range [][]string{
		{"list", "--store", db, "--table", "--json"},
		{"list", "--store", db, "--all", "--state", "closed"},
		{"list", "--store", db, "extra"},
	} {
		if code, _ := run(t, args...); code != 2 {
			t.Fatalf("negative usage %v: exit=%d, want 2", args, code)
		}
	}
}

func TestListItemsTable(t *testing.T) {
	db := filepath.Join(scratch(t, "list-table"), "board.sqlite3")
	for _, id := range []string{"item-a", "item-b"} {
		in := base(id, "title "+id)
		if id == "item-b" {
			in.BlockedBy = []string{"item-a"}
		}
		if code, out := apply(t, db, envelope(t, "item.record", id, in)); code != 0 {
			t.Fatalf("apply exited %d: %s", code, out)
		}
	}
	if code, out := run(t, "state", "--store", db, "--item", "item-b", "--state", "in-queue", "--now", "2026-11-11T01:02:03Z"); code != 0 {
		t.Fatalf("state exited %d: %s", code, out)
	}

	// Default output remains JSON item.list.
	if got := listItems(t, db); len(got) != 2 {
		t.Fatalf("default list returned %d items, want 2", len(got))
	}

	// --table prints a readable table with header and aligned rows.
	code, out := run(t, "list", "--store", db, "--table")
	if code != 0 {
		t.Fatalf("list --table exited %d: %s", code, out)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("list --table printed %d lines, want 3:\n%s", len(lines), out)
	}
	if !strings.HasPrefix(lines[0], "TITLE") || !strings.Contains(lines[0], "ITEM") || !strings.Contains(lines[0], "STATE") {
		t.Fatalf("title-first header columns: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "title item-a") {
		t.Fatalf("queue row is not title-first: %q", lines[1])
	}
	if !strings.Contains(lines[1], "item-a") || !strings.Contains(lines[1], "not-started") || !strings.Contains(lines[1], "title item-a") {
		t.Fatalf("unexpected row 1: %q", lines[1])
	}
	if !strings.Contains(lines[2], "item-b") || !strings.Contains(lines[2], "in-queue") || !strings.Contains(lines[2], "item-a") || !strings.Contains(lines[2], "title item-b") {
		t.Fatalf("unexpected row 2: %q", lines[2])
	}

	// --table respects --state filtering.
	code, out = run(t, "list", "--store", db, "--table", "--state", "in-queue")
	if code != 0 {
		t.Fatalf("list --table --state exited %d: %s", code, out)
	}
	lines = strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "item-b") {
		t.Fatalf("filtered table = %q", out)
	}
}

func TestListItemsDesignDocAndSeat(t *testing.T) {
	db := filepath.Join(scratch(t, "list-design-seat"), "board.sqlite3")

	withFields := base("item-with-fields", "With design_doc and seat")
	withFields.DesignDoc = "docs/design/example.md"
	withFields.Seat = "design"
	if code, out := apply(t, db, envelope(t, "item.record", withFields.ItemID, withFields)); code != 0 {
		t.Fatalf("apply withFields exited %d: %s", code, out)
	}

	withoutFields := base("item-without-fields", "Without design_doc or seat")
	if code, out := apply(t, db, envelope(t, "item.record", withoutFields.ItemID, withoutFields)); code != 0 {
		t.Fatalf("apply withoutFields exited %d: %s", code, out)
	}

	got := listItems(t, db)
	want := []listedItem{
		{
			ItemID:    "item-with-fields",
			Title:     "With design_doc and seat",
			State:     "not-started",
			DesignDoc: "docs/design/example.md",
			Seat:      "design",
			BlockedBy: []string{},
			UpdatedAt: "2026-11-10T00:00:00Z",
		},
		{
			ItemID:    "item-without-fields",
			Title:     "Without design_doc or seat",
			State:     "not-started",
			BlockedBy: []string{},
			UpdatedAt: "2026-11-10T00:00:00Z",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list = %#v, want %#v", got, want)
	}

	// Verify raw JSON payload keys are present when set and omitted when empty.
	code, raw := run(t, "list", "--store", db)
	if code != 0 {
		t.Fatalf("list exited %d: %s", code, raw)
	}
	var env struct {
		Payload struct {
			Items []map[string]any `json:"items"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal raw list: %v", err)
	}
	if env.Payload.Items[0]["design_doc"] != "docs/design/example.md" {
		t.Fatalf("item[0].design_doc = %v, want docs/design/example.md", env.Payload.Items[0]["design_doc"])
	}
	if env.Payload.Items[0]["seat"] != "design" {
		t.Fatalf("item[0].seat = %v, want design", env.Payload.Items[0]["seat"])
	}
	if _, ok := env.Payload.Items[1]["design_doc"]; ok {
		t.Fatalf("item[1] unexpectedly had design_doc: %v", env.Payload.Items[1]["design_doc"])
	}
	if _, ok := env.Payload.Items[1]["seat"]; ok {
		t.Fatalf("item[1] unexpectedly had seat: %v", env.Payload.Items[1]["seat"])
	}
}
