package item_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func twoKindCharterJSON(defaultKind string) []byte {
	dk := ""
	if defaultKind != "" {
		dk = fmt.Sprintf(`"default_kind": %q,`, defaultKind)
	}
	return []byte(fmt.Sprintf(`{
		"definition": "product-qa",
		"version": 1,
		%s
		"kinds": {
			"finding": {
				"states": ["in-queue", "blocked", "confirmed", "closed"],
				"ready": "in-queue",
				"blocked": "blocked",
				"closed": "closed",
				"finished": ["confirmed", "closed"],
				"transitions": [
					{"from": "in-queue", "to": "blocked"},
					{"from": "in-queue", "to": "confirmed"},
					{"from": "in-queue", "to": "closed"},
					{"from": "blocked", "to": "in-queue"},
					{"from": "blocked", "to": "closed"},
					{"from": "closed", "to": "in-queue"}
				]
			},
			"bug": {
				"states": ["in-queue", "blocked", "reported", "closed"],
				"ready": "in-queue",
				"blocked": "blocked",
				"closed": "closed",
				"finished": ["reported", "closed"],
				"transitions": [
					{"from": "in-queue", "to": "blocked"},
					{"from": "in-queue", "to": "reported"},
					{"from": "in-queue", "to": "closed"},
					{"from": "blocked", "to": "in-queue"},
					{"from": "blocked", "to": "closed"},
					{"from": "closed", "to": "in-queue"}
				]
			}
		},
		"prerequisites": [],
		"completes": "hook",
		"retention": "keep",
		"brief_template": "brief.md",
		"hooks": {"argv": ["true"], "names": ["complete-item"]}
	}`, dk))
}

func kindItemEnvelope(t *testing.T, id string, at time.Time, payload map[string]any) record.Envelope {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "rec-" + id,
		Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
		CreatedAt:     at,
		Payload:       raw,
	}
}

func TestKindSchemaVersionAndApplyValidation(t *testing.T) {
	if store.SchemaVersion != 10 {
		t.Fatalf("store.SchemaVersion = %d, want 10", store.SchemaVersion)
	}
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	t.Run("single-kind-rejects-kind", func(t *testing.T) {
		s, err := store.Open(ctx, filepath.Join(scratch(t), "single.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if col := columnDeclaration(t, s, "items", "kind"); col != "TEXT|notnull|''" {
			t.Fatalf("items.kind = %q, want TEXT|notnull|''", col)
		}
		env := kindItemEnvelope(t, "k-1", now, map[string]any{
			"item_id": "k-1", "title": "Typed", "kind": "finding", "state": "in-queue",
			"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
		})
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, env)
			return err
		})
		if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "kind-not-declared" {
			t.Fatalf("apply with kind on single-kind store = %v, want kind-not-declared", err)
		}
	})

	t.Run("two-kind-validation-immutability-and-upgrade", func(t *testing.T) {
		s, err := store.Open(ctx, filepath.Join(scratch(t), "two.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		// Seed an untyped legacy row (kind == "") before setting the two-kind charter.
		legacyEnv := kindItemEnvelope(t, "legacy-1", now, map[string]any{
			"item_id": "legacy-1", "title": "Legacy", "state": "in-queue",
			"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
		})
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, legacyEnv)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		// Set two-kind charter with default_kind = "finding" so legacy-1 is valid.
		if _, err := definition.Set(ctx, s, twoKindCharterJSON("finding")); err != nil {
			t.Fatal(err)
		}
		// Upgrade untyped legacy-1 to explicit "finding" (allowed).
		upgradeEnv := kindItemEnvelope(t, "legacy-1", now, map[string]any{
			"item_id": "legacy-1", "title": "Legacy", "kind": "finding", "state": "in-queue",
			"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
		})
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, upgradeEnv)
			return err
		}); err != nil {
			t.Fatalf("upgrading untyped row failed: %v", err)
		}

		// Mutating non-empty kind is refused with kind-immutable.
		mutateEnv := kindItemEnvelope(t, "legacy-1", now, map[string]any{
			"item_id": "legacy-1", "title": "Legacy", "kind": "bug", "state": "in-queue",
			"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
		})
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, mutateEnv)
			return err
		})
		if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "kind-immutable" {
			t.Fatalf("mutating kind = %v, want kind-immutable", err)
		}

		// Switch to no default_kind and check kind-required + kind-unknown.
		if _, err := definition.Set(ctx, s, twoKindCharterJSON("")); err != nil {
			t.Fatal(err)
		}
		missingKindEnv := kindItemEnvelope(t, "f-new", now, map[string]any{
			"item_id": "f-new", "title": "No kind", "state": "in-queue",
			"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
		})
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, missingKindEnv)
			return err
		})
		if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "kind-required" {
			t.Fatalf("missing kind = %v, want kind-required", err)
		}

		unknownKindEnv := kindItemEnvelope(t, "f-new", now, map[string]any{
			"item_id": "f-new", "title": "Unknown kind", "kind": "epic", "state": "in-queue",
			"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
		})
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Apply(ctx, tx, unknownKindEnv)
			return err
		})
		if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "kind-unknown" {
			t.Fatalf("unknown kind = %v, want kind-unknown", err)
		}
	})
}

