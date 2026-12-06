package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestNoOrderedWorkStatusEmptyQueue(t *testing.T) {
	v := view{
		domain: &storeDomain{
			items: nil,
		},
	}
	p, code := assemble(v, nil, rollupQuestions{})
	if code != 0 {
		t.Fatalf("assemble code = %d, want 0", code)
	}
	if p.NoOrderedWork == nil || !p.NoOrderedWork.Idle {
		t.Fatalf("expected NoOrderedWork.Idle=true, got %+v", p.NoOrderedWork)
	}
	if p.NoOrderedWork.Summary != "no ordered work remains: queue is idle" {
		t.Fatalf("Summary = %q", p.NoOrderedWork.Summary)
	}
	text := statusText(p)
	if !strings.Contains(text, "no ordered work remains: queue is idle") {
		t.Fatalf("statusText missing idle summary:\n%s", text)
	}
}

func TestNoOrderedWorkStatusWithOpenQuestionsAndOwnerHolds(t *testing.T) {
	v := view{
		domain: &storeDomain{
			items: []storeItem{
				{
					ItemID:    "item-design-alpha",
					Title:     "Alpha",
					State:     "blocked",
					DesignDoc: "docs/design/alpha.md",
				},
				{
					ItemID:        "item-task-1",
					Title:         "Task 1",
					State:         "blocked",
					DesignDoc:     "docs/design/alpha.md",
					Waiter:        "owner",
					WaitingReason: "waits on docs/design/alpha.md#OQ-1",
				},
				{
					ItemID:        "item-task-2",
					Title:         "Task 2",
					State:         "blocked",
					Waiter:        "owner",
					WaitingReason: "obstacle-owner: choose A or B",
				},
			},
			waits: map[string][]questionWait{
				"item-task-1": {
					{
						Key:        "docs/design/alpha.md#OQ-1",
						DocPath:    "docs/design/alpha.md",
						QuestionID: "OQ-1",
						Reason:     "needs ruling",
					},
				},
			},
		},
	}
	src := rollupQuestions{
		"docs/design/alpha.md": {
			Present: true,
			Questions: []vantage.Question{
				{ID: "OQ-1", Title: "Which option?", State: "open"},
			},
		},
	}
	p, code := assemble(v, nil, src)
	if code != 0 {
		t.Fatalf("assemble code = %d, want 0", code)
	}
	if p.NoOrderedWork == nil || !p.NoOrderedWork.Idle {
		t.Fatalf("expected NoOrderedWork.Idle=true, got %+v", p.NoOrderedWork)
	}
	if p.NoOrderedWork.Summary != "no ordered work: 2 entries wait on your rulings" {
		t.Fatalf("Summary = %q", p.NoOrderedWork.Summary)
	}
	if len(p.NoOrderedWork.OpenQuestionLinks) != 1 || p.NoOrderedWork.OpenQuestionLinks[0] != "docs/design/alpha.md#OQ-1" {
		t.Fatalf("OpenQuestionLinks = %v", p.NoOrderedWork.OpenQuestionLinks)
	}
	text := statusText(p)
	for _, want := range []string{
		"no ordered work: 2 entries wait on your rulings",
		"open question: docs/design/alpha.md#OQ-1 — item-task-1",
		"owner hold: item-task-2 — owner; obstacle-owner: choose A or B",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("statusText missing %q:\n%s", want, text)
		}
	}
}

func TestNoOrderedWorkStatusOmittedWhenDispatchableWorkRemains(t *testing.T) {
	v := view{
		domain: &storeDomain{
			items: []storeItem{
				{ItemID: "item-ready", Title: "Ready", State: "in-queue"},
			},
			history: readiness.KnownHistory("item-ready"),
		},
	}
	p, code := assemble(v, nil, rollupQuestions{})
	if code != 0 {
		t.Fatalf("assemble code = %d, want 0", code)
	}
	if p.NoOrderedWork != nil {
		t.Fatalf("expected NoOrderedWork=nil when dispatchable work remains, got %+v", p.NoOrderedWork)
	}
}

func TestNoOrderedWorkWaitingPrint(t *testing.T) {
	rows := []waitingRow{
		{
			ItemID: "item-task-1",
			Class:  "needs you",
			Where:  "queue",
			Why:    "waits on docs/design/alpha.md#OQ-1",
			Mover:  "owner; answer docs/design/alpha.md#OQ-1",
			Since:  time.Now().UTC().Format(time.RFC3339),
			QuestionRefs: []rollup.Question{
				{Ref: "docs/design/alpha.md#OQ-1", Title: "Which option?"},
			},
		},
	}
	var buf bytes.Buffer
	if err := printWaitingWithQuiet(&buf, rows, waitingQuietState{}); err != nil {
		t.Fatalf("printWaitingWithQuiet: %v", err)
	}
	got := buf.String()
	for _, want := range []string{
		"no ordered work: 1 entry waits on your rulings",
		"open question: docs/design/alpha.md#OQ-1 — item-task-1",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("waiting output missing %q:\n%s", want, got)
		}
	}
}

func TestNoOrderedWorkPassSummary(t *testing.T) {
	rows := []whyPassRow{
		{
			waitingRow: waitingRow{
				ItemID: "item-task-1",
				Class:  "needs you",
				Mover:  "owner; answer docs/design/alpha.md#OQ-1",
				QuestionRefs: []rollup.Question{
					{Ref: "docs/design/alpha.md#OQ-1", Title: "Which option?"},
				},
			},
		},
	}
	summary := passSummary(rows, []string{"lane-1"}, map[string]bool{}, nil)
	got := passNoOrderedWork(summary, rows)
	if got == nil || !got.Idle {
		t.Fatalf("expected passNoOrderedWork idle, got %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"docs/design/alpha.md#OQ-1"`) {
		t.Fatalf("serialized passNoOrderedWork missing question ref: %s", raw)
	}
}
