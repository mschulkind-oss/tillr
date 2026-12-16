package item_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// decisionCharterJSON declares one non-landing kind with an unfinished review state.
// decisionMoves is appended to its lifecycle as the charter's decision_moves field.
func decisionCharterJSON(decisionMoves string) []byte {
	return []byte(`{
		"definition": "decision-qa",
		"version": 1,
		"kinds": {
			"bug": {
				"states": ["in-queue", "blocked", "reviewing", "reported", "closed"],
				"ready": "in-queue",
				"blocked": "blocked",
				"closed": "closed",
				"finished": ["reported", "closed"],
				"transitions": [
					{"from": "in-queue", "to": "reviewing"},
					{"from": "reviewing", "to": "in-queue"},
					{"from": "in-queue", "to": "reported"},
					{"from": "in-queue", "to": "closed"},
					{"from": "in-queue", "to": "blocked"},
					{"from": "blocked", "to": "in-queue"},
					{"from": "blocked", "to": "closed"},
					{"from": "closed", "to": "in-queue"}
				]` + decisionMoves + `
			}
		},
		"default_kind": "bug",
		"prerequisites": [],
		"completes": "hook",
		"retention": "keep",
		"brief_template": "brief.md",
		"hooks": {"argv": ["true"], "names": ["complete-item"]}
	}`)
}

func storedLifecycleReceipt(t *testing.T, s *store.Store, id string) (state, reason, by string) {
	t.Helper()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		env, err := item.ReadStored(r, id, t.TempDir())
		if err != nil {
			return err
		}
		var got struct {
			State           string `json:"state"`
			LifecycleReason string `json:"lifecycle_reason"`
			LifecycleBy     string `json:"lifecycle_by"`
		}
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			return err
		}
		state, reason, by = got.State, got.LifecycleReason, got.LifecycleBy
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return state, reason, by
}

func TestDecisionMoveStoresReceiptOnUnfinishedState(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(scratch(t), "decision-moves.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := definition.Set(ctx, s, decisionCharterJSON(`,
				"decision_moves": [{"from": "in-queue", "to": "reviewing"}, {"from": "reviewing", "to": "in-queue"}]`)); err != nil {
		t.Fatal(err)
	}
	env := kindItemEnvelope(t, "b-1", now, map[string]any{
		"item_id": "b-1", "title": "Crash", "kind": "bug", "state": "in-queue",
		"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
	})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, env)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, "b-1", "reviewing", now, item.MoveReceipt{Reason: "needs owner review", By: "owner"})
		return err
	}); err != nil {
		t.Fatalf("decision move to reviewing: %v", err)
	}
	if state, reason, by := storedLifecycleReceipt(t, s, "b-1"); state != "reviewing" || reason != "needs owner review" || by != "owner" {
		t.Fatalf("after decision move: state=%q reason=%q by=%q", state, reason, by)
	}

	// The declared reverse move stores its receipt too.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, "b-1", "in-queue", now, item.MoveReceipt{Reason: "approved", By: "owner"})
		return err
	}); err != nil {
		t.Fatalf("decision move back to in-queue: %v", err)
	}
	if state, reason, by := storedLifecycleReceipt(t, s, "b-1"); state != "in-queue" || reason != "approved" || by != "owner" {
		t.Fatalf("after reverse decision move: state=%q reason=%q by=%q", state, reason, by)
	}
}

func TestUndeclaredUnfinishedMoveRefusesReceipt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(scratch(t), "undeclared-receipt.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := definition.Set(ctx, s, decisionCharterJSON(`,
				"decision_moves": [{"from": "in-queue", "to": "reviewing"}]`)); err != nil {
		t.Fatal(err)
	}
	env := kindItemEnvelope(t, "b-2", now, map[string]any{
		"item_id": "b-2", "title": "Crash", "kind": "bug", "state": "reviewing",
		"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
	})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, env)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// reviewing -> in-queue is listed but not declared as a decision move: --reason is refused.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, "b-2", "in-queue", now, item.MoveReceipt{Reason: "approved", By: "owner"})
		return err
	})
	if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "flag-not-stored" {
		t.Fatalf("undeclared unfinished move = %v, want flag-not-stored", err)
	}
	if state, reason, _ := storedLifecycleReceipt(t, s, "b-2"); state != "reviewing" || reason != "" {
		t.Fatalf("refused move wrote state=%q reason=%q", state, reason)
	}
}

func TestDecisionMoveDeclarationMustBeListedUnfinishedTransition(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(scratch(t), "decision-declaration.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for name, decl := range map[string]string{
		"unlisted":      `, "decision_moves": [{"from": "reviewing", "to": "blocked"}]`,
		"finished-to":   `, "decision_moves": [{"from": "in-queue", "to": "reported"}]`,
		"finished-from": `, "decision_moves": [{"from": "closed", "to": "in-queue"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := definition.Set(ctx, s, decisionCharterJSON(decl)); err == nil {
				t.Fatalf("definition with decision_moves %s was accepted", decl)
			}
		})
	}
}
