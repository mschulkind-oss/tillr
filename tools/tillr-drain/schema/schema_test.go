package schema_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDrainStoreSQLiteDDLParityAndTriggers(t *testing.T) {
	if trunkproof.DeclaredTrunkProofMachine().Table != schema.DeclaredTrunkProofMachine().Table ||
		len(trunkproof.DeclaredTrunkProofMachine().Edges) != len(schema.DeclaredTrunkProofMachine().Edges) {
		t.Fatal("trunkproof.DeclaredTrunkProofMachine diverged from schema.DeclaredTrunkProofMachine")
	}
	if policy.DeclaredBackendClosureMachine().Table != schema.DeclaredBackendClosureMachine().Table ||
		len(policy.DeclaredBackendClosureMachine().Edges) != len(schema.DeclaredBackendClosureMachine().Edges) {
		t.Fatal("policy.DeclaredBackendClosureMachine diverged from schema.DeclaredBackendClosureMachine")
	}

	for _, tc := range []struct {
		sqlFile string
		decl    statemachine.Declaration
	}{
		{"trunk-proof-store.sql", schema.DeclaredTrunkProofMachine()},
		{"backend-closure-store.sql", schema.DeclaredBackendClosureMachine()},
	} {
		ddl, err := statemachine.CompileSQLiteDDL(tc.decl)
		if err != nil {
			t.Fatalf("%s CompileSQLiteDDL: %v", tc.sqlFile, err)
		}
		sqlBytes, err := os.ReadFile(tc.sqlFile)
		if err != nil {
			t.Fatalf("reading %s: %v", tc.sqlFile, err)
		}
		sqlText := string(sqlBytes)
		if !strings.Contains(sqlText, ddl.StateColumn) {
			t.Errorf("%s missing state column %q", tc.sqlFile, ddl.StateColumn)
		}
		for _, trig := range ddl.Triggers {
			if !strings.Contains(sqlText, trig) {
				t.Errorf("%s missing trigger:\n%s", tc.sqlFile, trig)
			}
		}
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "drain.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string, args ...any) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err })
	}
	// trunk_proofs: non-initial insert aborts, valid transition succeeds, delete aborts.
	if err := exec(`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('sha1', 1, 'proved', 1)`); err == nil {
		t.Fatal("expected BEFORE INSERT trigger to reject non-initial trunk_proofs state")
	}
	if err := exec(`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('sha1', 1, 'unproved', 1)`); err != nil {
		t.Fatalf("trunk_proofs insert failed: %v", err)
	}
	if err := exec(`DELETE FROM trunk_proofs WHERE trunk_sha = 'sha1'`); err == nil {
		t.Fatal("expected BEFORE DELETE trigger to reject trunk_proofs delete")
	}
	// backend_windows: invalid closure_state aborts, delete aborts.
	if err := exec(`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('b1', 'rpm', 1.0, 'rejected', 100, 'r1', 'bogus', 1)`); err == nil {
		t.Fatal("expected CHECK/trigger to reject bogus closure_state")
	}
	if err := exec(`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('b1', 'rpm', 1.0, 'rejected', 100, 'r1', 'closed', 1)`); err != nil {
		t.Fatalf("backend_windows insert failed: %v", err)
	}
	if err := exec(`DELETE FROM backend_windows WHERE backend = 'b1'`); err == nil {
		t.Fatal("expected BEFORE DELETE trigger to reject backend_windows delete")
	}
}
