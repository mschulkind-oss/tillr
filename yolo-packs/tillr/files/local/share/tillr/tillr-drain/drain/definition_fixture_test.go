package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// installWorkflowDefinition stores a copy of the git-lean charter under another name, so the
// planner runs the filing-read path, which git-lean skips by design, in a fixture.
func installWorkflowDefinition(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	def, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	def.Name = "fixture-workflow"
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := definition.SetTx(context.Background(), tx, raw)
		return err
	})
}

// questionGatedFixtureDefinition is git-lean with the design-document and design-questions
// prerequisites that the document and question holds need; git-lean declares only owner-clean.
// It mirrors questionGatedDefinition, which lives in the external drain_test package.
func questionGatedFixtureDefinition(t *testing.T) definition.Definition {
	t.Helper()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument, definition.PrerequisiteDesignQuestions, definition.PrerequisiteOwnerClean}
	return d
}

// installQuestionGatedDefinition makes the question-gated definition the fixture's active one.
func installQuestionGatedDefinition(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	raw, err := json.Marshal(questionGatedFixtureDefinition(t))
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := definition.SetTx(context.Background(), tx, raw)
		return err
	})
}

// installDocumentPathsDefinition makes the question-gated definition, with docs/**/*.md
// as its document paths, the fixture's active one.
func installDocumentPathsDefinition(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	def := questionGatedFixtureDefinition(t)
	def.DocumentPaths = []string{"docs/**/*.md"}
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := definition.SetTx(context.Background(), tx, raw)
		return err
	})
}
