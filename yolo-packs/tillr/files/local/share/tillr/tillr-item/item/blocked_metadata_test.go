package item_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDefinitionUpdatePreservesBlockedMetadataAndReleaseClearsIt(t *testing.T) {
	s := syncStore(t)
	defer s.Close()
	runSync(t, s, "", doc("docs/api.md", proseBlock))
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{Waiter: "plan", Reason: "choose the sequence"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	report := runSync(t, s, "", doc("docs/api.md", strings.Replace(proseBlock, "Add the read API", "Add the read API safely", 1)))
	if report.UpdatedCount != 1 {
		t.Fatalf("sync did not update definition: %+v", report)
	}
	p := storedProsePayload(t, s)
	env := record.Envelope{Kind: item.RecordKind, ID: "definition-update", CreatedAt: syncAt}
	if p["waiting_on"].(map[string]any)["waiter"] != "plan" || p["underlying_state"] != "in-queue" {
		t.Fatalf("sync lost metadata: %+v", p)
	}
	// Show carries a derived place, not the legacy write record's ordering key.
	delete(p, "place")
	p["rank"] = column(t, s, "SELECT rank FROM items WHERE item_id='item-read-api'")
	p["title"] = "new definition"
	env.Payload, _ = json.Marshal(p)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := item.Apply(ctx, tx, env); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		w, underlying, err := item.ReadWaitingOn(r, "item-read-api")
		if err == nil && (w == nil || w.Waiter != "plan" || underlying != "in-queue") {
			t.Fatalf("apply lost metadata: %+v / %s", w, underlying)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p["state"] = "in-queue"
	env.Payload, _ = json.Marshal(p)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := item.Apply(ctx, tx, env); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		w, underlying, err := item.ReadWaitingOn(r, "item-read-api")
		if err == nil && (w != nil || underlying != "") {
			t.Fatalf("apply release kept metadata: %+v / %s", w, underlying)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResolvedElsewhereFixerUnblocksWaitingItems(t *testing.T) {
	s := syncStore(t)
	defer s.Close()
	runSync(t, s, "", doc("docs/api.md", proseBlock))
	ctx := context.Background()
	fixerID := "fixer-main-abcdef123456"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,'in-queue',?,'build')`,
			fixerID, "Fix trunk", syncAt.UnixMilli()); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{
			Waiter: "item:" + fixerID,
			Reason: "trunk-already-red: unit on abcdef123456",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, fixerID, "resolved-elsewhere", syncAt, item.MoveReceipt{
			Reason:      "fixed on main",
			By:          "operator",
			ResolvesVia: "commit:1234567890ab",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-read-api'`).Scan(&state); err != nil {
			return err
		}
		w, underlying, err := item.ReadWaitingOn(r, "item-read-api")
		if err != nil {
			return err
		}
		if state != "in-queue" || w != nil || underlying != "" {
			t.Fatalf("item-read-api after fixer resolved-elsewhere: state=%q waiting=%+v underlying=%q, want in-queue nil \"\"", state, w, underlying)
		}
		var released int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-read-api' AND json_extract(payload, '$.blocker')=?`,
			item.WaitReleasedKind, fixerID).Scan(&released); err != nil {
			return err
		}
		if released != 1 {
			t.Fatalf("item.wait-released count = %d, want 1", released)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
