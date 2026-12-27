package escalation

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRouteEscalation(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   Input
		want Route
	}{
		{"whale active does not change the route", Input{Whale: true}, Route{"raised", "design", ""}},
		{"no whale routes to design", Input{}, Route{"raised", "design", ""}},
		{"owner policy routes to design", Input{OwnerOnly: true, Whale: true}, Route{"raised", "design", ""}},
		{"committed question uses question route", Input{Question: true}, Route{"question", "owner", ""}},
	} {
		if got := RouteEscalation(tc.in); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func openTestStore(t *testing.T) (context.Context, string, *store.Store) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return ctx, path, s
}

func TestWhaleActiveReadsForegroundDelivery(t *testing.T) {
	ctx, path, s := openTestStore(t)
	if active, err := WhaleActive(ctx, path); err != nil || active {
		t.Fatalf("empty store: active=%v err=%v", active, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS foreground_delivery(waiting_since INTEGER)`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO foreground_delivery(waiting_since) VALUES (NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active, err := WhaleActive(ctx, path); err != nil || active {
		t.Fatalf("detached row: active=%v err=%v", active, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE foreground_delivery SET waiting_since = 1`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if active, err := WhaleActive(ctx, path); err != nil || !active {
		t.Fatalf("waiting row: active=%v err=%v", active, err)
	}
}

func TestPromoteWhaleBoundPromotesOnlyAfterBound(t *testing.T) {
	ctx, path, s := openTestStore(t)
	start := time.UnixMilli(1_000_000)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec("INSERT INTO items(item_id,title,state,updated_at) VALUES('item-w','Work','in-queue',1)"); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{ConflictID: "c", ItemID: "item-w", RunID: "r", Text: TypedDiagnosisMarker, WaitingOn: "whale", Status: "whale", Mover: "whale"}, start)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := PromoteWhaleBound(ctx, path, start.Add(WhaleEscalationBound-time.Minute), 0); err != nil || len(got) != 0 {
		t.Fatalf("before bound: %v %v", got, err)
	}
	got, err := PromoteWhaleBound(ctx, path, start.Add(WhaleEscalationBound), 0)
	if err != nil || len(got) != 1 || got[0] != "item-w" {
		t.Fatalf("at bound: %v %v", got, err)
	}
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var conflicts map[string]item.Conflict
	if err := r.ReadTx(ctx, func(tx *store.Reader) (err error) {
		conflicts, err = item.ReadConflicts(tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c := conflicts["item-w"]; c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" || !strings.Contains(c.Text, "Vantage OQ-*") {
		t.Fatalf("re-routed conflict = %+v", c)
	}
	if got, err := PromoteWhaleBound(ctx, path, start.Add(2*WhaleEscalationBound), 0); err != nil || len(got) != 0 {
		t.Fatalf("second promotion: %v %v", got, err)
	}
}

func TestPromoteWhaleBoundSkipsTerminalItems(t *testing.T) {
	t.Run("resolved-elsewhere does not crash", func(t *testing.T) {
		ctx, path, s := openTestStore(t)
		start := time.UnixMilli(1_000_000)
		itemID := "item-design-design-yeet-wire-usage-stack"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?, 'Yeet', 'in-queue', 1)`, itemID); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, item.Conflict{
				ConflictID: "c-yeet",
				ItemID:     itemID,
				RunID:      "r-yeet",
				Text:       TypedDiagnosisMarker,
				WaitingOn:  Whale,
				Status:     Whale,
				Mover:      Whale,
			}, start); err != nil {
				return err
			}
			_, err := item.SetStateWithReceipt(ctx, tx, itemID, "resolved-elsewhere", start.Add(time.Minute), item.MoveReceipt{
				ResolvesVia: "doc:docs/design/yeet-wire-usage-stack.md",
				By:          "tillr-item/sync",
				Reason:      "design stage reached BUILT",
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}

		got, err := PromoteWhaleBound(ctx, path, start.Add(2*WhaleEscalationBound), 0)
		if err != nil {
			t.Fatalf("PromoteWhaleBound returned error on resolved-elsewhere item: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("PromoteWhaleBound promoted terminal item: %v", got)
		}
	})

	t.Run("skips resolved-elsewhere closed landed while promoting active", func(t *testing.T) {
		ctx, path, s := openTestStore(t)
		start := time.UnixMilli(1_000_000)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, id := range []string{"item-resolved", "item-closed", "item-landed", "item-active"} {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?, 'Work', 'in-queue', 1)`, id); err != nil {
					return err
				}
				if err := item.RecordConflict(tx, item.Conflict{
					ConflictID: "c-" + id,
					ItemID:     id,
					RunID:      "r-" + id,
					Text:       TypedDiagnosisMarker,
					WaitingOn:  Whale,
					Status:     Whale,
					Mover:      Whale,
				}, start); err != nil {
					return err
				}
			}
			if _, err := item.SetStateWithReceipt(ctx, tx, "item-resolved", "resolved-elsewhere", start.Add(time.Minute), item.MoveReceipt{
				ResolvesVia: "doc:docs/design/resolved.md",
				By:          "tillr-item/sync",
				Reason:      "graduated",
			}); err != nil {
				return err
			}
			if _, err := item.Close(ctx, tx, "item-closed", "superseded", "owner", start.Add(time.Minute)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed', updated_at = ? WHERE item_id = 'item-landed'`, start.Add(time.Minute).UnixMilli()); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		got, err := PromoteWhaleBound(ctx, path, start.Add(2*WhaleEscalationBound), 0)
		if err != nil {
			t.Fatalf("PromoteWhaleBound returned error: %v", err)
		}
		if len(got) != 1 || got[0] != "item-active" {
			t.Fatalf("promoted = %v, want [item-active]", got)
		}

		r, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var conflicts map[string]item.Conflict
		if err := r.ReadTx(ctx, func(tx *store.Reader) (err error) {
			conflicts, err = item.ReadConflicts(tx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if c := conflicts["item-active"]; c.Status != "raised" || c.WaitingOn != "design" {
			t.Fatalf("item-active conflict = %+v, want design", c)
		}
		for _, id := range []string{"item-resolved", "item-closed", "item-landed"} {
			if c := conflicts[id]; c.Status != Whale {
				t.Fatalf("%s conflict status = %q, want unchanged %q", id, c.Status, Whale)
			}
		}
	})
}
