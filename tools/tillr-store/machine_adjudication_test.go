package main_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	runpkg "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

type adjudicationPayload struct {
	Action         string `json:"action"`
	Store          string `json:"store"`
	SnapshotDigest string `json:"snapshot_digest"`
	UnmappedCount  int    `json:"unmapped_count"`
	Applied        bool   `json:"applied"`
	RefusalReason  string `json:"refusal_reason"`
	Machines       []struct {
		Machine         string `json:"machine"`
		Table           string `json:"table"`
		TablePresent    bool   `json:"table_present"`
		Activated       bool   `json:"activated"`
		TriggersPresent int    `json:"triggers_present"`
		RowCount        int    `json:"row_count"`
		UnmappedCount   int    `json:"unmapped_count"`
		Rows            []struct {
			RowID       string            `json:"row_id"`
			Mapped      bool              `json:"mapped"`
			MappedState string            `json:"mapped_state"`
			Generation  int64             `json:"generation"`
			Tuple       map[string]string `json:"tuple"`
			Evidence    string            `json:"evidence"`
			Source      string            `json:"source"`
		} `json:"rows"`
	} `json:"machines"`
}

func runAdjudicate(t *testing.T, args ...string) (int, adjudicationPayload, string) {
	t.Helper()
	cmd := exec.Command(storeBin.Path(t), append([]string{"adjudicate"}, args...)...)
	out, err := cmd.Output()
	code := 0
	var stderr string
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("exec adjudicate %v: %v", args, err)
		}
		code = exitErr.ExitCode()
		stderr = string(exitErr.Stderr)
	}
	var env struct {
		Kind    string              `json:"kind"`
		Payload adjudicationPayload `json:"payload"`
	}
	if len(out) > 0 {
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("decode adjudicate output (%s): %v", string(out), err)
		}
	}
	return code, env.Payload, stderr
}

func TestMachineActivationFreshStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh.db")
	if code, out := run(t, "init", "--store", path); code != 0 {
		t.Fatalf("init exited %d: %s", code, out)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var actCount int
	if err := db.QueryRow(`SELECT count(*) FROM machine_activations`).Scan(&actCount); err != nil {
		t.Fatal(err)
	}
	if actCount != 8 {
		t.Fatalf("machine_activations count = %d, want 8", actCount)
	}
	var trigCount int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name LIKE '%_sm_%'`).Scan(&trigCount); err != nil {
		t.Fatal(err)
	}
	if trigCount != 24 {
		t.Fatalf("state-machine triggers count = %d, want 24 (8 machines * 3)", trigCount)
	}
}

func TestMachineAdjudicationDryRunAndApply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	if code, out := run(t, "init", "--store", path); code != 0 {
		t.Fatalf("init exited %d: %s", code, out)
	}

	// Simulate a pre-activation store by dropping state-machine triggers and
	// clearing machine_activations, then seeding rows across all 8 machine tables
	// plus historical landings, candidates, and landing_attempts rows.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE '%_sm_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var triggers []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, name)
	}
	rows.Close()
	for _, name := range triggers {
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`DELETE FROM machine_activations`); err != nil {
		t.Fatal(err)
	}

	seedStmts := []string{
		`INSERT INTO items (item_id, title, state, updated_at, generation) VALUES ('it-ok', 'OK', 'in-queue', 1, 0)`,
		`INSERT INTO items (item_id, title, state, updated_at, generation) VALUES ('it-legacy', 'Legacy', 'legacy-limbo', 1, 0)`,
		`INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, created_at, updated_at) VALUES ('h-1', 'it-ok', 'active', 1, 'dependency', 'owner', 1, 1)`,
		`INSERT INTO runs (run_id, item_id, lane_id, backend, state, machine_state, generation, lease_epoch, started_at, finished_at, artifact_refs) VALUES ('r-1', 'it-ok', 'ln-1', 'pi', 'running', 'running', 1, 1, 1, 0, '[]')`,
		`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch) VALUES ('ln-1', 'leased', 'leased', 1)`,
		`INSERT INTO candidate_records (candidate_id, item_id, run_id, base_sha, head_sha, tree_sha, kind, state, generation, created_at, updated_at) VALUES ('c-1', 'it-ok', 'r-1', 'base', 'head', 'tree', 'final', 'captured', 0, 1, 1)`,
		`INSERT INTO landing_claims (run_id, item_id, base_ref, head_sha, commit_sha, trunk_before, claimed_at, kind, state, generation) VALUES ('r-1', 'it-ok', 'main', 'head', 'commit', 'before', 1, 'final', 'prepared', 0)`,
		`INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('sha-1', 1, 'unproved', 1)`,
		`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('pi', 'rate', 0.9, 'closed', 999999, 'r-1', 'closed', 1)`,
		// Pre-activation historical receipts that must remain readable.
		`INSERT INTO candidates (candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at) VALUES ('hist-c1', 'it-ok', 'main', 'base', 'head', 'tree', 'landed', 1)`,
		`INSERT INTO landing_attempts (attempt_id, candidate_id, verdict_id, event_seq, result, trunk_before, trunk_after) VALUES ('hist-a1', 'hist-c1', 'v-1', 1, 'landed', 'b0', 'a0')`,
		`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, kind) VALUES ('hist-l1', 'it-ok', 'hist-r1', 'v-1', 'landed', 'base', 'head', 'b0', 'a0', 'final')`,
	}
	for _, stmt := range seedStmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %s: %v", stmt, err)
		}
	}
	db.Close()

	// 1. dry-run reports mapped rows and the one unmapped row with evidence.
	code, dry1, stderr := runAdjudicate(t, "dry-run", "--store", path)
	if code != 0 {
		t.Fatalf("dry-run exited %d: %s", code, stderr)
	}
	if dry1.Action != "dry-run" || dry1.UnmappedCount != 1 || dry1.SnapshotDigest == "" {
		t.Fatalf("unexpected dry-run payload: %+v", dry1)
	}
	if len(dry1.Machines) != 8 {
		t.Fatalf("dry-run machines = %d, want 8", len(dry1.Machines))
	}

	// 2. apply without adjudicating the unmapped row refuses (OQ-TSM4 Option A).
	code, refUnmapped, _ := runAdjudicate(t, "apply", "--store", path, "--snapshot", dry1.SnapshotDigest)
	if code != 1 || refUnmapped.Applied || !strings.Contains(refUnmapped.RefusalReason, "unmapped") {
		t.Fatalf("expected unmapped refusal, got code=%d payload=%+v", code, refUnmapped)
	}

	// 3. Mutate a row and verify apply refuses with stale snapshot digest.
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'it-ok'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	code, refSnap, _ := runAdjudicate(t, "apply", "--store", path, "--snapshot", dry1.SnapshotDigest)
	if code != 1 || refSnap.Applied || !strings.Contains(refSnap.RefusalReason, "snapshot changed") {
		t.Fatalf("expected snapshot-changed refusal, got code=%d payload=%+v", code, refSnap)
	}

	// 4. Re-run dry-run, supply adjudication for it-legacy, and apply.
	code, dry2, stderr := runAdjudicate(t, "dry-run", "--store", path)
	if code != 0 {
		t.Fatalf("second dry-run exited %d: %s", code, stderr)
	}
	adjFile := filepath.Join(t.TempDir(), "adjudications.json")
	adjData, _ := json.Marshal(map[string]any{
		"item": map[string]any{
			"it-legacy": map[string]string{
				"mapped_state": "in-queue",
				"evidence":     "operator adjudicated legacy-limbo to in-queue",
			},
		},
	})
	if err := os.WriteFile(adjFile, adjData, 0o600); err != nil {
		t.Fatal(err)
	}
	code, applied, stderr := runAdjudicate(t, "apply", "--store", path, "--snapshot", dry2.SnapshotDigest, "--adjudications", adjFile)
	if code != 0 || !applied.Applied || applied.UnmappedCount != 0 {
		t.Fatalf("apply failed: code=%d stderr=%s payload=%+v", code, stderr, applied)
	}

	// 5. Replay apply is idempotent.
	code, replayed, stderr := runAdjudicate(t, "apply", "--store", path)
	if code != 0 || !replayed.Applied {
		t.Fatalf("replay apply failed: code=%d stderr=%s payload=%+v", code, stderr, replayed)
	}

	// 6. Verify triggers, adjudications, and readable historical tables.
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var trigCount, adjCount, histCand, histAtt, histLand int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name LIKE '%_sm_%'`).Scan(&trigCount); err != nil {
		t.Fatal(err)
	}
	if trigCount != 24 {
		t.Fatalf("triggers after apply = %d, want 24", trigCount)
	}
	if err := db.QueryRow(`SELECT count(*) FROM machine_adjudications`).Scan(&adjCount); err != nil {
		t.Fatal(err)
	}
	if adjCount != 9 {
		t.Fatalf("machine_adjudications count = %d, want 9", adjCount)
	}
	if err := db.QueryRow(`SELECT count(*) FROM candidates`).Scan(&histCand); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM landing_attempts`).Scan(&histAtt); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM landings`).Scan(&histLand); err != nil {
		t.Fatal(err)
	}
	if histCand != 1 || histAtt != 1 || histLand != 1 {
		t.Fatalf("historical counts = (%d, %d, %d), want (1, 1, 1)", histCand, histAtt, histLand)
	}
}

