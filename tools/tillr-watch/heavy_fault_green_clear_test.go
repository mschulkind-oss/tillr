package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// A green ended heavy proof of the live trunk tip clears an open fault episode
// for an older tip; a red ending, a mismatched or missing trunk_sha, or a proof
// recorded before the fault does not.
func TestDrainHeavyFaultClearsOnGreenLiveTipProof(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(rule watch.Rule) bool { return rule.ID == "drain-heavy-fault" })
	if idx < 0 {
		t.Fatal("missing drain-heavy-fault rule")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rules[idx]}, Clock: func() time.Time { return now }}
	appendEvent := func(kind, objectID string, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "commit", ObjectID: &objectID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	openSubjects := func() []string {
		t.Helper()
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range st.Alerts {
			out = append(out, a.Subject)
		}
		return out
	}
	const tipA = "1111111111111111111111111111111111111111"
	const tipB = "2222222222222222222222222222222222222222"
	if got := openSubjects(); len(got) != 0 {
		t.Fatalf("empty store opened episodes: %v", got)
	}
	appendEvent("drain.heavy-fault", tipA, map[string]string{"tip_sha": tipA, "detail": "left the trunk"})
	if got := openSubjects(); len(got) != 1 || got[0] != tipA {
		t.Fatalf("want one open episode for %s, got %v", tipA, got)
	}

	progress := func(phase, outcome, tip, trunk string) map[string]string {
		p := map[string]string{"tip_sha": tip, "phase": phase, "outcome": outcome}
		if trunk != "" {
			p["trunk_sha"] = trunk
		}
		return p
	}
	// A current-tip fault remains open when a delayed green arrives for an older tip.
	now = now.Add(time.Minute)
	appendEvent("drain.heavy-fault", tipB, map[string]string{"tip_sha": tipB, "detail": "current tip fault"})
	if got := openSubjects(); len(got) != 2 {
		t.Fatalf("want old and current-tip episodes open, got %v", got)
	}
	appendEvent("drain.heavy-progress", tipA, progress("ended", "green", tipA, tipB))
	if got := openSubjects(); len(got) != 2 {
		t.Fatalf("delayed old-tip green must not clear current-tip fault, got %v", got)
	}

	// Red, mismatched trunk, and missing trunk_sha must not clear.
	now = now.Add(time.Minute)
	appendEvent("drain.heavy-progress", tipB, progress("ended", "red", tipB, tipB))
	appendEvent("drain.heavy-progress", tipB, progress("ended", "green", tipB, tipA))
	appendEvent("drain.heavy-progress", tipB, progress("ended", "green", tipB, ""))
	if got := openSubjects(); len(got) != 2 {
		t.Fatalf("red or mismatched proofs cleared an episode: %v", got)
	}

	// A green ended proof of the live trunk tip clears it.
	now = now.Add(time.Minute)
	appendEvent("drain.heavy-progress", tipB, progress("ended", "green", tipB, tipB))
	if got := openSubjects(); len(got) != 0 {
		t.Fatalf("green proof of live tip left episodes open: %v", got)
	}
}
