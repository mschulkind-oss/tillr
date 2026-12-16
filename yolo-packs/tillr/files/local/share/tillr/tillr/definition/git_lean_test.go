package definition_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGitLeanShippedDefinition(t *testing.T) {
	content, err := os.ReadFile("../../../config/tillr/charters/git-lean/definition.json")
	if err != nil {
		t.Fatalf("read shipped git-lean definition: %v", err)
	}

	got, err := definition.Read(bytes.NewReader(content))
	if err != nil {
		t.Fatalf("read shipped git-lean definition: %v", err)
	}
	if got.Name != "git-lean" {
		t.Errorf("Name = %q, want git-lean", got.Name)
	}
	wantStates := []string{"not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed"}
	if !reflect.DeepEqual(got.States, wantStates) {
		t.Errorf("States = %v, want %v", got.States, wantStates)
	}
	wantFinished := []string{"landed", "resolved-elsewhere", "closed"}
	if !reflect.DeepEqual(got.Finished, wantFinished) {
		t.Errorf("Finished = %v, want %v", got.Finished, wantFinished)
	}
	if got.Completes != "landing" {
		t.Errorf("Completes = %q, want landing", got.Completes)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("Validate shipped git-lean definition: %v", err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()
	if _, err := definition.Set(ctx, s, content); err != nil {
		t.Fatalf("store shipped git-lean definition: %v", err)
	}
	record, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatalf("read stored git-lean definition: %v", err)
	}
	if record.Name != "git-lean" || record.Default {
		t.Errorf("stored definition metadata = name %q, default %t; want git-lean, false", record.Name, record.Default)
	}
}

func TestGitLeanDefinitionValidationRejectsUndeclaredTransitionTarget(t *testing.T) {
	content, err := os.ReadFile("../../../config/tillr/charters/git-lean/definition.json")
	if err != nil {
		t.Fatalf("read shipped git-lean definition: %v", err)
	}
	got, err := definition.Read(bytes.NewReader(content))
	if err != nil {
		t.Fatalf("read shipped git-lean definition: %v", err)
	}

	mutated := got
	mutated.Transitions = append([]definition.Transition(nil), got.Transitions...)
	mutated.Transitions[0].To = "undeclared"
	err = mutated.Validate()
	if err == nil || !strings.Contains(err.Error(), "transitions[0].to: undeclared state \"undeclared\"") {
		t.Fatalf("Validate mutated transition = %v, want descriptive undeclared-target error", err)
	}
}

func TestGitLeanEmbeddedMatchesConfig(t *testing.T) {
	configDir := filepath.Join("..", "..", "..", "config", "tillr", "charters", "git-lean")

	if !definition.IsBuiltin(definition.GitLeanName) || !definition.IsBuiltin(definition.GitLandingName) {
		t.Fatalf("expected %q and %q to be built-in charters", definition.GitLandingName, definition.GitLeanName)
	}
	if definition.IsBuiltin("unknown-charter") {
		t.Fatalf("unexpected built-in match for unknown-charter")
	}

	gotDef, err := definition.GitLean()
	if err != nil {
		t.Fatalf("definition.GitLean(): %v", err)
	}
	if gotDef.Name != definition.GitLeanName {
		t.Fatalf("GitLean().Name = %q, want %q", gotDef.Name, definition.GitLeanName)
	}

	// definition.json drift check
	wantDefBytes, err := os.ReadFile(filepath.Join(configDir, "definition.json"))
	if err != nil {
		t.Fatalf("read config definition.json: %v", err)
	}
	gotDefBytes, ok := definition.BuiltinDefinitionBytes(definition.GitLeanName)
	if !ok {
		t.Fatalf("BuiltinDefinitionBytes(%q) returned false", definition.GitLeanName)
	}
	if !bytes.Equal(gotDefBytes, wantDefBytes) {
		t.Fatalf("embedded git-lean definition.json drifted from %s", filepath.Join(configDir, "definition.json"))
	}

	// brief-template.md drift check
	wantBriefBytes, err := os.ReadFile(filepath.Join(configDir, "brief-template.md"))
	if err != nil {
		t.Fatalf("read config brief-template.md: %v", err)
	}
	gotBriefBytes, ok := definition.BuiltinBriefTemplate(definition.GitLeanName)
	if !ok {
		t.Fatalf("BuiltinBriefTemplate(%q) returned false", definition.GitLeanName)
	}
	if !bytes.Equal(gotBriefBytes, wantBriefBytes) {
		t.Fatalf("embedded git-lean brief-template.md drifted from %s", filepath.Join(configDir, "brief-template.md"))
	}

	// workflows/*.json drift check (both set equality and byte-for-byte equality)
	wfEntries, err := os.ReadDir(filepath.Join(configDir, "workflows"))
	if err != nil {
		t.Fatalf("read config workflows dir: %v", err)
	}
	var wantRefs []string
	for _, entry := range wfEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		ref := strings.TrimSuffix(entry.Name(), ".json")
		wantRefs = append(wantRefs, ref)
		wantWF, err := os.ReadFile(filepath.Join(configDir, "workflows", entry.Name()))
		if err != nil {
			t.Fatalf("read config workflow %s: %v", entry.Name(), err)
		}
		gotWF, ok := definition.BuiltinWorkflow(definition.GitLeanName, ref)
		if !ok {
			t.Fatalf("BuiltinWorkflow(%q, %q) returned false", definition.GitLeanName, ref)
		}
		if !bytes.Equal(gotWF, wantWF) {
			t.Fatalf("embedded git-lean workflow %s drifted from config/tillr/charters/git-lean/workflows/%s", entry.Name(), entry.Name())
		}
	}
	gotRefs, ok := definition.BuiltinWorkflowNames(definition.GitLeanName)
	if !ok {
		t.Fatalf("BuiltinWorkflowNames(%q) returned false", definition.GitLeanName)
	}
	if !reflect.DeepEqual(gotRefs, wantRefs) {
		t.Fatalf("BuiltinWorkflowNames(%q) = %v, want %v", definition.GitLeanName, gotRefs, wantRefs)
	}

	// Materialized file helpers return regular files matching embedded bytes.
	briefFile, ok, err := definition.BuiltinBriefTemplateFile(definition.GitLeanName)
	if err != nil || !ok {
		t.Fatalf("BuiltinBriefTemplateFile(%q) = (%q, %v, %v)", definition.GitLeanName, briefFile, ok, err)
	}
	if matBrief, err := os.ReadFile(briefFile); err != nil || !bytes.Equal(matBrief, wantBriefBytes) {
		t.Fatalf("materialized brief template mismatch: err=%v", err)
	}
	for _, ref := range wantRefs {
		wfFile, ok, err := definition.BuiltinWorkflowFile(definition.GitLeanName, ref)
		if err != nil || !ok {
			t.Fatalf("BuiltinWorkflowFile(%q, %q) = (%q, %v, %v)", definition.GitLeanName, ref, wfFile, ok, err)
		}
		if filepath.Base(wfFile) != ref+".json" {
			t.Fatalf("materialized workflow base = %q, want %q", filepath.Base(wfFile), ref+".json")
		}
	}
}
