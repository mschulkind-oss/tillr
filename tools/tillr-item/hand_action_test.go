package main_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// eventPayloads returns the payload of every event of one kind, oldest first.
func eventPayloads(t *testing.T, db, kind string) []map[string]any {
	t.Helper()
	s, err := store.OpenRead(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	events, err := s.Events(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func lastPayload(t *testing.T, db, kind string) map[string]any {
	t.Helper()
	all := eventPayloads(t, db, kind)
	if len(all) == 0 {
		t.Fatalf("no %s event", kind)
	}
	return all[len(all)-1]
}

func TestPlaceHandActionRecordsReasonAndKind(t *testing.T) {
	path, _ := placeFixture(t, "g", "m")
	if code, out := run(t, "place", "--store", path, "--item", "1", "--to", "first", "--by", "operator", "--why", "blocker-to-front"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	p := lastPayload(t, path, "item.update")
	if p["placed_by"] != "operator" || p["placed_why"] != "blocker-to-front" || p["hand_action"] != float64(6) {
		t.Fatalf("operator blocker placement: %v", p)
	}
	if code, out := run(t, "place", "--store", path, "--item", "1", "--to", "last", "--by", "operator"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	p = lastPayload(t, path, "item.update")
	if p["placed_why"] != "reorder" || p["hand_action"] != float64(6) {
		t.Fatalf("operator reorder: %v", p)
	}
	if code, out := run(t, "place", "--store", path, "--item", "1", "--to", "first"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	p = lastPayload(t, path, "item.update")
	if _, has := p["hand_action"]; has || p["placed_by"] != "owner" || p["placed_why"] != "reorder" {
		t.Fatalf("owner placement records no hand action: %v", p)
	}
	if code, _ := run(t, "place", "--store", path, "--item", "1", "--to", "last", "--why", "because"); code == 0 {
		t.Fatal("an unknown placement reason was accepted")
	}
}

func TestFiledByOnAddRecordsFilerAndHandAction(t *testing.T) {
	db := scratch(t, "filed") + "/board.sqlite3"
	allowApplyInCharterIfUnset(t, db)
	in := base("item_a", "filed by the operator")
	if code, out := run(t, "apply", "--store", db, "--input", input(t, envelope(t, "item.record", "a", in)), "--now", "2026-11-10T00:00:00Z", "--by", "operator"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	p := lastPayload(t, db, "item.add")
	if p["filed_by"] != "operator" || p["hand_action"] != float64(7) {
		t.Fatalf("operator filing: %v", p)
	}
	in = base("item_b", "filed by a tool")
	if code, out := run(t, "apply", "--store", db, "--input", input(t, envelope(t, "item.record", "b", in)), "--now", "2026-11-10T00:00:00Z", "--by", "tillr-triage"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	p = lastPayload(t, db, "item.add")
	if p["filed_by"] != "tillr-triage" {
		t.Fatalf("tool filing: %v", p)
	}
	if _, has := p["hand_action"]; has {
		t.Fatalf("a tool filing records no hand action: %v", p)
	}
	// An update never carries the filer: it describes the one event that first wrote the item.
	if code, out := run(t, "apply", "--store", db, "--input", input(t, envelope(t, "item.record", "b2", in)), "--now", "2026-11-10T00:00:00Z", "--by", "operator"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if p = lastPayload(t, db, "item.update"); p["filed_by"] != nil {
		t.Fatalf("update carries filer: %v", p)
	}
}

func TestCloseHandActionKind(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
		by    string
		want  any
	}{
		{"operator close defaults to kind 2", nil, "operator", float64(2)},
		{"operator close states kind 4", []string{"--hand-action", "4"}, "operator", float64(4)},
		{"owner close records none", nil, "owner", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storedWithCriterion(t, "close-hand", "open")
			args := append([]string{"close", "--store", db, "--item", "item_042", "--reason", "refused on unrelated findings", "--by", tc.by, "--now", "2026-11-17T12:00:00Z"}, tc.extra...)
			if code, out := run(t, args...); code != 0 {
				t.Fatalf("%d %s", code, out)
			}
			if got := lastPayload(t, db, "item.update")["hand_action"]; got != tc.want {
				t.Fatalf("hand_action = %v, want %v", got, tc.want)
			}
		})
	}
	db := storedWithCriterion(t, "close-hand-bad", "open")
	if code, _ := run(t, "close", "--store", db, "--item", "item_042", "--reason", "x", "--by", "operator", "--hand-action", "9"); code == 0 {
		t.Fatal("kind 9 accepted")
	}
}

func TestFinishExistingLandingHandAction(t *testing.T) {
	db := storedWithCriterion(t, "finish-hand", "open")
	if code, out := findingState(t, db, "item_042", "in-queue"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	seedExistingLanding(t, db, false)
	if code, out := findingState(t, db, "item_042", "landed", "--finish-existing-landing", "--reason", "covered", "--by", "operator", "--resolves-via", "commit:abcd1234"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	p := lastPayload(t, db, "item.update")
	if p["lifecycle_action"] != "finish-existing-landing" || p["hand_action"] != float64(3) {
		t.Fatalf("finish-existing-landing: %v", p)
	}
}
