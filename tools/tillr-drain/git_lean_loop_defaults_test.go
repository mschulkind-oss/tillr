package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGitLeanLoopCheckDefaultsHookPrograms(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)

	raw, err := os.ReadFile("../../config/tillr/charters/git-lean/definition.json")
	if err != nil {
		t.Fatalf("read git-lean definition: %v", err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		s.Close()
		t.Fatalf("definition.Set(%s): %v", definition.GitLeanName, err)
	}
	s.Close()

	code, out := invoke(t,
		"loop", "--check",
		"--root", root,
		"--store", storePath,
		"--item-bin", itemStub,
		"--brief-template", filepath.Join(root, "brief.md"),
	)
	if code != 0 {
		t.Fatalf("loop --check on %s store without --gate/--land/--verdict exited %d, want 0:\n%s", definition.GitLeanName, code, out)
	}
	text := string(out)
	for _, want := range []string{
		`configured "tillr-loop gate"`,
		`configured "tillr-loop land"`,
		`configured "tillr-loop verdict"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in loop --check output:\n%s", want, text)
		}
	}
}
