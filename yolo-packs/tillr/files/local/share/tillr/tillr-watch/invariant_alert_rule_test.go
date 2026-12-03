package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestDrainInvariantAlertRule(t *testing.T) {
	const ruleID = "drain-invariant-alert"
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	if rules[idx].Delivery.Receiver != "operator-session" {
		t.Fatalf("receiver = %q, want operator-session", rules[idx].Delivery.Receiver)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules[idx : idx+1], Clock: func() time.Time { return now }}

	appendAlert := func(kind, oid string, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "invariant", ObjectID: &oid, At: now, Payload: body})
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
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	// A clear with no open alert opens nothing.
	oid := "worktree-missing:/repo/.tillr/lanes/item-a/worktree"
	appendAlert(wire.InvariantAlertClearKind, oid, map[string]string{
		"kind":    "worktree-missing",
		"subject": "/repo/.tillr/lanes/item-a/worktree",
	})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("a clear without an alert opened notices: %+v", notices)
	}

	// Opening an alert surfaces the summary, observed text, and remedy command.
	remedy := "Inspect `git -C /repo worktree list --porcelain` (if owned by another tool, remove with that tool's command); otherwise `git -C /repo worktree prune`"
	appendAlert(wire.InvariantAlertKind, oid, map[string]string{
		"kind":     "worktree-missing",
		"subject":  "/repo/.tillr/lanes/item-a/worktree",
		"observed": "registered in git and absent on disk",
		"remedy":   remedy,
	})
	notices := pending()
	if len(notices) != 1 {
		t.Fatalf("notices = %d, want 1", len(notices))
	}
	if !strings.Contains(notices[0].Bundle.Guidance.Summary, "worktree-missing") || !strings.Contains(notices[0].Bundle.Guidance.Summary, "absent on disk") {
		t.Fatalf("summary = %q", notices[0].Bundle.Guidance.Summary)
	}
	if len(notices[0].Bundle.Guidance.Do) != 1 || notices[0].Bundle.Guidance.Do[0] != remedy {
		t.Fatalf("do = %v, want [%q]", notices[0].Bundle.Guidance.Do, remedy)
	}

	// Clearing removes the pending notice.
	now = now.Add(time.Minute)
	appendAlert(wire.InvariantAlertClearKind, oid, map[string]string{
		"kind":    "worktree-missing",
		"subject": "/repo/.tillr/lanes/item-a/worktree",
	})
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("after clear, notices = %+v, want 0", notices)
	}

	// D-TW2: no items or faults were created by the watch rule.
	var itemCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items`).Scan(&itemCount)
	}); err != nil {
		t.Fatal(err)
	}
	if itemCount != 0 {
		t.Fatalf("itemCount = %d, want 0 (D-TW2 notification-only)", itemCount)
	}
}
