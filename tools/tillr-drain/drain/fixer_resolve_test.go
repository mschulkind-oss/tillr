package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFixerResolveRetiredHeavyChecks(t *testing.T) {
	ctx := context.Background()

	declareCheck := func(t *testing.T, f refusalLoopFixture, id string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", id+".json"), `{"id":"`+id+`","scope":"tree","tier":"heavy","reads":["docs/"]}`+"\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "declare "+id)
		return runGit(t, f.root, "rev-parse", TrunkRef)
	}
	advance := func(t *testing.T, f refusalLoopFixture) {
		t.Helper()
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "advance trunk\n")
		runGit(t, f.root, "commit", "-qam", "chore: advance trunk")
	}
	decision := func(fixerID, runID string) Decision {
		return Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: runID, ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
	}

	t.Run("retired whole-module check resolves without dispatch", func(t *testing.T) {
		f, l, _, _ := fixerRoutingFixture(t)
		redTip := declareCheck(t, f, "still-declared")
		advance(t, f)
		fixerID := "fixer-main-" + shortSHA(redTip)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: go-test-retired)")

		var calls []string
		l.cfg.Steps = &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
			calls = append(calls, checkID)
			return HeavyCheck{CheckID: checkID, Result: "fail"}, nil
		}}
		staged, err := l.stageDispatches(ctx, []Decision{decision(fixerID, "run-retired-whole")}, redTip, &LoopResult{})
		if err != nil || len(staged) != 0 {
			t.Fatalf("stageDispatches = (%d, %v), want 0, nil", len(staged), err)
		}
		if len(calls) != 0 {
			t.Fatalf("retired check was replayed: %v", calls)
		}
		if got := fixerState(t, f, fixerID); got != StateResolvedElsewhere {
			t.Fatalf("fixer state = %q, want %q", got, StateResolvedElsewhere)
		}
		if _, ok := activeAlarmKinds(t, f.storePath)[alarms.TrunkReplayUnknown]; ok {
			t.Fatalf("retired check raised %s", alarms.TrunkReplayUnknown)
		}
	})

	t.Run("retired check is removed while declared failure remains", func(t *testing.T) {
		f, l, _, _ := fixerRoutingFixture(t)
		if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "before\n")
		redTip := declareCheck(t, f, "doc-lint-live")
		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "after\n")
		runGit(t, f.root, "commit", "-qam", "docs: change guide")
		fixerID := "fixer-main-" + shortSHA(redTip)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: go-test-retired, doc-lint-live)")

		var calls []string
		l.cfg.Steps = &predispatchTestSteps{Steps: l.cfg.Steps, fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
			calls = append(calls, checkID)
			return HeavyCheck{CheckID: checkID, Result: "fail", Detail: "still red"}, nil
		}}
		staged, err := l.stageDispatches(ctx, []Decision{decision(fixerID, "run-retired-multi")}, redTip, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1, nil", len(staged), err)
		}
		if !slices.Equal(calls, []string{"doc-lint-live"}) {
			t.Fatalf("replayed checks = %v, want [doc-lint-live]", calls)
		}
		var criteria string
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return tx.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&criteria)
		})
		if !strings.Contains(criteria, "(red: doc-lint-live)") {
			t.Fatalf("criteria = %q, want only declared failure", criteria)
		}
	})

	for _, tc := range []struct {
		name    string
		judge   func(context.Context, string, string, string) (HeavyCheck, error)
		verdict string
	}{
		{
			name: "execution error remains a machinery alarm",
			judge: func(context.Context, string, string, string) (HeavyCheck, error) {
				return HeavyCheck{}, errors.New("replay process failed")
			},
		},
		{
			name: "unknown verdict remains a machinery alarm",
			judge: func(context.Context, string, string, string) (HeavyCheck, error) {
				return HeavyCheck{CheckID: "doc-lint-live", Result: "mystery"}, nil
			},
			verdict: "mystery",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _, _ := fixerRoutingFixture(t)
			if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "before\n")
			redTip := declareCheck(t, f, "doc-lint-live")
			writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "after\n")
			runGit(t, f.root, "commit", "-qam", "docs: change guide")
			fixerID := "fixer-main-" + shortSHA(redTip)
			seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: doc-lint-live)")
			l.cfg.Steps = &predispatchTestSteps{Steps: l.cfg.Steps, fn: tc.judge}
			staged, err := l.stageDispatches(ctx, []Decision{decision(fixerID, "run-error-"+tc.verdict)}, redTip, &LoopResult{})
			if err != nil || len(staged) != 0 {
				t.Fatalf("stageDispatches = (%d, %v), want 0, nil", len(staged), err)
			}
			if got := fixerState(t, f, fixerID); got == StateResolvedElsewhere {
				t.Fatalf("machinery error resolved fixer as %q", got)
			}
			if _, ok := activeAlarmKinds(t, f.storePath)[alarms.TrunkReplayUnknown]; !ok {
				t.Fatalf("machinery error did not raise %s", alarms.TrunkReplayUnknown)
			}
		})
	}
}
