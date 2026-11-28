package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// TestOperatorHandActionRules covers the notification-only rules that alert on an
// operator's hand action of a kind whose taker has landed.
func TestOperatorHandActionRules(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	var picked []watch.Rule
	for _, id := range []string{"operator-hand-action-item", "operator-hand-action-fault"} {
		i := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == id })
		if i < 0 {
			t.Fatalf("missing %s rule", id)
		}
		picked = append(picked, rules[i])
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: picked, Clock: func() time.Time { return now }}
	if _, err := e.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	appendEvent := func(kind, item string, payload map[string]any) {
		t.Helper()
		payload["item_id"] = item
		body, _ := json.Marshal(payload)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &item, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		if _, err := e.Evaluate(ctx); err != nil {
			t.Fatal(err)
		}
		n, err := e.Pending(ctx, "tillr-triage")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Non-operator actors, unlanded kinds and owner-quoted closes stay quiet.
	appendEvent("item.update", "item-a", map[string]any{"lifecycle_by": "drain"})
	appendEvent("item.update", "item-a", map[string]any{"lifecycle_by": "tillr-item/sync"})
	appendEvent("item.update", "item-a", map[string]any{"lifecycle_by": "judge", "hand_action": 3})
	appendEvent("item.update", "item-a", map[string]any{"lifecycle_by": "owner", "hand_action": 3})
	appendEvent("item.update", "item-a", map[string]any{"lifecycle_by": "operator", "hand_action": 1})
	appendEvent("drain.item-fault-cleared", "item-a", map[string]any{"by": "drain"})
	appendEvent("drain.item-fault-cleared", "item-a", map[string]any{"by": "operator", "hand_action": 3})
	if n := pending(); len(n) != 0 {
		t.Fatalf("ignored events opened notices: %+v", n)
	}

	appendEvent("item.update", "item-b", map[string]any{"lifecycle_by": "operator", "hand_action": 3})
	appendEvent("drain.item-fault-cleared", "item-c", map[string]any{"by": "operator", "hand_action": 4})
	notices := pending()
	if len(notices) != 2 {
		t.Fatalf("want two notices, got %+v", notices)
	}
	for _, n := range notices {
		sum := n.Bundle.Guidance.Summary
		if !strings.Contains(sum, "operator") || !strings.Contains(sum, n.Bundle.Subject) {
			t.Fatalf("notice does not name actor and item: %q", sum)
		}
	}
}
