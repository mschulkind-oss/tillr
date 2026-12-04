package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// TestShippedBackendClosedRuleWithRealProducers drives every shipped watch rule
// (read from tools/tillr-watch/rules) with the real drain.RecordBackendOutcomes
// and drain.ProbeBackend. It lives here, not in tillr-watch, because the
// watcher must not link the drain package.
func TestShippedBackendClosedRuleWithRealProducers(t *testing.T) {
	const (
		ruleID      = "drain-backend-closed"
		finishKind  = "run.finish"
		primaryBack = "pi"
	)
	ctx := context.Background()
	scratchDir := t.TempDir()
	rules, err := watch.LoadRules(filepath.Join("..", "tillr-watch", "rules"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rules, func(r watch.Rule) bool { return r.ID == ruleID }) {
		t.Fatalf("missing %s rule", ruleID)
	}

	allStorePath := filepath.Join(scratchDir, "all-rules.db")
	allStore, err := store.Open(ctx, allStorePath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { allStore.Close() })

	allEval := watch.Evaluator{Store: allStore, Rules: rules}
	if _, err := allEval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}

	exitCode := 1
	finishBody, err := json.Marshal(map[string]any{
		"run_id":        "run-item-real-a1",
		"item_id":       "item-real",
		"lane_id":       "lane-1",
		"backend":       primaryBack,
		"state":         "exited",
		"end_cause":     "normal-exit",
		"exit_code":     exitCode,
		"stderr_tail":   "provider rate socket closed",
		"started_at":    "2026-11-22T16:29:00Z",
		"finished_at":   "2026-11-22T16:30:00Z",
		"artifact_refs": []any{},
		"spend_status":  "unavailable",
	})
	if err != nil {
		t.Fatal(err)
	}
	runObjID := "run-item-real-a1"
	if err := allStore.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       finishKind,
			ObjectType: "run",
			ObjectID:   &runObjID,
			At:         time.Now().UTC(),
			Payload:    finishBody,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := drain.RecordBackendOutcomes(ctx, allStorePath); err != nil {
		t.Fatal(err)
	}

	skipped, err := allEval.Evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if skipped[ruleID] != 0 {
		t.Fatalf("expected 0 skipped events for %s, got %+v", ruleID, skipped)
	}
	quiet, err := allEval.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(quiet) != 0 {
		t.Fatalf("a closing outcome alone must wake nobody, got %+v", quiet)
	}

	if err := drain.ProbeBackend(ctx, allStorePath, scratchDir, primaryBack, []string{"/bin/false"}); err == nil {
		t.Fatal("expected /bin/false probe to return an error")
	}
	if _, err := allEval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	allNotices, err := allEval.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(allNotices) != 1 || allNotices[0].Bundle.RuleID != ruleID || allNotices[0].Bundle.Subject != primaryBack {
		t.Fatalf("want only %s for %s across config/tillr/watch, got %+v", ruleID, primaryBack, allNotices)
	}

	if err := drain.ProbeBackend(ctx, allStorePath, scratchDir, primaryBack, []string{"/bin/false"}); err == nil {
		t.Fatal("expected repeat /bin/false probe to return an error")
	}
	if _, err := allEval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	stillPending, err := allEval.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatal(err)
	}
	if len(stillPending) != 1 || stillPending[0].AlertID != allNotices[0].AlertID {
		t.Fatalf("repeat failed ProbeBackend should keep one episode open: got %+v", stillPending)
	}

	if err := drain.ProbeBackend(ctx, allStorePath, scratchDir, primaryBack, []string{"/bin/true"}); err != nil {
		t.Fatalf("passing ProbeBackend failed: %v", err)
	}
	if _, err := allEval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var probeState string
	if err := allStore.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state FROM alert_episodes WHERE alert_id = ?`, allNotices[0].AlertID).Scan(&probeState)
	}); err != nil {
		t.Fatal(err)
	}
	if probeState != "resolved" {
		t.Fatalf("passing ProbeBackend should resolve %s episode, got state=%q", ruleID, probeState)
	}
}
