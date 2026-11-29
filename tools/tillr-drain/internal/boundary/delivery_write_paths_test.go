package boundary

import (
	"errors"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeDelivery(t *testing.T, root, body string) []DeliveryArtifact {
	t.Helper()
	path := filepath.Join(t.TempDir(), "delivery")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return []DeliveryArtifact{{Name: DeliveryOutput, Type: "json", Location: path}}
}

func TestDeliveryWritePathsValidation(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := ClassifyDelivery(root, writeDelivery(t, root, `{"kind":"repo","write_paths":["./a/b.go","a/b.go","c.go"]}`), false)
	if err != nil || !reflect.DeepEqual(d.WritePaths, []string{"a/b.go", "c.go"}) {
		t.Fatalf("normalized write_paths = %+v, %v", d, err)
	}
	for name, body := range map[string]string{
		"empty":     `{"kind":"repo"}`,
		"emptyBoth": `{"kind":"both","fork":"pi"}`,
		"directory": `{"kind":"repo","write_paths":["docs"]}`,
		"glob":      `{"kind":"repo","write_paths":["a/*.go"]}`,
		"outside":   `{"kind":"repo","write_paths":["../x.go"]}`,
		"absolute":  `{"kind":"repo","write_paths":["/etc/x"]}`,
	} {
		_, err := ClassifyDelivery(root, writeDelivery(t, root, body), false)
		var parse DeliveryParseError
		if !errors.As(err, &parse) {
			t.Errorf("%s: err = %v, want a DeliveryParseError for the classifier session", name, err)
		}
	}
	// A blockless conflict-design answer that edits no docs/ lists none.
	if _, err := ClassifyDeliveryAnswer(root, writeDelivery(t, root, `{"kind":"repo"}`), false, true); err != nil {
		t.Fatalf("an answer without edits: %v", err)
	}
}

func TestUnanchoredClassifyWrapsWithoutForkCatalog(t *testing.T) {
	plan := func(unanchored bool) bool {
		w := PlanDelivery(nil, "single-worker@v1", "item-a", "build", DeliveryDecision{}, nil, nil, "single-worker@v1", nil, unanchored)
		return w != nil && len(w.Stages) == 2 && w.Stages[0].ID == "classify" && w.Stages[1].ID == "work"
	}
	if !plan(true) {
		t.Fatal("an unanchored request must classify -> work even without bin/pi-forks.list")
	}
	if plan(false) {
		t.Fatal("an anchored item adds no classify run")
	}
}

func TestUnanchoredClassifyWrapsBlocklessConflictAnswer(t *testing.T) {
	answer := &workflow.Workflow{Name: "conflict-answer", Version: 1,
		Stages: []workflow.WorkflowStage{{ID: "answer", Kind: "agent", Access: "write", Seat: "design"}, {ID: "check", Kind: "agent", Access: "read_only", Seat: "review"}},
		Edges:  []workflow.WorkflowEdge{{From: "answer", To: "check"}}}
	got := PlanDelivery(answer, ConflictAnswerWorkflow, "item-a", "design", DeliveryDecision{}, nil, nil, "single-worker@v1", nil, true)
	if got == nil || len(got.Stages) != 3 || got.Stages[0].ID != "classify" || got.Edges[0].From != "classify" || got.Edges[0].To != "answer" {
		t.Fatalf("a blockless conflict-design answer must run classify -> answer: %+v", got)
	}
	if again := PlanDelivery(answer, ConflictAnswerWorkflow, "item-a", "design", DeliveryDecision{}, nil, nil, "single-worker@v1", nil, false); again != answer {
		t.Fatal("a conflict with a static Markdown path adds no classify run")
	}
}