func TestTwoKindLifecycleEdgesAndQueries(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(scratch(t), "two-kind-ops.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := definition.Set(ctx, s, twoKindCharterJSON("")); err != nil {
		t.Fatal(err)
	}

	// Create a finding and a bug blocked by that finding.
	findingEnv := kindItemEnvelope(t, "f-1", now, map[string]any{
		"item_id": "f-1", "title": "Crash on empty input", "kind": "finding", "state": "in-queue",
		"criteria": []any{}, "blocked_by": []any{}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
	})
	bugEnv := kindItemEnvelope(t, "b-1", now, map[string]any{
		"item_id": "b-1", "title": "Fix crash", "kind": "bug", "state": "in-queue",
		"criteria": []any{}, "blocked_by": []string{"f-1"}, "allowed_paths": []any{}, "rank": "", "workflow": "", "judge_mode": "",
	})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.Apply(ctx, tx, findingEnv); err != nil {
			return err
		}
		_, err := item.Apply(ctx, tx, bugEnv)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// finding cannot enter bug-only state "reported".
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, "f-1", "reported", now, item.MoveReceipt{Reason: "done", By: "owner"})
		return err
	})
	if item.ExitCode(err) != record.ExitUsage {
		t.Fatalf("finding -> reported exit code = %d (%v), want Usage (%d)", item.ExitCode(err), err, record.ExitUsage)
	}

	// bug cannot enter finding-only state "confirmed".
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, "b-1", "confirmed", now, item.MoveReceipt{Reason: "done", By: "owner"})
		return err
	})
	if item.ExitCode(err) != record.ExitUsage {
		t.Fatalf("bug -> confirmed exit code = %d (%v), want Usage (%d)", item.ExitCode(err), err, record.ExitUsage)
	}

	// Closing f-1 while b-1 is open refuses with close-has-open-dependents.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "f-1", "duplicate", "owner", now)
		return err
	})
	if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "close-has-open-dependents" {
		t.Fatalf("close finding with open bug dependent = %v, want close-has-open-dependents", err)
	}

	// Move f-1 to blocked -> in-queue, then move b-1 to reported with resolves-via item:f-1.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.SetStateWithReceipt(ctx, tx, "f-1", "blocked", now, item.MoveReceipt{Reason: "wait", Flags: []string{"waiter"}}, item.WaitingOn{Waiter: "owner", Reason: "wait"}); err != nil {
			return err
		}
		if _, err := item.SetStateWithReceipt(ctx, tx, "f-1", "in-queue", now, item.MoveReceipt{Reason: "unblocked", By: "owner"}); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, "b-1", "reported", now, item.MoveReceipt{
			Reason:      "filed from finding",
			By:          "owner",
			ResolvesVia: "item:f-1",
		})
		return err
	}); err != nil {
		t.Fatalf("valid two-kind transitions failed: %v", err)
	}

	// Now f-1 can be closed and reopened.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.Close(ctx, tx, "f-1", "duplicate", "owner", now); err != nil {
			return err
		}
		_, err := item.Reopen(ctx, tx, "f-1", "recheck", "owner", now)
		return err
	}); err != nil {
		t.Fatalf("close + reopen finding failed: %v", err)
	}

	// Verify Show and ListForKinds + DeclaredItemMachineFor.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		env, err := item.ReadStored(r, "b-1", t.TempDir())
		if err != nil {
			return err
		}
		var got map[string]any
		if err := json.Unmarshal(env.Payload, &got); err != nil {
			return err
		}
		if got["kind"] != "bug" {
			t.Fatalf("show kind = %v, want bug", got["kind"])
		}
		bugs, err := item.ListSummariesForKinds(r, nil, []string{"bug"})
		if err != nil {
			return err
		}
		if len(bugs) != 1 || bugs[0].ItemID != "b-1" || bugs[0].Kind != "bug" {
			t.Fatalf("ListSummariesForKinds(bug) = %+v", bugs)
		}
		findings, err := item.ListSummariesForKinds(r, nil, []string{"finding"})
		if err != nil {
			return err
		}
		if len(findings) != 1 || findings[0].ItemID != "f-1" || findings[0].Kind != "finding" {
			t.Fatalf("ListSummariesForKinds(finding) = %+v", findings)
		}
		rec, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		lc, ok := rec.Parsed.LifecycleFor("finding")
		if !ok {
			t.Fatal("LifecycleFor(finding) = false")
		}
		m := item.DeclaredItemMachineFor(lc)
		if len(m.Terminal) != 2 {
			t.Fatalf("DeclaredItemMachineFor(finding).Terminal = %v", m.Terminal)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