func registeredDecl(t *testing.T, name string, edges []statemachine.Edge) statemachine.Declaration {
	t.Helper()
	for _, m := range store.RegisteredMachines() {
		if m.Name == name {
			return statemachine.Declaration{
				Table:            m.Table,
				IDColumn:         m.IDColumn,
				StateColumn:      m.StateColumn,
				GenerationColumn: m.GenerationColumn,
				States:           m.States,
				Initial:          m.Initial,
				Terminal:         m.Terminal,
				Reclaimable:      m.Reclaimable,
				Edges:            edges,
			}
		}
	}
	t.Fatalf("machine %q not registered", name)
	return statemachine.Declaration{}
}

func TestMachineActivationReplayRollbackAndRaiseAbort(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "activated.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	type machineCase struct {
		name           string
		decl           statemachine.Declaration
		insertSQL      string
		badInsertSQL   string
		rowID          string
		fromState      string
		validTo        string
		undeclaredTo   string
		initialGen     int64
		reclaimableRow string
	}

	cases := []machineCase{
		{
			name:         "item",
			decl:         item.DeclaredItemMachine(d),
			insertSQL:    `INSERT INTO items (item_id, title, state, updated_at, generation) VALUES ('it-1', 'T', 'in-queue', 1, 0)`,
			badInsertSQL: `INSERT INTO items (item_id, title, state, updated_at, generation) VALUES ('it-bad', 'T', 'landed', 1, 0)`,
			rowID:        "it-1",
			fromState:    "in-queue",
			validTo:      "resolved-elsewhere",
			undeclaredTo: "blocked",
			initialGen:   0,
		},
		{
			name:         "hold",
			decl:         item.DeclaredHoldMachine(),
			insertSQL:    `INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, created_at, updated_at) VALUES ('h-1', 'it-1', 'active', 1, 'dependency', 'owner', 1, 1)`,
			badInsertSQL: `INSERT INTO holds (hold_id, item_id, state, generation, cause, authorized_mover, created_at, updated_at) VALUES ('h-bad', 'it-1', 'cleared', 1, 'dependency', 'owner', 1, 1)`,
			rowID:        "h-1",
			fromState:    "active",
			validTo:      "cleared",
			undeclaredTo: "active",
			initialGen:   1,
		},
		{
			name:         "run",
			decl:         runpkg.DeclaredRunMachine(),
			insertSQL:    `INSERT INTO runs (run_id, item_id, lane_id, backend, state, machine_state, generation, lease_epoch, started_at, finished_at, artifact_refs) VALUES ('r-1', 'it-1', 'ln-1', 'pi', 'running', 'staged', 0, 1, 1, 0, '[]')`,
			badInsertSQL: `INSERT INTO runs (run_id, item_id, lane_id, backend, state, machine_state, generation, lease_epoch, started_at, finished_at, artifact_refs) VALUES ('r-bad', 'it-1', 'ln-1', 'pi', 'exited', 'succeeded', 0, 1, 1, 0, '[]')`,
			rowID:        "r-1",
			fromState:    "staged",
			validTo:      "running",
			undeclaredTo: "staged",
			initialGen:   0,
		},
		{
			name:           "lane",
			decl:           runpkg.DeclaredLaneMachine(),
			insertSQL:      `INSERT INTO lanes (lane_id, state, retention_state, lease_epoch) VALUES ('ln-1', 'idle', 'free', 0)`,
			badInsertSQL:   `INSERT INTO lanes (lane_id, state, retention_state, lease_epoch) VALUES ('ln-bad', 'idle', 'preserved', 0)`,
			rowID:          "ln-1",
			fromState:      "free",
			validTo:        "leased",
			undeclaredTo:   "reclaiming",
			initialGen:     0,
			reclaimableRow: `INSERT INTO lanes (lane_id, state, retention_state, lease_epoch) VALUES ('ln-reclaim', 'idle', 'free', 0)`,
		},
		{
			name:         "candidate",
			decl:         land.DeclaredCandidateMachine(),
			insertSQL:    `INSERT INTO candidate_records (candidate_id, item_id, run_id, base_sha, head_sha, tree_sha, kind, state, generation, created_at, updated_at) VALUES ('c-1', 'it-1', 'r-1', 'b', 'h', 't', 'final', 'captured', 0, 1, 1)`,
			badInsertSQL: `INSERT INTO candidate_records (candidate_id, item_id, run_id, base_sha, head_sha, tree_sha, kind, state, generation, created_at, updated_at) VALUES ('c-bad', 'it-1', 'r-1', 'b2', 'h2', 't2', 'final', 'published', 0, 1, 1)`,
			rowID:        "c-1",
			fromState:    "captured",
			validTo:      "checking",
			undeclaredTo: "published",
			initialGen:   0,
		},
		{
			name:         "landing",
			decl:         land.DeclaredLandingMachine(),
			insertSQL:    `INSERT INTO landing_claims (run_id, item_id, base_ref, head_sha, commit_sha, trunk_before, claimed_at, kind, state, generation) VALUES ('r-1', 'it-1', 'main', 'h', 'c', 'b', 1, 'final', 'prepared', 0)`,
			badInsertSQL: `INSERT INTO landing_claims (run_id, item_id, base_ref, head_sha, commit_sha, trunk_before, claimed_at, kind, state, generation) VALUES ('r-bad', 'it-1', 'main', 'h', 'c', 'b', 1, 'final', 'recorded', 0)`,
			rowID:        "r-1",
			fromState:    "prepared",
			validTo:      "publishing",
			undeclaredTo: "prepared",
			initialGen:   0,
		},
		{
			name:         "trunk_proof",
			decl:         registeredDecl(t, "trunk_proof", []statemachine.Edge{{From: "unproved", To: "proving"}}),
			insertSQL:    `INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('sha-1', 1, 'unproved', 1)`,
			badInsertSQL: `INSERT INTO trunk_proofs (trunk_sha, proof_epoch, state, updated_at) VALUES ('sha-bad', 1, 'proved', 1)`,
			rowID:        "sha-1",
			fromState:    "unproved",
			validTo:      "proving",
			undeclaredTo: "unproved",
			initialGen:   1,
		},
		{
			name:         "backend_closure",
			decl:         registeredDecl(t, "backend_closure", []statemachine.Edge{{From: "open", To: "closed"}}),
			insertSQL:    `INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('pi', 'rate', 0.9, 'open', 999999, 'r-1', 'open', 1)`,
			badInsertSQL: `INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('bad', 'rate', 0.9, 'closed', 999999, 'r-1', 'bogus', 1)`,
			rowID:        "pi",
			fromState:    "open",
			validTo:      "closed",
			undeclaredTo: "bogus",
			initialGen:   1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := func(q string, args ...any) error {
				return s.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(q, args...)
					return err
				})
			}

			// Raw SQL non-initial INSERT is aborted.
			if err := exec(tc.badInsertSQL); err == nil {
				t.Fatalf("%s: non-initial insert was not aborted", tc.name)
			}

			// Valid initial INSERT succeeds.
			if err := exec(tc.insertSQL); err != nil {
				t.Fatalf("%s: valid insert failed: %v", tc.name, err)
			}

			// Go Transition on valid edge succeeds and increments generation.
			if err := statemachine.Transition(ctx, s, tc.decl, statemachine.Request{
				ID: tc.rowID, From: tc.fromState, To: tc.validTo, ExpectedGen: tc.initialGen, At: now,
			}); err != nil {
				t.Fatalf("%s: valid Transition failed: %v", tc.name, err)
			}

			// Raw SQL undeclared UPDATE is aborted (after moving to validTo, undeclaredTo != validTo).
			if tc.undeclaredTo != tc.validTo {
				q := "UPDATE " + tc.decl.Table + " SET " + tc.decl.StateColumn + " = ? WHERE " + tc.decl.IDColumn + " = ?"
				if err := exec(q, tc.undeclaredTo, tc.rowID); err == nil {
					t.Fatalf("%s: undeclared SQL update %s -> %s was not aborted", tc.name, tc.validTo, tc.undeclaredTo)
				}
			}

			// Replay with stale generation is refused and rolls back cleanly.
			err := statemachine.Transition(ctx, s, tc.decl, statemachine.Request{
				ID: tc.rowID, From: tc.validTo, To: tc.fromState, ExpectedGen: tc.initialGen, At: now,
			})
			var refErr *statemachine.RefusalError
			if !errors.As(err, &refErr) {
				t.Fatalf("%s: stale generation replay = %v, want *statemachine.RefusalError", tc.name, err)
			}

			// Raw SQL DELETE on non-reclaimable state is aborted.
			delQ := "DELETE FROM " + tc.decl.Table + " WHERE " + tc.decl.IDColumn + " = ?"
			if err := exec(delQ, tc.rowID); err == nil {
				t.Fatalf("%s: delete on non-reclaimable state %s was not aborted", tc.name, tc.validTo)
			}

			if tc.reclaimableRow != "" {
				if err := exec(tc.reclaimableRow); err != nil {
					t.Fatalf("%s: reclaimable insert failed: %v", tc.name, err)
				}
				if err := exec("DELETE FROM "+tc.decl.Table+" WHERE "+tc.decl.IDColumn+" = ?", "ln-reclaim"); err != nil {
					t.Fatalf("%s: delete on reclaimable state failed: %v", tc.name, err)
				}
			}
		})
	}
}
