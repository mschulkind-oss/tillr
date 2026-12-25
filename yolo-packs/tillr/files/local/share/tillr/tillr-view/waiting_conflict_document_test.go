package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// The stored view only says "no document exists" when neither the conflict nor the item
// names one, and never for a boundary-no-split conflict, whose remedy is the item's fence
// (TILLR-291).
func TestWaitingOwnerConflictDoesNotDenyTheDocument(t *testing.T) {
	for _, tc := range []struct {
		name, conflictID, designDoc string
		waiter                      bool
		wantMissing                 bool
		wantMover                   string
	}{
		{"boundary no-split", "boundary-no-split-run-1", "docs/design/work.md", false, false, "allowed_paths"},
		{"boundary no-split with a recorded wait", "boundary-no-split-run-1", "docs/design/work.md", true, false, "allowed_paths"},
		{"boundary no-split without a design doc", "boundary-no-split-run-1", "", true, false, "allowed_paths"},
		{"documented item", "conflict-run-1", "docs/design/work.md", false, false, "document question"},
		{"documented item with a recorded wait", "conflict-run-1", "docs/design/work.md", true, false, "document question"},
		{"undocumented item", "conflict-run-1", "", false, true, "document question"},
		{"undocumented item with a recorded wait", "conflict-run-1", "", true, true, "document question"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newServeHarness(t)
			const reason = "the fence refused the cohesive change"
			seed := item.SeedItem{ItemID: "item-conflicted", Title: "conflicted", State: "blocked", UpdatedAt: 1000, DesignDoc: tc.designDoc}
			if tc.waiter {
				seed.WaitingOn = &item.WaitingOn{Waiter: "owner", Reason: reason}
			}
			h.seed(seed)
			raw, err := json.Marshal(map[string]any{"conflict_id": tc.conflictID, "item_id": seed.ItemID, "run_id": "run-1", "text": reason, "status": "owner", "waiting_on": "owner", "mover": "owner"})
			if err != nil {
				t.Fatal(err)
			}
			h.exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1000,'item.conflict','item','item-conflicted','` + string(raw) + `')`)
			rows, err := readWaiting(context.Background(), h.store, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.ItemID != seed.ItemID {
					continue
				}
				if got := strings.Contains(row.Why, "no document exists"); got != tc.wantMissing {
					t.Errorf("why = %q, says no document exists = %v, want %v", row.Why, got, tc.wantMissing)
				}
				if !strings.Contains(row.Why, reason) || !strings.Contains(row.Mover, tc.wantMover) {
					t.Errorf("why = %q mover = %q, want reason %q and mover naming %q", row.Why, row.Mover, reason, tc.wantMover)
				}
				return
			}
			t.Fatal("no row for the conflicted item")
		})
	}
}

// A boundary-no-split hold keeps its reason when a later, unrelated conflict event is the
// item's latest conflict, and the document named by the item is never reported missing.
func TestWaitingBoundaryHoldSurvivesLaterConflict(t *testing.T) {
	h := newServeHarness(t)
	const reason = "the fence refused the cohesive change"
	seed := item.SeedItem{ItemID: "item-boundary", Title: "boundary", State: "blocked", UpdatedAt: 1000, DesignDoc: "docs/design/work.md"}
	seed.WaitingOn = &item.WaitingOn{Waiter: "owner", Reason: reason, Source: "conflict:boundary-no-split-run-1"}
	h.seed(seed)
	for i, cid := range []string{"boundary-no-split-run-1", "conflict-run-2"} {
		text := reason
		if i == 1 {
			text = "an unrelated conflict"
		}
		raw, err := json.Marshal(map[string]any{"conflict_id": cid, "item_id": seed.ItemID, "run_id": "run-1", "text": text, "status": "owner", "waiting_on": "owner", "mover": "owner"})
		if err != nil {
			t.Fatal(err)
		}
		h.exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (` + strconv.Itoa(1000+i) + `,'item.conflict','item','item-boundary','` + string(raw) + `')`)
	}
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ItemID != seed.ItemID {
			continue
		}
		if strings.Contains(row.Why, "no document exists") {
			t.Errorf("why = %q says no document exists", row.Why)
		}
		if !strings.Contains(row.Why, reason) || !strings.Contains(row.Mover, "allowed_paths") {
			t.Errorf("why = %q mover = %q, want the boundary reason and a widen-allowed_paths move", row.Why, row.Mover)
		}
		return
	}
	t.Fatal("no row for the boundary item")
}
