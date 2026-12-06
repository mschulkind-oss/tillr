package storelog

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestJudgmentSeenDualMatchesLegacyAndDrainKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	insertRaw := func(tx *store.Tx, kind, runID string) {
		t.Helper()
		if _, err := tx.Exec(
			`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES (?, 'run', ?, '{}', 1)`,
			kind, runID,
		); err != nil {
			t.Fatalf("insert %s for %s: %v", kind, runID, err)
		}
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		// Pre-regate rows for run-epoch should be excluded after drain.candidate-regate.
		insertRaw(tx, GatePlanKind, "run-epoch")
		insertRaw(tx, LegacyGateVerdictKind, "run-epoch")
		insertRaw(tx, CandidateRegateKind, "run-epoch")

		// Post-regate rows: one legacy plan, one drain verdict.
		insertRaw(tx, GatePlanKind, "run-epoch")
		insertRaw(tx, LegacyGateVerdictKind, "run-epoch")

		// Separate runs with only legacy or only drain kinds.
		insertRaw(tx, GatePlanKind, "run-legacy")
		insertRaw(tx, GateVerdictKind, "run-legacy")
		insertRaw(tx, LegacyGatePlanKind, "run-drain")
		insertRaw(tx, LegacyGateVerdictKind, "run-drain")

		for _, tc := range []struct {
			name  string
			runID string
			kind  string
			want  int
		}{
			{"legacy-plan-via-gate-plan", "run-legacy", GatePlanKind, 1},
			{"legacy-plan-via-drain-gate-plan", "run-legacy", LegacyGatePlanKind, 1},
			{"legacy-verdict-via-gate-verdict", "run-legacy", GateVerdictKind, 1},
			{"legacy-verdict-via-drain-gate-verdict", "run-legacy", LegacyGateVerdictKind, 1},
			{"drain-plan-via-gate-plan", "run-drain", GatePlanKind, 1},
			{"drain-plan-via-drain-gate-plan", "run-drain", LegacyGatePlanKind, 1},
			{"drain-verdict-via-gate-verdict", "run-drain", GateVerdictKind, 1},
			{"drain-verdict-via-drain-gate-verdict", "run-drain", LegacyGateVerdictKind, 1},
			{"epoch-plan", "run-epoch", GatePlanKind, 1},
			{"epoch-verdict", "run-epoch", GateVerdictKind, 1},
			{"unseen-plan", "run-none", GatePlanKind, 0},
			{"unseen-verdict", "run-none", LegacyGateVerdictKind, 0},
		} {
			got, err := JudgmentSeen(tx, tc.kind, "run", tc.runID)
			if err != nil {
				t.Fatalf("%s: JudgmentSeen: %v", tc.name, err)
			}
			if got != tc.want {
				t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
}
