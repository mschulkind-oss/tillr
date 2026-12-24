package reviewrules

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

// TestImplementationPlanRulebook proves the built-in implementation-plan-style rulebook
// (OQ-RJ5, Option A) matches companion plans and only them, and never routes a plan to
// design-document-style (D-RJ1).
func TestImplementationPlanRulebook(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	books, err := LoadLayered(root, "")
	if err != nil {
		t.Fatal(err)
	}
	var plan Rulebook
	for _, b := range books {
		if b.ID == ImplementationPlanStyleID {
			plan = b
		}
	}
	if plan.Origin != OriginBuiltin || plan.RepairActor != "designer" {
		t.Fatalf("implementation-plan-style = %+v", plan)
	}
	for _, src := range []string{"implementation-plan", "tillr-prose-style"} {
		if !containsFold(plan.Sources, src) {
			t.Errorf("implementation-plan-style sources %v lack %s", plan.Sources, src)
		}
	}
	if !containsFold(plan.Include, "docs/design/*-plan.md") {
		t.Fatalf("implementation-plan-style include = %v", plan.Include)
	}

	// Clean and faulted specimens both route to this policy alone, at both commit points.
	// The fault sits in the text a reader quotes; routing depends only on path and stage.
	for kind, fault := range map[string]string{"clean": "", "faulted": "line 42"} {
		body := readSpecimen(t, ImplementationPlanStyleID, kind+".md")
		if fault != "" && !strings.Contains(body, fault) {
			t.Errorf("%s: fault marker %q is missing", kind, fault)
		}
		if fault == "" && strings.Contains(body, "line 42") {
			t.Errorf("%s: contains the faulted marker", kind)
		}
		for _, stage := range []string{StageEarlyCut, StageFinalMerge} {
			p := "docs/design/specimen-" + kind + "-plan.md"
			got := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: stage, Files: []FileChange{{Path: p, After: body}}})
			if !reflect.DeepEqual(matchedIDs(got), []string{ImplementationPlanStyleID}) {
				t.Errorf("%s at %s matched %v, want only %s", kind, stage, matchedIDs(got), ImplementationPlanStyleID)
			}
		}
	}

	// In a mixed commit, the plan joins the one run under its own policy and design-document-style
	// covers only the live design.
	mixed := ClassifyCandidate(books, settings.Review{}, Candidate{Stage: StageEarlyCut, Files: []FileChange{
		{Path: "docs/design/topic-plan.md", After: readSpecimen(t, ImplementationPlanStyleID, "clean.md")},
		{Path: "docs/design/topic.md", After: doc("DESIGN", "# Topic\n")},
	}})
	if got := matchedFilesFor(mixed, ImplementationPlanStyleID); !reflect.DeepEqual(got, []string{"docs/design/topic-plan.md"}) {
		t.Fatalf("implementation-plan-style files = %v", got)
	}
	if got := matchedFilesFor(mixed, DesignDocumentStyleID); !reflect.DeepEqual(got, []string{"docs/design/topic.md"}) {
		t.Fatalf("design-document-style files = %v, want only the live design", got)
	}

	// The built-in policy is overridable: a repository rulebook with the same id replaces it.
	repo := repoWith(t, map[string]string{
		"config/tillr/compliance/implementation-plan-style.toml": `id = "implementation-plan-style"
summary = "Repository plan style."
include = ["docs/design/*-plan.md"]
rules = [{ id = "local", text = "Plans name their design." }]
`,
	})
	overridden, err := LoadLayered(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range overridden {
		if b.ID == ImplementationPlanStyleID {
			found = true
			if b.Origin != OriginRepository {
				t.Fatalf("repository rulebook did not override the built-in: %+v", b)
			}
		}
	}
	if !found {
		t.Fatal("implementation-plan-style missing after the repository override")
	}
}

// matchedFilesFor returns the files a classification sends to one policy.
func matchedFilesFor(c Classification, id string) []string {
	for _, m := range c.Rulebooks {
		if m.Rulebook.ID == id {
			return m.Files
		}
	}
	return nil
}
