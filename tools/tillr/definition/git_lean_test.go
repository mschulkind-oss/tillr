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
