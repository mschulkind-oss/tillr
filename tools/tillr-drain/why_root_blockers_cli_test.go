package main_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"

	"github.com/mschulkind-oss/tillr/store"
)

// A chain of three waits in the store: item-w waits on item-mid, which waits on item-end.
// The root blocker of item-w is item-end, reached by the whole chain.
func rootBlockerChainFixture(t *testing.T, nestedSplit bool) string {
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
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES ('item-w','item-mid','blocked_by')`); err != nil {
			return err
		}
		if nestedSplit {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES
				('item-child','Required child','in-queue',1),
				('item-optional','Optional sibling','in-queue',1)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_splits(parent_id,statement) VALUES
				('item-mid','{"parts":[{"label":"required","item_id":"item-child","required":true}]}'),
				('item-child','{"parts":[{"label":"required","item_id":"item-end","required":true},{"label":"optional","item_id":"item-optional","required":false}]}')`); err != nil {
				return err
			}
		} else if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES ('item-mid','item-end','blocked_by')`); err != nil {
			return err
		}
		_, err := item.WaitCondition(context.Background(), tx, item.WaitConditionRequest{
			ItemID: "item-end", Condition: "models present", Reason: "waiting for model weights",
			Source: item.ConditionSourceHand, By: "owner", At: time.Now().UTC(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWhyShowsRootBlockersInTextAndJSON(t *testing.T) {
	assertWhyHeldRootBlocker(t, false, "root", "item-w > item-mid > item-end")
}

func TestWhyRootBlockersEnrichesRequiredGrandchild(t *testing.T) {
	assertWhyHeldRootBlocker(t, true, "split-leaf", "item-w > item-mid > item-child > item-end")
}

func assertWhyHeldRootBlocker(t *testing.T, nestedSplit bool, kind, wantPath string) {
	t.Helper()
	path := rootBlockerChainFixture(t, nestedSplit)
	const reason = "condition-wait"
	const mover = "owner; resolve the recorded hold"

	code, out := invoke(t, "why", "item-w", "--store", path)
	if code != 0 {
		t.Fatalf("why item-w: %d %s", code, out)
	}
	want := "root blocker: item-end (" + kind + ", in-queue) via " + wantPath + "\n  held: " + reason + "; mover: " + mover
	if !strings.Contains(string(out), want) || strings.Contains(string(out), "item-optional") {
		t.Fatalf("why text should report %q, without the optional sibling:\n%s", want, out)
	}

	code, raw := invoke(t, "why", "item-w", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("why item-w --json: %d %s", code, raw)
	}
	var answer struct {
		ItemID       string `json:"item_id"`
		RootBlockers struct {
			Roots []struct {
				ItemID string   `json:"item_id"`
				Kind   string   `json:"kind"`
				State  string   `json:"state"`
				Path   []string `json:"path"`
				Reason string   `json:"reason"`
				Mover  string   `json:"mover"`
			} `json:"roots"`
			Loops []json.RawMessage `json:"loops"`
		} `json:"root_blockers"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("why --json is not JSON: %v\n%s", err, raw)
	}
	roots := answer.RootBlockers.Roots
	if answer.ItemID != "item-w" || len(roots) != 1 || roots[0].ItemID != "item-end" || roots[0].Kind != kind || roots[0].State != "in-queue" || roots[0].Reason != reason || roots[0].Mover != mover {
		t.Fatalf("why --json root_blockers.roots = %+v\n%s", roots, raw)
	}
	if got := strings.Join(roots[0].Path, " > "); got != wantPath {
		t.Fatalf("why --json path = %q", got)
	}
	if answer.RootBlockers.Loops == nil || len(answer.RootBlockers.Loops) != 0 {
		t.Fatalf("why --json loops = %v, want empty list", answer.RootBlockers.Loops)
	}
}

func TestWhyRootBlockersEmptyWithoutDependency(t *testing.T) {
	path := rootBlockerChainFixture(t, false)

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
