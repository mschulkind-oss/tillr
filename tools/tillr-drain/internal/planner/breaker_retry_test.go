package planner

import (
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMatchBreakerFindingCriterionFallback(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, kind, title, state, body_ref, updated_at) VALUES('item-a', '', 'item-a', 'in-queue', 'briefs/item-a.md', 1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES('item-a', 'c2', 'test the behavior', 'not-done')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, criterion, step string
		judgeOrReview         bool
		criteria, checks      []string
		want                  int64
	}{
		{"declared criterion", "c2", runhistory.RefusalVerifyNotDone, true, nil, nil, 42},
		{"invented criterion", "c9", runhistory.RefusalVerifyNotDone, true, nil, nil, 0},
		{"non judge run", "c2", runhistory.RefusalVerifyNotDone, false, nil, nil, 0},
		{"non judgment refusal", "c2", runhistory.RefusalGate, true, nil, nil, 0},
		{"structured criterion differs", "c2", runhistory.RefusalVerifyNotDone, true, []string{"c1"}, nil, 0},
		{"structured check differs", "c2", runhistory.RefusalVerifyNotDone, true, nil, []string{"test"}, 0},
		{"structured criterion agrees", "c2", runhistory.RefusalVerifyNotDone, true, []string{"c2"}, nil, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.ReadTx(ctx, func(r *store.Reader) error {
				findings := []run.MechanicFinding{{Criterion: tc.criterion, Problem: "needs validation", Paths: []string{"example.go"}}}
				refusals := []runhistory.BreakerRefusal{{Seq: 42, Step: tc.step, JudgeOrReview: tc.judgeOrReview, Criteria: tc.criteria, Checks: tc.checks}}
				got, err := MatchBreakerFinding(r, "item-a", findings, refusals)
				if err == nil && got != tc.want {
					t.Errorf("matched refusal %d, want %d", got, tc.want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
