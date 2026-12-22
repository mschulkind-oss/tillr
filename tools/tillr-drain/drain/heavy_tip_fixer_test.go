package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// A red heavy proof names only the tested tip: it files one check-scoped fix-forward
// item at that tip and never judges a historical commit to find a culprit.
func TestRedHeavyProofFilesCheckScopedFixerAtTestedTipWithoutProbingHistory(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	heavyCommit(t, root, "earlier one")
	heavyCommit(t, root, "earlier two")
	tip := heavyCommit(t, root, "red trunk")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, sha := range []string{base, tip} {
			if err := recordFixtureLanding(tx, "fixture", "fixture-run", sha, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var probed []string
	steps := heavyTestSteps{judge: func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
		if only != "" {
			probed = append(probed, only)
		}
		value, err := os.ReadFile(filepath.Join(root, "value"))
		if err != nil {
			return nil, err
		}
		if string(value) == "good" {
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		}
		return []HeavyCheck{{CheckID: "unit", Result: "fail", Detail: "unit_test.go:1: value mismatch"}}, nil
	}}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "before-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard}}
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()

	if len(probed) != 0 {
		t.Fatalf("red proof probed historical checks %v, want none", probed)
	}
	fixers := readFixerItems(t, s)
	if len(fixers) != 1 || fixers[0] != TrunkFixerID(tip) {
		t.Fatalf("fixers=%v, want [%s] at the tested tip", fixers, TrunkFixerID(tip))
	}
	var criteria string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = 'trunk-green'`, TrunkFixerID(tip)).Scan(&criteria)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(criteria, "unit") {
		t.Fatalf("fixer criteria=%q, want the failing check unit", criteria)
	}
}
