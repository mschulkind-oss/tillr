package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestDrainEndedWorkSavedRule(t *testing.T) {
	const ruleID = "drain-ended-work-saved"

	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == ruleID })
	if idx < 0 {
		t.Fatalf("missing %s rule", ruleID)
	}
	rule := rules[idx]
	if rule.When.GroupBy != "run_id" || rule.When.Pattern != watch.PredicateMatch ||
		rule.Delivery.Receiver != "triage" || !slices.Equal(rule.Delivery.AlsoNotify, []string{"subscribers"}) ||
		rule.When.ClearWhen == nil {
		t.Fatalf("unexpected %s configuration: %+v", ruleID, rule)
	}

	var lintOut, lintErr bytes.Buffer
	if code := run(t.Context(), []string{"lint", "../.."}, &lintOut, &lintErr); code != 0 {
		t.Fatalf("tillr watch lint failed (%d): stdout=%q stderr=%q", code, lintOut.String(), lintErr.String())
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Root: t.TempDir(), Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	for _, it := range [][2]string{{"item-closed", "closed"}, {"item-landed", "landed"}} {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, ?, ?)`,
				it[0], "Ended item", it[1], now.UnixMilli())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendKind := func(kind, runID string, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &runID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	save := func(runID, itemID, state string) {
		appendKind("drain.ended-work-saved", runID, wire.EndedWorkSaved{
			RunID: runID, ItemID: itemID, ItemState: state, LaneID: "lane-1",
			Ref: "refs/tillr/ended/" + runID, Repository: "/repo", Reason: "ended-item-lane",
			KeptFiles: 1, KeptBytes: 2,
		})
	}
	pending := func() []watch.Notice {
		t.Helper()
		results, err := e.EvaluateRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, res := range results {
			if res.ID == ruleID && (res.Diagnostic() != "" || res.Skipped != 0) {
				t.Fatalf("unexpected evaluation result: %+v", res)
			}
		}
		n, err := e.Pending(ctx, "tillr-triage")
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(n, func(n watch.Notice) bool { return n.Bundle.RuleID != ruleID })
	}
	episode := func(runID string) (state, reason, settlement string) {
		t.Helper()
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT state, COALESCE(resolved_reason, ''), settlement_state FROM alert_episodes WHERE rule_id=? AND subject_key=?`,
				ruleID, runID).Scan(&state, &reason, &settlement)
		}); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Saves on closed and landed items still open one episode each, grouped by run.
	save("run-closed-a1-n1", "item-closed", "closed")
	save("run-landed-a1-n1", "item-landed", "landed")
	notices := pending()
	if len(notices) != 2 {
		t.Fatalf("want two open episodes for closed and landed items, got %+v", notices)
	}
	for _, n := range notices {
		if n.Bundle.Subject != "run-closed-a1-n1" && n.Bundle.Subject != "run-landed-a1-n1" {
			t.Fatalf("unexpected notice: %+v", n)
		}
	}

	// A disposition clears one episode; settlement stays open.
	appendKind("drain.ended-work-disposed", "run-closed-a1-n1", map[string]any{"run_id": "run-closed-a1-n1", "ended_sha": "abc", "disposition": "promote"})
	pending()
	if st, reason, sst := episode("run-closed-a1-n1"); st != "resolved" || reason != "condition-cleared" || sst != "uninvestigated" {
		t.Fatalf("disposed episode = (%q, %q, %q), want resolved/condition-cleared/uninvestigated", st, reason, sst)
	}

	// A prune clears the other; settlement stays open.
	appendKind("drain.ended-work-pruned", "run-landed-a1-n1", map[string]any{"run_id": "run-landed-a1-n1", "ref": "refs/tillr/ended/run-landed-a1-n1", "ended_sha": "def", "prune_reason": "trunk-contains"})
	pending()
	if st, _, _ := episode("run-landed-a1-n1"); st != "resolved" {
		t.Fatalf("pruned episode state = %q, want resolved", st)
	}
	if st, reason, sst := episode("run-landed-a1-n1"); st != "resolved" || reason != "condition-cleared" || sst != "uninvestigated" {
		t.Fatalf("pruned episode = (%q, %q, %q), want resolved/condition-cleared/uninvestigated", st, reason, sst)
	}
}
