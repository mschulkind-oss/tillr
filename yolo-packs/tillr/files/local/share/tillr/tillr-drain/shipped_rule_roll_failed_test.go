package main

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// This test drives the shipped drain-roll-failed rule with a drain.post-landing-action
// event shaped as the loop records a failed roll and as it records a good one.
func TestShippedRollFailedRule(t *testing.T) {
	const ruleID = "drain-roll-failed"
	rules, err := watch.LoadRules(filepath.Join("..", "tillr-watch", "rules"))
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	record := func(t *testing.T, payload string) []watch.Notice {
		t.Helper()
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		now := time.Date(2026, 11, 29, 23, 40, 0, 0, time.UTC)
		e := watch.Evaluator{Store: s, Root: t.TempDir(), Rules: rules, Clock: func() time.Time { return now }}
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		tip := "abc123"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(eventOf(tip, payload, now))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}
	if n := record(t, `{"action":"roll","detail":"sh: exit status 1: loop check failed","what":""}`); len(n) != 1 || n[0].Bundle.RuleID != ruleID {
		t.Fatalf("failed roll: want one %s notice, got %+v", ruleID, n)
	}
	if n := record(t, `{"action":"roll","detail":"","what":""}`); len(n) != 0 {
		t.Fatalf("good roll opened notices: %+v", n)
	}
	if n := record(t, `{"action":"push","detail":"rejected","what":""}`); len(n) != 0 {
		t.Fatalf("failed push opened a roll notice: %+v", n)
	}
}

func eventOf(tip, payload string, at time.Time) event.Event {
	return event.Event{Kind: "drain.post-landing-action", ObjectType: "landing", ObjectID: &tip, Payload: []byte(payload), At: at}
}
