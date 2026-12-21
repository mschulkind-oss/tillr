package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWorkThenJudgeHonorsItemSeat verifies that work-then-judge@v1 gives the work stage the
// item's seat on fresh, default, and stored-graph loads, while the judge stage keeps review.
func TestWorkThenJudgeHonorsItemSeat(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	policy := &Policy{Seats: map[string]string{"build": "fixture", "review": "fixture", "design": "fixture", "docs": "fixture", "tricky": "fixture"}}
	const ref = "work-then-judge@v1"
	for _, seat := range []string{"design", "docs", "tricky"} {
		t.Run(seat, func(t *testing.T) {
			t.Parallel()
			assertStages := func(label string, w *Workflow) {
				t.Helper()
				if w == nil || len(w.Stages) != 2 {
					t.Fatalf("%s: workflow = %+v, want two stages", label, w)
				}
				if got := w.Stages[0].Seat; got != seat {
					t.Fatalf("%s: work seat = %q, want %q", label, got, seat)
				}
				if got := w.Stages[1].Seat; got != "review" {
					t.Fatalf("%s: judge seat = %q, want review", label, got)
				}
			}

			row := itemRow{ItemID: "item-a", Seat: seat, Workflow: ref}
			fresh, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, row, nil, policy)
			if err != nil || selected != ref || source != "block" {
				t.Fatalf("fresh selection = (%q, %q, %v), want (%q, block, nil)", selected, source, err, ref)
			}
			assertStages("fresh", fresh)

			defaultRow := itemRow{ItemID: "item-a", Seat: seat}
			defaults := map[string]string{seat: ref}
			defaulted, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, defaultRow, defaults, policy)
			if err != nil || selected != ref || source != "default" {
				t.Fatalf("default selection = (%q, %q, %v), want (%q, default, nil)", selected, source, err, ref)
			}
			assertStages("default", defaulted)

			// A graph stored with the shipped build seat must be reloaded onto the item's seat.
			shipped, err := loadWorkflow(root, ref, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(shipped)
			if err != nil {
				t.Fatal(err)
			}
			reloaded, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{selected: ref, source: "block", graph: string(raw)}, root, row, nil, policy)
			if err != nil || selected != ref || source != "block" {
				t.Fatalf("stored selection = (%q, %q, %v), want (%q, block, nil)", selected, source, err, ref)
			}
			assertStages("stored", reloaded)
		})
	}

	t.Run("long stored default", func(t *testing.T) {
		shipped, err := loadWorkflow(root, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		long := *shipped
		long.Name = "work-then-judge-long"
		raw, err := json.Marshal(&long)
		if err != nil {
			t.Fatal(err)
		}
		const longRef = "work-then-judge-long@v1"
		w, selected, source, err := selectWorkflowFromStored(
			storedWorkflowSelection{selected: longRef, source: "default", graph: string(raw)},
			root,
			itemRow{ItemID: "item-a", Seat: "tricky"},
			map[string]string{"tricky": longRef},
			policy,
		)
		if err != nil || selected != longRef || source != "default" {
			t.Fatalf("long default selection = (%q, %q, %v), want (%q, default, nil)", selected, source, err, longRef)
		}
		if w == nil || len(w.Stages) != 2 || w.Stages[0].Seat != "tricky" || w.Stages[1].Seat != "review" {
			t.Fatalf("long default workflow = %+v, want work/tricky and judge/review", w)
		}
	})

	t.Run("unmapped seat", func(t *testing.T) {
		t.Parallel()
		row := itemRow{ItemID: "item-a", Seat: "nope", Workflow: ref}
		_, _, _, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, row, nil, policy)
		if err == nil || !strings.Contains(err.Error(), "workflow-unknown-seat: work: seat nope is not mapped by policy") {
			t.Fatalf("unmapped seat error = %v, want workflow-unknown-seat", err)
		}
	})
}

// TestWorkThenJudgeSeatDispatchAfterRetry verifies the seat at the process boundary, not only
// in the resolved graph: the initial work request and the work request after a judge rejection
// both receive the item's tricky seat, while the judge receives review.
func TestWorkThenJudgeSeatDispatchAfterRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  string
		long bool
	}{
		{name: "standard", ref: "work-then-judge@v1"},
		{name: "long", ref: "work-then-judge-long@v1", long: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
			if tc.long {
				standardPath := filepath.Join(f.root, "config", "tillr", "workflows", "work-then-judge@v1.json")
				raw, err := os.ReadFile(standardPath)
				if err != nil {
					t.Fatal(err)
				}
				longPath := filepath.Join(f.root, "config", "tillr", "workflows", tc.ref+".json")
				writeForkFile(t, longPath, strings.Replace(string(raw), `"name": "work-then-judge"`, `"name": "work-then-judge-long"`, 1))
				runGit(t, f.root, "add", longPath)
				runGit(t, f.root, "commit", "-qm", "load long work-then-judge workflow")
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='tricky', workflow=? WHERE item_id='item-a'`, tc.ref)
				return err
			})
			l.cfg.Policy.Seats["tricky"] = "fixture"
			steps := &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 1}
			l.cfg.Steps = steps

			result := &LoopResult{}
			for i := 0; i < 12; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
				steps.mu.Lock()
				runCount := len(steps.runs)
				steps.mu.Unlock()
				if runCount >= 3 {
					break
				}
			}
			steps.mu.Lock()
			runs := append([]run.Request(nil), steps.runs...)
			steps.mu.Unlock()
			if len(runs) < 3 {
				t.Fatalf("dispatched %d runs, want initial work, judge, and retry work", len(runs))
			}
			if runs[0].NodeID != "work" || runs[0].Seat != "tricky" || runs[0].Backend != "fixture" {
				t.Fatalf("initial dispatched request = %+v, want work on tricky/fixture", runs[0])
			}
			if runs[1].NodeID != "judge" || runs[1].Seat != "review" {
				t.Fatalf("judge dispatched request = %+v, want judge on review", runs[1])
			}
			if runs[2].NodeID != "work" || runs[2].Seat != "tricky" || runs[2].Backend != "fixture" || runs[2].Attempt != 2 {
				t.Fatalf("retry dispatched request = %+v, want attempt-2 work on tricky/fixture", runs[2])
			}
		})
	}
}
