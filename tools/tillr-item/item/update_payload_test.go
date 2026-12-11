package item_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestItemUpdateOmitsAllowedPathsWhileKeepingItemsAuthoritative(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "board.sqlite3"))
	if err != nil {
		t.Fatalf("init fixture: %v", err)
	}
	defer s.Close()

	paths := []string{"tools/a/", "tools/b/", "docs/c/"}
	applyItem := func(title, state string, allowed []string, at time.Time) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"item_id":       "item-trim-paths",
			"title":         title,
			"state":         state,
			"seat":          "build",
			"allowed_paths": allowed,
			"criteria": []map[string]any{
				{"criterion_id": "c1", "text": "works", "state": "open"},
			},
			"blocked_by": []string{},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		env := record.Envelope{
			Kind:      item.RecordKind,
			CreatedAt: at,
			Payload:   raw,
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, env)
			return err
		}); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}

	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	applyItem("Initial title", "in-queue", paths, now)

	// Update via Apply, SetRank, SetClass, SetState.
	applyItem("Updated title", "in-queue", paths, now.Add(time.Second))

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.SetRank(ctx, tx, "item-trim-paths", "001", now.Add(2*time.Second)); err != nil {
			return err
		}
		if _, err := item.SetClass(ctx, tx, "item-trim-paths", true, "urgent", "owner", now.Add(3*time.Second)); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, "item-trim-paths", "blocked", now.Add(4*time.Second), item.WaitingOn{Waiter: "owner", Reason: "waiting"})
		return err
	}); err != nil {
		t.Fatalf("updates: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		// items.allowed_paths remains authoritative.
		var storedPathsRaw string
		if err := r.QueryRow(`SELECT allowed_paths FROM items WHERE item_id = 'item-trim-paths'`).Scan(&storedPathsRaw); err != nil {
			return err
		}
		var storedPaths []string
		if err := json.Unmarshal([]byte(storedPathsRaw), &storedPaths); err != nil {
			return err
		}
		if len(storedPaths) != len(paths) {
			t.Fatalf("items.allowed_paths = %v, want %v", storedPaths, paths)
		}

		// Every item.update event must omit allowed_paths.
		rows, err := r.Query(`SELECT seq, payload FROM events WHERE kind = ? AND object_id = 'item-trim-paths' ORDER BY seq`, item.UpdateKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		updateCount := 0
		for rows.Next() {
			var seq int64
			var payloadRaw string
			if err := rows.Scan(&seq, &payloadRaw); err != nil {
				return err
			}
			updateCount++
			var obj map[string]any
			if err := json.Unmarshal([]byte(payloadRaw), &obj); err != nil {
				return err
			}
			if _, exists := obj["allowed_paths"]; exists {
				t.Errorf("item.update seq %d still contains allowed_paths: %s", seq, payloadRaw)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if updateCount < 4 {
			t.Fatalf("expected at least 4 item.update events, got %d", updateCount)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify: %v", err)
	}
}
