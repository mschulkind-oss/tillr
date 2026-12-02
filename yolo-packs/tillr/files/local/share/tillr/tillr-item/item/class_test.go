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

func seedClassItem(t *testing.T, s *store.Store, id, state string, express bool) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	p := map[string]any{
		"item_id":       id,
		"title":         "class test item",
		"state":         state,
		"allowed_paths": []string{"tools/tillr-item/"},
		"rank":          "am",
		"express":       express,
		"criteria": []map[string]any{
			{"criterion_id": "c1", "text": "first criterion", "state": "open"},
			{"criterion_id": "c2", "text": "second criterion", "state": "open"},
		},
	}
	if state == "blocked" {
		p["waiting_on"] = map[string]any{"waiter": "owner", "reason": "needs ruling", "source": "state"}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "seed-" + id,
		Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
		CreatedAt:     at,
		Payload:       raw,
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, env)
		return err
	}); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

func TestSetClassSwitchesNonTerminalAndPreservesFields(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(scratch(t), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, st := range []string{"not-started", "in-queue", "blocked"} {
		id := "item-" + st
		seedClassItem(t, s, id, st, false)
		at := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)

		var env record.Envelope
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			env, err = item.SetClass(ctx, tx, id, true, "urgent fix", "whale", at)
			return err
		}); err != nil {
			t.Fatalf("%s to express: %v", st, err)
		}

		var got struct {
			ItemID   string `json:"item_id"`
			Express  bool   `json:"express"`
			Rank     string `json:"rank"`
			Criteria []any  `json:"criteria"`
		}
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			t.Fatal(err)
		}
		if !got.Express || got.ItemID != id || got.Rank != "am" || len(got.Criteria) != 2 {
			t.Fatalf("%s unexpected payload: %s", st, env.Payload)
		}

		// Idempotent repeat appends no second event.
		var beforeEvents int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, item.UpdateKind, id).Scan(&beforeEvents)
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SetClass(ctx, tx, id, true, "repeat", "whale", at.Add(time.Minute))
			return err
		}); err != nil {
			t.Fatalf("%s idempotent repeat: %v", st, err)
		}
		var afterEvents int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, item.UpdateKind, id).Scan(&afterEvents)
		}); err != nil {
			t.Fatal(err)
		}
		if afterEvents != beforeEvents {
			t.Fatalf("%s idempotent repeat appended event: %d -> %d", st, beforeEvents, afterEvents)
		}

		// Switch back to ordinary.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err = item.SetClass(ctx, tx, id, false, "move back to ordinary", "owner", at.Add(2*time.Minute))
			return err
		}); err != nil {
			t.Fatalf("%s to ordinary: %v", st, err)
		}
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			t.Fatal(err)
		}
		if got.Express {
			t.Fatalf("%s expected express=false, got true", st)
		}
	}
}

func TestSetClassRefusesTerminalAndMissingItems(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(scratch(t), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	at := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	for _, st := range []string{"landed", "resolved-elsewhere", "closed"} {
		id := "item-" + st
		if st == "closed" {
			seedClassItem(t, s, id, "in-queue", false)
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, id, "done", "owner", at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			seedClassItem(t, s, id, st, false)
		}
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SetClass(ctx, tx, id, true, "too late", "owner", at.Add(time.Minute))
			return err
		})
		rej, ok := item.RejectionOf(err)
		if !ok || rej.Rule != "state-terminal" {
			t.Fatalf("%s: expected state-terminal rejection, got %v", st, err)
		}
	}

	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetClass(ctx, tx, "item-missing", true, "missing", "owner", at)
		return err
	})
	rej, ok := item.RejectionOf(err)
	if !ok || rej.Rule != "not-found" {
		t.Fatalf("missing item: expected not-found rejection, got %v", err)
	}
}
