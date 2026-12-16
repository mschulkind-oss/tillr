package drain

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkThenJudgeHonorsItemSeat verifies that work-then-judge@v1 gives the work stage the
// item's seat on fresh, default, and stored-graph loads, while the judge stage keeps review.
func TestWorkThenJudgeHonorsItemSeat(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	policy := &Policy{Seats: map[string]string{"build": "fixture", "review": "fixture", "design": "fixture", "docs": "fixture"}}
	const ref = "work-then-judge@v1"
	for _, seat := range []string{"design", "docs"} {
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

	t.Run("unmapped seat", func(t *testing.T) {
		t.Parallel()
		row := itemRow{ItemID: "item-a", Seat: "nope", Workflow: ref}
		_, _, _, err := selectWorkflowFromStored(storedWorkflowSelection{}, root, row, nil, policy)
		if err == nil || !strings.Contains(err.Error(), "workflow-unknown-seat: work: seat nope is not mapped by policy") {
			t.Fatalf("unmapped seat error = %v, want workflow-unknown-seat", err)
		}
	})
}
