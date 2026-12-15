package boundary

import (
	"errors"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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

func TestClassifyDeliveryTopicsOptionalAndValidated(t *testing.T) {
	root := t.TempDir()
	artifacts := writeDelivery(t, root, `{"kind":"repo","write_paths":["a.go"],"topics":["pkg:tools/item","docs:design-pair:x"]}`)
	d, err := ClassifyDelivery(root, artifacts, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(d.Topics, ","); got != "docs:design-pair:x,pkg:tools/item" {
		t.Fatalf("topics = %q", got)
	}
	if _, err := ClassifyDelivery(root, writeDelivery(t, root, `{"kind":"repo","write_paths":["a.go"],"topics":["has space"]}`), false); err == nil {
		t.Fatal("invalid classify topic was accepted")
	}
	withoutTopics, err := ClassifyDelivery(root, writeDelivery(t, root, `{"kind":"repo","write_paths":["a.go"]}`), false)
	if err != nil || len(withoutTopics.Topics) != 0 {
		t.Fatalf("delivery without topics = %+v, %v", withoutTopics, err)
	}
}

func TestDeliveryWritePathsValidation(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	plan := func(unanchored bool) bool {
		w := PlanDelivery(nil, "single-worker@v1", "item-a", "build", DeliveryDecision{}, nil, nil, "single-worker@v1", nil, unanchored, false, false)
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
	t.Parallel()
	answer := &workflow.Workflow{Name: "conflict-answer", Version: 1,
		Stages: []workflow.WorkflowStage{{ID: "answer", Kind: "agent", Access: "write", Seat: "design"}, {ID: "check", Kind: "agent", Access: "read_only", Seat: "review"}},
		Edges:  []workflow.WorkflowEdge{{From: "answer", To: "check"}}}
	got := PlanDelivery(answer, ConflictAnswerWorkflow, "item-a", "design", DeliveryDecision{}, nil, nil, "single-worker@v1", nil, true, false, false)
	if got == nil || len(got.Stages) != 3 || got.Stages[0].ID != "classify" || got.Edges[0].From != "classify" || got.Edges[0].To != "answer" {
		t.Fatalf("a blockless conflict-design answer must run classify -> answer: %+v", got)
	}
	if again := PlanDelivery(answer, ConflictAnswerWorkflow, "item-a", "design", DeliveryDecision{}, nil, nil, "single-worker@v1", nil, false, false, false); again != answer {
		t.Fatal("a conflict with a static Markdown path adds no classify run")
	}
}

func TestClassifyPromotesDesignOnlyWorkToDesignSeat(t *testing.T) {
	t.Parallel()
	recorded := func() *workflow.Workflow {
		return &workflow.Workflow{Name: "single-worker", Version: 1, Stages: []workflow.WorkflowStage{
			{ID: "classify", Kind: "agent", Access: "read_only", Seat: "classify", Outputs: map[string]string{DeliveryOutput: "json"}},
			{ID: "work", Kind: "agent", Access: "write", Seat: "build"},
		}, Edges: []workflow.WorkflowEdge{{From: "classify", To: "work"}}}
	}
	cases := []struct {
		name         string
		d            DeliveryDecision
		unanchored   bool
		seatExplicit bool
		want         string
	}{
		{"design only", DeliveryDecision{Kind: "repo", WritePaths: []string{"docs/design/a.md", "docs/design/b/c.md"}}, true, false, "design"},
		{"explicit seat", DeliveryDecision{Kind: "repo", WritePaths: []string{"docs/design/a.md"}}, true, true, "build"},
		{"mixed paths", DeliveryDecision{Kind: "repo", WritePaths: []string{"docs/design/a.md", "tools/x.go"}}, true, false, "build"},
		{"both kind", DeliveryDecision{Kind: "both", Fork: "pi", WritePaths: []string{"docs/design/a.md"}}, true, false, "build"},
		{"no paths", DeliveryDecision{Kind: "repo"}, true, false, "build"},
		{"anchored", DeliveryDecision{Kind: "repo", WritePaths: []string{"docs/design/a.md"}}, false, false, "build"},
	}
	for _, c := range cases {
		got := PlanDelivery(recorded(), "single-worker@v1", "item-a", "build", c.d, map[string]bool{"pi": true}, nil, "single-worker@v1", nil, c.unanchored, c.seatExplicit, false)
		if got == nil || got.Stages[len(got.Stages)-1].Seat != c.want {
			t.Errorf("%s: work seat = %+v, want %s", c.name, got, c.want)
		}
	}
}

func TestPlanDeliverySplitPartSkipClassify(t *testing.T) {
	t.Parallel()
	known := map[string]bool{"pi": true}
	if got := PlanDelivery(nil, "single-worker@v1", "item-part-1", "build", DeliveryDecision{}, known, nil, "single-worker@v1", nil, false, true, true); got != nil {
		t.Fatalf("expected nil workflow when skipClassify is true, got %+v", got)
	}
	got := PlanDelivery(nil, "single-worker@v1", "item-part-1", "build", DeliveryDecision{}, known, nil, "single-worker@v1", nil, false, true, false)
	if got == nil || len(got.Stages) != 2 || got.Stages[0].ID != "classify" || got.Stages[1].ID != "work" {
		t.Fatalf("expected classify -> work fallback when skipClassify is false, got %+v", got)
	}
}

func TestPrincipleZeroClassifyGator(t *testing.T) {
	t.Parallel()
	recorded := func() *workflow.Workflow {
		return &workflow.Workflow{
			Name:    "single-worker",
			Version: 1,
			Stages: []workflow.WorkflowStage{
				{ID: "classify", Kind: "agent", Access: "read_only", Seat: "classify"},
				{ID: "work", Kind: "agent", Access: "write", Seat: "build"},
			},
			Edges: []workflow.WorkflowEdge{{From: "classify", To: "work"}},
		}
	}
	// Multi-package maintenance request promotes to design.
	got := PlanDeliveryWithPrincipleZero(recorded(), "single-worker@v1", "item-request-multi", "build",
		DeliveryDecision{Kind: "repo", WritePaths: []string{"tools/tillr-item/item/sync.go", "tools/tillr-drain/internal/planner/plan.go"}},
		nil, nil, "single-worker@v1", nil, true, false, false,
		PrincipleZeroMeta{Title: "chore: wire milestone across packages", Category: "maintenance", IntakeSource: "request", Roadmaps: []string{"docs/alpha/roadmap.md"}})
	if got == nil || got.Stages[len(got.Stages)-1].Seat != "design" {
		t.Fatalf("multi-package request: got %+v, want seat=design", got)
	}
	work := got.Stages[len(got.Stages)-1]
	wantScope := []string{"tools/tillr-item/item/sync.go", "tools/tillr-drain/internal/planner/plan.go", "docs/design/", "docs/alpha/roadmap.md"}
	if !slices.Equal(work.WriteScope.Paths, wantScope) {
		t.Fatalf("promoted work write scope = %v, want %v", work.WriteScope.Paths, wantScope)
	}
	// Feature request without recorded workflow constructs design-seat work stage.
	gotNil := PlanDeliveryWithPrincipleZero(nil, "single-worker@v1", "item-request-feat", "build",
		DeliveryDecision{Kind: "repo", WritePaths: []string{"tools/tillr-view/server.go"}},
		nil, nil, "single-worker@v1", nil, true, false, false,
		PrincipleZeroMeta{Title: "Add milestone filter", Category: "feature", IntakeSource: "request"})
	if gotNil == nil || len(gotNil.Stages) != 1 || gotNil.Stages[0].Seat != "design" {
		t.Fatalf("feature request with nil base workflow: got %+v, want single design stage", gotNil)
	}
	wantGotNilScope := []string{"tools/tillr-view/server.go", "docs/design/", "docs/tillr/roadmap.md"}
	if !slices.Equal(gotNil.Stages[0].WriteScope.Paths, wantGotNilScope) {
		t.Fatalf("nil-base promoted work write scope = %v, want %v", gotNil.Stages[0].WriteScope.Paths, wantGotNilScope)
	}
	if gotNilScope := withPrincipleZeroDesignScope(nil, DeliveryDecision{Kind: "repo", WritePaths: []string{"tools/x.go"}}, []string{"docs/custom/roadmap.md"}); gotNilScope != nil {
		t.Fatalf("nil workflow must remain nil, got %+v", gotNilScope)
	}
	// Tactical fix stays on build.
	gotFix := PlanDeliveryWithPrincipleZero(recorded(), "single-worker@v1", "item-request-fix", "build",
		DeliveryDecision{Kind: "repo", WritePaths: []string{"tools/tillr-item/item/sync.go"}},
		nil, nil, "single-worker@v1", nil, true, false, false,
		PrincipleZeroMeta{Title: "fix: nil pointer", Category: "fix", IntakeSource: "request"})
	if gotFix == nil || gotFix.Stages[len(gotFix.Stages)-1].Seat != "build" {
		t.Fatalf("tactical fix request: got %+v, want seat=build", gotFix)
	}
	fixWork := gotFix.Stages[len(gotFix.Stages)-1]
	if len(fixWork.WriteScope.Paths) != 0 {
		t.Fatalf("ordinary build write scope widened: %v", fixWork.WriteScope.Paths)
	}
	// Doc-only WritePaths stored as category=feature at filing time stays on build (not promoted as code feature).
	gotDoc := ApplyPrincipleZeroClassifyGate(recorded(), "item-request-doc", "build", "single-worker@v1",
		DeliveryDecision{Kind: "repo", WritePaths: []string{"docs/reference/sync.md"}},
		nil, true, false,
		PrincipleZeroMeta{Title: "Update sync reference", Category: "feature", IntakeSource: "request"})
	if gotDoc == nil || gotDoc.Stages[len(gotDoc.Stages)-1].Seat != "build" {
		t.Fatalf("doc-only request: got %+v, want seat=build", gotDoc)
	}
	// Mechanic filing stays on build.
	gotMech := ApplyPrincipleZeroClassifyGate(recorded(), "item-request-mech", "build", "single-worker@v1",
		DeliveryDecision{Kind: "repo", WritePaths: []string{"tools/tillr-drain/drain/loop.go", "tools/tillr-item/item/sync.go"}},
		nil, true, false,
		PrincipleZeroMeta{Title: "Repair cross-package breakage", Category: "feature", IntakeSource: "request", FiledBy: "mechanic"})
	if gotMech == nil || gotMech.Stages[len(gotMech.Stages)-1].Seat != "build" {
		t.Fatalf("mechanic request: got %+v, want seat=build", gotMech)
	}
	// Alert-route filing stays on build even if stored category=feature or multi-package WritePaths.
	gotAlert := ApplyPrincipleZeroClassifyGate(recorded(), "item-request-alert1", "build", "single-worker@v1",
		DeliveryDecision{Kind: "repo", WritePaths: []string{"tools/tillr-drain/internal/alertroute/route.go", "tools/tillr-watch/rules/drain.toml"}},
		nil, true, false,
		PrincipleZeroMeta{
			Title:        "Investigate resolved watch alert from rule drain-run-failed",
			Category:     "feature",
			IntakeSource: "request",
			FiledBy:      "tillr-alert-route",
		})
	if gotAlert == nil || gotAlert.Stages[len(gotAlert.Stages)-1].Seat != "build" {
		t.Fatalf("alert-route request: got %+v, want seat=build", gotAlert)
	}
}
