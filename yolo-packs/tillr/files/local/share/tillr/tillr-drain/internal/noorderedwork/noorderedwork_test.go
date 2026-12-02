package noorderedwork

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/rollup"
)

func TestEvaluateNotIdleWhenWorkRemains(t *testing.T) {
	cases := []struct {
		name    string
		summary SummaryInput
	}{
		{"lanes busy", SummaryInput{LanesBusy: 1}},
		{"running", SummaryInput{Running: 1}},
		{"could run", SummaryInput{CouldRun: 1}},
		{"not due", SummaryInput{NotDue: 1}},
		{"drain next", SummaryInput{DrainNext: 1}},
		{"design next", SummaryInput{DesignNext: 1}},
		{"operator next", SummaryInput{OperatorNext: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.summary, nil)
			if got.Idle {
				t.Fatalf("expected Idle=false for %+v, got %+v", tc.summary, got)
			}
		})
	}
}

func TestEvaluateIdleEmptyQueue(t *testing.T) {
	got := Evaluate(SummaryInput{}, nil)
	if !got.Idle {
		t.Fatalf("expected Idle=true")
	}
	if got.Summary != "no ordered work remains: queue is idle" {
		t.Fatalf("Summary = %q", got.Summary)
	}
	if got.BlockingEntries != 0 || len(got.OpenQuestionLinks) != 0 || len(got.Blockers) != 0 {
		t.Fatalf("unexpected blockers on empty queue: %+v", got)
	}
	lines := got.FormatLines()
	if len(lines) != 1 || lines[0] != "no ordered work remains: queue is idle" {
		t.Fatalf("FormatLines = %v", lines)
	}
}

func TestEvaluateIdleWithOpenQuestionsAndOwnerHolds(t *testing.T) {
	rows := []RowInput{
		{
			ItemID:    "item-task-b",
			DesignDoc: "docs/design/beta.md",
			Mover:     "owner; answer docs/design/beta.md#OQ-B1",
			QuestionHolds: []rollup.Question{
				{Ref: "docs/design/beta.md#OQ-B1", Title: "Which mode?", Reason: "blocks step 2"},
			},
		},
		{
			ItemID: "item-task-a",
			Why:    "obstacle-owner: needs choice",
			Mover:  "owner; answer the question",
		},
	}
	got := Evaluate(SummaryInput{}, rows)
	if !got.Idle {
		t.Fatalf("expected Idle=true")
	}
	if got.Summary != "no ordered work: 2 entries wait on your rulings" {
		t.Fatalf("Summary = %q", got.Summary)
	}
	if got.BlockingEntries != 2 {
		t.Fatalf("BlockingEntries = %d, want 2", got.BlockingEntries)
	}
	wantLinks := []string{"docs/design/beta.md#OQ-B1"}
	if !reflect.DeepEqual(got.OpenQuestionLinks, wantLinks) {
		t.Fatalf("OpenQuestionLinks = %v, want %v", got.OpenQuestionLinks, wantLinks)
	}
	if len(got.Blockers) != 2 {
		t.Fatalf("Blockers = %+v, want 2", got.Blockers)
	}
	if got.Blockers[0].ItemID != "item-task-a" || got.Blockers[0].Kind != "owner-hold" {
		t.Fatalf("first blocker = %+v", got.Blockers[0])
	}
	if got.Blockers[1].ItemID != "item-task-b" || got.Blockers[1].Kind != "open-question" {
		t.Fatalf("second blocker = %+v", got.Blockers[1])
	}
	joined := strings.Join(got.FormatLines(), "\n")
	for _, want := range []string{
		"no ordered work: 2 entries wait on your rulings",
		`open question: docs/design/beta.md#OQ-B1 ("Which mode?") — item-task-b`,
		"owner hold: item-task-a — owner; answer the question",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("FormatLines missing %q in:\n%s", want, joined)
		}
	}
}
