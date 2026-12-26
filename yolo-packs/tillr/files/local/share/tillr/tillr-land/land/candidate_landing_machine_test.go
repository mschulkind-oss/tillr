package land

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/schema"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.sqlite3"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCandidateMachineSchemaAndSupersession(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Unix(1700000000, 0).UTC()

	// Verify retired tables exist and remain empty (D4), and candidate_records exists.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tbl := range []string{"candidate_records", "candidates", "landing_attempts"} {
			var ok bool
			if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, tbl).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				t.Fatalf("missing table %s", tbl)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Capture final candidate v1 and early candidate e1 on the same item.
	c1, err := CaptureCandidate(ctx, s, CandidateRecord{
		ItemID:  "item-1",
		RunID:   "run-1",
		BaseSHA: "base-a",
		HeadSHA: "head-1",
		TreeSHA: "tree-1",
		Kind:    KindFinal,
	}, now)
	if err != nil {
		t.Fatalf("CaptureCandidate c1: %v", err)
	}
	if c1.State != CandidateStateCaptured || c1.Kind != KindFinal {
		t.Fatalf("c1 = %+v, want captured/final", c1)
	}

	e1, err := CaptureCandidate(ctx, s, CandidateRecord{
		ItemID:  "item-1",
		RunID:   "run-early",
		BaseSHA: "base-a",
		HeadSHA: "head-e1",
		TreeSHA: "tree-e1",
		Kind:    KindEarly,
	}, now)
	if err != nil {
		t.Fatalf("CaptureCandidate e1: %v", err)
	}
	if e1.State != CandidateStateCaptured || e1.Kind != KindEarly {
		t.Fatalf("e1 = %+v, want captured/early", e1)
	}

	// Capturing a newer final (base_sha, tree_sha) supersedes c1 but leaves e1 (different kind) alone.
	c2, err := CaptureCandidate(ctx, s, CandidateRecord{
		ItemID:  "item-1",
		RunID:   "run-2",
		BaseSHA: "base-a",
		HeadSHA: "head-2",
		TreeSHA: "tree-2",
		Kind:    KindFinal,
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("CaptureCandidate c2: %v", err)
	}
	if c2.State != CandidateStateCaptured {
		t.Fatalf("c2.State = %q, want captured", c2.State)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		gotC1, found, err := ReadCandidateByKey(r, "item-1", "base-a", "tree-1", KindFinal)
		if err != nil || !found {
			t.Fatalf("ReadCandidateByKey c1: found=%v err=%v", found, err)
		}
		if gotC1.State != CandidateStateSuperseded {
			t.Errorf("c1.State = %q, want superseded", gotC1.State)
		}
		gotE1, found, err := ReadCandidateByKey(r, "item-1", "base-a", "tree-e1", KindEarly)
		if err != nil || !found {
			t.Fatalf("ReadCandidateByKey e1: found=%v err=%v", found, err)
		}
		if gotE1.State != CandidateStateCaptured {
			t.Errorf("e1.State = %q, want captured (different kind must not be superseded)", gotE1.State)
		}
		var legacyCount int
		if err := r.QueryRow(`SELECT count(*) FROM candidates`).Scan(&legacyCount); err != nil {
			return err
		}
		if legacyCount != 0 {
			t.Errorf("retired candidates table has %d rows, want 0", legacyCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCandidateMachineEvidenceGuard(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Unix(1700000100, 0).UTC()

	// Final candidate without verify verdict refuses checking -> eligible and moves to awaiting-evidence.
	fin, err := CaptureCandidate(ctx, s, CandidateRecord{
		ItemID:  "item-2",
		RunID:   "run-2",
		BaseSHA: "base-2",
		HeadSHA: "head-2",
		TreeSHA: "tree-2",
		Kind:    KindFinal,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return BindGateVerdictTx(tx, fin.CandidateID, Verdict{
			VerdictID: "gv-2",
			BaseSHA:   "base-2",
			TreeSHA:   "tree-2",
			Result:    VerdictPass,
		}, now)
	}); err != nil {
		t.Fatalf("BindGateVerdictTx: %v", err)
	}

	got, err := EvaluateCandidate(ctx, s, fin.CandidateID, now.Add(time.Second))
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("EvaluateCandidate without verify verdict: err = %v, want *statemachine.RefusalError", err)
	}
	if got.State != CandidateStateAwaitingEvidence {
		t.Fatalf("State = %q, want awaiting-evidence", got.State)
	}

	// Mismatched (base_sha, tree_sha) verify verdict must be rejected.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return BindVerifyVerdictTx(tx, fin.CandidateID, "vv-stale", "base-2", "wrong-tree", now)
	}); err == nil {
		t.Fatal("BindVerifyVerdictTx accepted mismatched tree_sha")
	}

	// Binding matching revision-bound verify verdict lets awaiting-evidence -> eligible succeed.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return BindVerifyVerdictTx(tx, fin.CandidateID, "vv-2", "base-2", "tree-2", now.Add(2*time.Second))
	}); err != nil {
		t.Fatalf("BindVerifyVerdictTx: %v", err)
	}
	got, err = EvaluateCandidate(ctx, s, fin.CandidateID, now.Add(3*time.Second))
	if err != nil {
		t.Fatalf("EvaluateCandidate after verify verdict: %v", err)
	}
	if got.State != CandidateStateEligible {
		t.Fatalf("State = %q, want eligible", got.State)
	}

	// Early candidate becomes eligible with gate verdict alone (no verify verdict required).
	early, err := CaptureCandidate(ctx, s, CandidateRecord{
		ItemID:  "item-2",
		RunID:   "run-2-early",
		BaseSHA: "base-2",
		HeadSHA: "head-2-early",
		TreeSHA: "tree-2-early",
		Kind:    KindEarly,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return BindGateVerdictTx(tx, early.CandidateID, Verdict{
			VerdictID: "gv-2-early",
			BaseSHA:   "base-2",
			TreeSHA:   "tree-2-early",
			Result:    VerdictPass,
		}, now)
	}); err != nil {
		t.Fatal(err)
	}
	gotEarly, err := EvaluateCandidate(ctx, s, early.CandidateID, now.Add(time.Second))
	if err != nil {
		t.Fatalf("EvaluateCandidate early: %v", err)
	}
	if gotEarly.State != CandidateStateEligible {
		t.Fatalf("early State = %q, want eligible", gotEarly.State)
	}
}

