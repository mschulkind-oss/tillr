package drain

import (
	"context"
	"fmt"

	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

// redFact is a trunk-red fact opened at seq 1 for check, declaring reads, with mover as its linked mechanic.
func redFact(check string, reads []string, mover string) graphstore.TrunkRedFact {
	return graphstore.TrunkRedFact{
		CheckID:      check,
		Status:       graphstore.TrunkRedStatusRed,
		RedCommitSHA: "red-sha",
		Reads:        reads,
		Attribution:  graphstore.AttributionPending,
		RemedyKind:   graphstore.RemedyMechanic,
		RemedyItemID: mover,
		OpenedSeq:    1,
	}
}

// waitingRuleFixture seeds graphstore trunk-red facts for the drain's store. The replay on the
// base finds exactly those checks red, so a changed path decides whether the candidate waits.
func waitingRuleFixture(t *testing.T, reds ...graphstore.TrunkRedFact) (refusalLoopFixture, *Loop, string) {
	t.Helper()
	ctx := context.Background()
	f, l := oqgp7Fixture(t)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES('item-1','in-queue','item 1',1)`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	w := graphwire.Writer{Path: f.storePath}
	names := make([]string, 0, len(reds))
	for i, r := range reds {
		if _, err := w.RecordTrunkRed(ctx, fmt.Sprintf("red-%d", i), r); err != nil {
			t.Fatalf("RecordTrunkRed %s: %v", r.CheckID, err)
		}
		names = append(names, r.CheckID)
	}
	l.cfg.Steps = &oqgp7ReplaySteps{
		recordingSteps: &recordingSteps{},
		storePath:      f.storePath,
		replays:        map[string]ReplayOutcome{base: {Known: true, Red: names}},
	}
	return f, l, base
}

// recordGraphFact writes one fact of the drain's store through graphstore directly.
func recordGraphFact(t *testing.T, path string, req graphstore.RecordFactRequest) {
	t.Helper()
	ctx := context.Background()
	gs, err := graphstore.OpenSQLite(ctx, path, graphwire.Policy())
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Close()
	res, err := gs.RecordFact(ctx, req)
	if err != nil {
		t.Fatalf("RecordFact %s: %v", req.Kind, err)
	}
	if res.Refusal != nil {
		t.Fatalf("RecordFact %s refused: %v", req.Kind, res.Refusal)
	}
}

// settleWaitingCandidate settles a failed gate of item-1 whose change touches changed, and
// reports whether the candidate was held.
func settleWaitingCandidate(t *testing.T, l *Loop, base string, failing []string, changed []string) (string, bool) {
	t.Helper()
	c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
	gate := GateOutcome{Outcome: GateFailed, FailingChecks: failing, CandidateChangedPaths: changed}
	out, held, err := l.settleTrunkAlreadyRed(context.Background(), &c, gate, &LoopResult{})
	if err != nil {
		t.Fatalf("settleTrunkAlreadyRed: %v", err)
	}
	return out, held
}

// TestWaitingRuleGraphFacts: the drain's waiting rule holds a candidate only for an active red
// check whose declared reads it changes, and reads the red, released, disabled and cleared
// state from graphstore beside heavy.json and the open fixers.
func TestWaitingRuleGraphFacts(t *testing.T) {
	t.Parallel()
	const goTest = "go-test-tillr"
	const lint = "lint-tillr"

	t.Run("changed_reads_hold_with_check_paths_fixer_and_mechanic", func(t *testing.T) {
		_, l, base := waitingRuleFixture(t, redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"))
		out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"})
		if out != "" || !held {
			t.Fatalf("held = (%q, %v), want held", out, held)
		}
		got := graphpolicy.TrunkRedWaitReason([]string{goTest}, "fixer-1", "item-mech-1", []string{"tools/tillr/main.go"})
		want := "trunk-already-red: go-test-tillr (fixer fixer-1; mechanic item-mech-1; paths: tools/tillr/main.go)"
		if got != want {
			t.Fatalf("reason = %q, want %q", got, want)
		}
	})

	t.Run("disjoint_candidate_inherits", func(t *testing.T) {
		_, l, base := waitingRuleFixture(t, redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"))
		out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"docs/guide.md"})
		if out != GatePassedInherited || held {
			t.Fatalf("settle = (%q, held=%v), want (%q, false)", out, held, GatePassedInherited)
		}
	})

	t.Run("owner_release_for_item_inherits", func(t *testing.T) {
		f, l, base := waitingRuleFixture(t, redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"))
		rel, err := graphstore.NewOwnerReleaseFactRequest("rel-1", graphstore.OwnerReleaseFact{ItemID: "item-1", CheckID: goTest, Reason: "owner", CommitSHA: base})
		if err != nil {
			t.Fatal(err)
		}
		recordGraphFact(t, f.storePath, rel)
		out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"})
		if out != GatePassedInherited || held {
			t.Fatalf("released settle = (%q, held=%v), want (%q, false)", out, held, GatePassedInherited)
		}
	})

	t.Run("owner_release_for_other_item_still_holds", func(t *testing.T) {
		f, l, base := waitingRuleFixture(t, redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"))
		rel, err := graphstore.NewOwnerReleaseFactRequest("rel-2", graphstore.OwnerReleaseFact{ItemID: "item-2", CheckID: goTest, Reason: "owner", CommitSHA: base})
		if err != nil {
			t.Fatal(err)
		}
		recordGraphFact(t, f.storePath, rel)
		if _, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"}); !held {
			t.Fatal("a release naming item-2 must not release item-1")
		}
	})

	t.Run("release_of_one_check_leaves_the_other_in_force", func(t *testing.T) {
		f, l, base := waitingRuleFixture(t,
			redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"),
			redFact(lint, []string{"tools/tillr/"}, "item-mech-2"))
		rel, err := graphstore.NewOwnerReleaseFactRequest("rel-3", graphstore.OwnerReleaseFact{ItemID: "item-1", CheckID: goTest, Reason: "owner", CommitSHA: base})
		if err != nil {
			t.Fatal(err)
		}
		recordGraphFact(t, f.storePath, rel)
		out, held := settleWaitingCandidate(t, l, base, []string{goTest, lint}, []string{"tools/tillr/main.go"})
		if !held || out != "" {
			t.Fatalf("settle = (%q, held=%v), want held by %s", out, held, lint)
		}
	})

	t.Run("disabled_check_inherits", func(t *testing.T) {
		f, l, base := waitingRuleFixture(t, redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"))
		dis, err := graphstore.NewTrunkCheckDisabledFactRequest("dis-1", graphstore.TrunkCheckDisabledFact{CheckID: goTest, Disabled: true, ContradictedCommitSHA: base, RedProofNodeID: "proof-red", GreenProofNodeID: "proof-green", Reason: "contradicted-flaky"})
		if err != nil {
			t.Fatal(err)
		}
		recordGraphFact(t, f.storePath, dis)
		if out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"}); held || out != GatePassedInherited {
			t.Fatalf("disabled settle = (%q, held=%v), want inherited", out, held)
		}
	})

	t.Run("green_proof_after_red_clears_the_check", func(t *testing.T) {
		f, l, base := waitingRuleFixture(t, redFact(goTest, []string{"tools/tillr/"}, "item-mech-1"))
		green := graphstore.TrunkGreenFact{CommitSHA: base, ProofNodeID: "proof-green", ProvedSeq: 2}
		req, err := graphstore.NewTrunkGreenFactRequest("green-1", l.trunkRef(), green)
		if err != nil {
			t.Fatal(err)
		}
		recordGraphFact(t, f.storePath, req)
		if out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"}); held || out != GatePassedInherited {
			t.Fatalf("cleared settle = (%q, held=%v), want inherited", out, held)
		}
	})

	t.Run("whole_tree_or_missing_reads_inherit", func(t *testing.T) {
		for _, reads := range [][]string{{"."}, {"/"}, nil} {
			_, l, base := waitingRuleFixture(t, redFact(goTest, reads, "item-mech-1"))
			if out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"}); held || out != GatePassedInherited {
				t.Fatalf("reads %v: settle = (%q, held=%v), want inherited", reads, out, held)
			}
		}
	})

	t.Run("cleared_fact_never_holds", func(t *testing.T) {
		cleared := redFact(goTest, []string{"tools/tillr/"}, "item-mech-1")
		cleared.Status = graphstore.TrunkRedStatusCleared
		cleared.ClearedSeq = 2
		_, l, base := waitingRuleFixture(t, cleared)
		if out, held := settleWaitingCandidate(t, l, base, []string{goTest}, []string{"tools/tillr/main.go"}); held || out != GatePassedInherited {
			t.Fatalf("cleared settle = (%q, held=%v), want inherited", out, held)
		}
	})
}

// TestPassInherited: a candidate disjoint from every active red check is pass-inherited, when
// the only record of the red is graphstore's trunk-red fact (no heavy.json, no open fixer).
func TestPassInherited(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, l, base := waitingRuleFixture(t, redFact("go-test-tillr", []string{"tools/tillr/"}, "item-mech-1"))
	c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
	gate := GateOutcome{Outcome: GateFailed, CandidateChangedPaths: []string{"docs/guide.md"}}
	held, failed, err := l.settleGatePassedRedHeavy(ctx, &c, &gate, &LoopResult{})
	if err != nil {
		t.Fatalf("settleGatePassedRedHeavy: %v", err)
	}
	if held || failed {
		t.Fatalf("settleGatePassedRedHeavy = (held=%v, failed=%v), want neither", held, failed)
	}
	if gate.Outcome != GatePassedInherited {
		t.Fatalf("gate outcome = %q, want %q", gate.Outcome, GatePassedInherited)
	}
	if len(c.RedHeavyPassed) != 0 {
		t.Fatalf("a disjoint candidate runs no touched check, got RedHeavyPassed %v", c.RedHeavyPassed)
	}
}
