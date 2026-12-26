package main_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A chain of three waits in the store: item-w waits on item-mid, which waits on item-end.
// The root blocker of item-w is item-end, reached by the whole chain.
func rootBlockerChainFixture(t *testing.T) string {
	t.Helper()
	path := fixture(t)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES
			('item-w','Waiting item','in-queue',1),
			('item-mid','Middle item','in-queue',1),
			('item-end','End item','in-queue',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES
			('item-w','item-mid','blocked_by'),
			('item-mid','item-end','blocked_by')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWhyShowsRootBlockersInTextAndJSON(t *testing.T) {
	path := rootBlockerChainFixture(t)

	code, out := invoke(t, "why", "item-w", "--store", path)
	if code != 0 {
		t.Fatalf("why item-w: %d %s", code, out)
	}
	want := "root blocker: item-end (root, in-queue) via item-w > item-mid > item-end"
	if !strings.Contains(string(out), want) {
		t.Fatalf("why text missing %q:\n%s", want, out)
	}

	code, raw := invoke(t, "why", "item-w", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("why item-w --json: %d %s", code, raw)
	}
	var answer struct {
		RootBlockers struct {
			Roots []struct {
				ItemID string   `json:"item_id"`
				Kind   string   `json:"kind"`
				State  string   `json:"state"`
				Path   []string `json:"path"`
			} `json:"roots"`
			Loops []json.RawMessage `json:"loops"`
		} `json:"root_blockers"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("why --json is not JSON: %v\n%s", err, raw)
	}
	roots := answer.RootBlockers.Roots
	if len(roots) != 1 || roots[0].ItemID != "item-end" || roots[0].Kind != "root" || roots[0].State != "in-queue" {
		t.Fatalf("why --json root_blockers.roots = %+v\n%s", roots, raw)
	}
	if got := strings.Join(roots[0].Path, " > "); got != "item-w > item-mid > item-end" {
		t.Fatalf("why --json path = %q", got)
	}
	if answer.RootBlockers.Loops == nil || len(answer.RootBlockers.Loops) != 0 {
		t.Fatalf("why --json loops = %v, want empty list", answer.RootBlockers.Loops)
	}
}

func TestWhyRootBlockersEmptyForUnblockedItem(t *testing.T) {
	path := rootBlockerChainFixture(t)

	code, raw := invoke(t, "why", "item-end", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("why item-end --json: %d %s", code, raw)
	}
	if !strings.Contains(string(raw), `"root_blockers": {`) || !strings.Contains(string(raw), `"roots": []`) {
		t.Fatalf("why --json for unblocked item lacks an empty root_blockers list:\n%s", raw)
	}
	code, out := invoke(t, "why", "item-end", "--store", path)
	if code != 0 {
		t.Fatalf("why item-end: %d %s", code, out)
	}
	if strings.Contains(string(out), "root blocker:") {
		t.Fatalf("why text for unblocked item names a root blocker:\n%s", out)
	}
}