func TestLandingMachineDeclaration(t *testing.T) {
	m := DeclaredLandingMachine()
	if err := m.Validate(); err != nil {
		t.Fatalf("DeclaredLandingMachine.Validate: %v", err)
	}
	if _, err := statemachine.Compile(m); err != nil {
		t.Fatalf("statemachine.Compile(DeclaredLandingMachine): %v", err)
	}
	cm := DeclaredCandidateMachine()
	if err := cm.Validate(); err != nil {
		t.Fatalf("DeclaredCandidateMachine.Validate: %v", err)
	}
	if _, err := statemachine.Compile(cm); err != nil {
		t.Fatalf("statemachine.Compile(DeclaredCandidateMachine): %v", err)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestStartupRecoveryKeepsMovedClaimWithoutCandidate(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-m", "init")
	trunk, err := OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	baseSHA, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-m", "landed-commit")
	landedSHA, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}

	s := openTestStore(t)
	now := time.Unix(1700000150, 0).UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return claimPrepareAndPublishTx(tx, LandingRequest{
			ItemID:  "item-missing-candidate",
			RunID:   "run-missing-candidate",
			BaseRef: "refs/heads/main",
			HeadSHA: landedSHA,
			Kind:    KindEarly,
			At:      now,
		}, landedSHA, baseSHA, KindEarly)
	}); err != nil {
		t.Fatalf("seeding publishing claim: %v", err)
	}

	report, err := RecoverPublishingClaims(ctx, s, trunk, now.Add(time.Minute))
	if err == nil {
		t.Fatal("RecoverPublishingClaims succeeded without matching candidate proof")
	}
	if report.Recorded != 0 || report.Abandoned != 0 {
		t.Errorf("RecoveryReport = %+v, want zero settlements", report)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var landings, claims int
		var state string
		if err := r.QueryRow(`SELECT count(*) FROM landings WHERE run_id = 'run-missing-candidate'`).Scan(&landings); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*), COALESCE(MAX(state), '') FROM landing_claims WHERE run_id = 'run-missing-candidate'`).Scan(&claims, &state); err != nil {
			return err
		}
		if landings != 0 {
			t.Errorf("successful receipts = %d, want 0", landings)
		}
		if claims != 1 || state != LandingStatePublishing {
			t.Errorf("recovery claim = (%d, %q), want (1, %q)", claims, state, LandingStatePublishing)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCrashAfterGitUpdateRecovery(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-m", "init")
	trunk, err := OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	baseSHA, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}

	// Create a second commit on main to simulate a landed commit whose SQLite receipt crashed.
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-m", "landed-commit")
	landedSHA, err := trunk.Head("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	landedTree, err := trunk.TreeOf(landedSHA)
	if err != nil {
		t.Fatal(err)
	}

	s := openTestStore(t)
	now := time.Unix(1700000200, 0).UTC()

	// Simulate two publishing claims:
	// 1) run-moved: prepared -> publishing, Git ref already moved to landedSHA, crash before SQLite receipt.
	// 2) run-unmoved: prepared -> publishing, Git ref never moved (orphan commit sha).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := CaptureCandidateTx(tx, CandidateRecord{
			ItemID: "item-moved", RunID: "run-moved", BaseSHA: baseSHA, HeadSHA: landedSHA,
			TreeSHA: landedTree, Kind: KindEarly, GateVerdictID: "verdict-moved",
		}, now); err != nil {
			return err
		}
		if err := claimPrepareAndPublishTx(tx, LandingRequest{
			ItemID:  "item-moved",
			RunID:   "run-moved",
			BaseRef: "refs/heads/main",
			HeadSHA: landedSHA,
			Kind:    KindEarly,
			At:      now,
		}, landedSHA, baseSHA, KindEarly); err != nil {
			return err
		}
		return claimPrepareAndPublishTx(tx, LandingRequest{
			ItemID:  "item-unmoved",
			RunID:   "run-unmoved",
			BaseRef: "refs/heads/main",
			HeadSHA: baseSHA,
			Kind:    KindFinal,
			At:      now,
		}, "000000000000000000000000000000000000dead", baseSHA, KindFinal)
	}); err != nil {
		t.Fatalf("seeding publishing claims: %v", err)
	}

	rep, err := RecoverPublishingClaims(ctx, s, trunk, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RecoverPublishingClaims: %v", err)
	}
	if rep.Recorded != 1 || rep.Abandoned != 1 {
		t.Fatalf("RecoveryReport = %+v, want {Recorded:1 Abandoned:1}", rep)
	}

	// Second recovery pass must be idempotent (0 recorded, 0 abandoned, no duplicate landings).
	rep2, err := RecoverPublishingClaims(ctx, s, trunk, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("RecoverPublishingClaims second pass: %v", err)
	}
	if rep2.Recorded != 0 || rep2.Abandoned != 0 {
		t.Fatalf("second RecoveryReport = %+v, want {0 0}", rep2)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var claims int
		if err := r.QueryRow(`SELECT count(*) FROM landing_claims`).Scan(&claims); err != nil {
			return err
		}
		if claims != 0 {
			t.Errorf("landing_claims remaining = %d, want 0", claims)
		}
		var landingsCount int
		var kind, result string
		if err := r.QueryRow(`SELECT count(*), COALESCE(MAX(kind),''), COALESCE(MAX(result),'') FROM landings WHERE item_id = 'item-moved'`).Scan(&landingsCount, &kind, &result); err != nil {
			return err
		}
		if landingsCount != 1 || kind != KindEarly || result != ResultLanded {
			t.Errorf("item-moved landings = (%d, %q, %q), want (1, early, landed)", landingsCount, kind, result)
		}
		var unmovedCount int
		if err := r.QueryRow(`SELECT count(*) FROM landings WHERE item_id = 'item-unmoved'`).Scan(&unmovedCount); err != nil {
			return err
		}
		if unmovedCount != 0 {
			t.Errorf("item-unmoved landings = %d, want 0", unmovedCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCandidateAndLandingStoreSQLiteDDLParityAndGuards(t *testing.T) {
	// Verify land.DeclaredCandidateMachine preserves guardCandidateEligible while
	// sharing schema.DeclaredCandidateMachine's structure.
	candSchema := schema.DeclaredCandidateMachine()
	candLand := DeclaredCandidateMachine()
	if len(candSchema.Edges) != len(candLand.Edges) {
		t.Fatalf("candidate edge count mismatch: schema=%d land=%d", len(candSchema.Edges), len(candLand.Edges))
	}
	for _, from := range []string{CandidateStateChecking, CandidateStateAwaitingEvidence} {
		e, ok := candLand.Edge(from, CandidateStateEligible)
		if !ok || e.Guard == nil {
			t.Fatalf("expected guardCandidateEligible on %s -> eligible", from)
		}
	}

	for _, tc := range []struct {
		sqlFile string
		decl    statemachine.Declaration
	}{
		{filepath.Join("..", "schema", "candidate-store.sql"), candSchema},
		{filepath.Join("..", "schema", "landing-store.sql"), DeclaredLandingMachine()},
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
}
