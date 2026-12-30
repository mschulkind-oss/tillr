package main_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGitLeanLoopCheckDefaultsHookPrograms(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)

	// Inline copy of config/tillr/charters/git-lean/definition.json: the gate's
	// Landlock sandbox denies reading ../../config from this package at runtime.
	raw := []byte(`{
  "definition": "git-lean",
  "version": 1,
  "states": [
    "not-started",
    "blocked",
    "in-queue",
    "landed",
    "resolved-elsewhere",
    "closed"
  ],
  "ready": "in-queue",
  "blocked": "blocked",
  "closed": "closed",
  "finished": [
    "landed",
    "resolved-elsewhere",
    "closed"
  ],
  "transitions": [
    {"from": "not-started", "to": "blocked"},
    {"from": "not-started", "to": "in-queue"},
    {"from": "not-started", "to": "landed"},
    {"from": "not-started", "to": "resolved-elsewhere"},
    {"from": "not-started", "to": "closed"},
    {"from": "blocked", "to": "not-started"},
    {"from": "blocked", "to": "in-queue"},
    {"from": "blocked", "to": "landed"},
    {"from": "blocked", "to": "resolved-elsewhere"},
    {"from": "blocked", "to": "closed"},
    {"from": "in-queue", "to": "not-started"},
    {"from": "in-queue", "to": "blocked"},
    {"from": "in-queue", "to": "landed"},
    {"from": "in-queue", "to": "resolved-elsewhere"},
    {"from": "in-queue", "to": "closed"},
    {"from": "landed", "to": "in-queue"},
    {"from": "resolved-elsewhere", "to": "in-queue"},
    {"from": "closed", "to": "not-started"},
    {"from": "closed", "to": "blocked"},
    {"from": "closed", "to": "in-queue"}
  ],
  "prerequisites": ["owner-clean"],
  "completes": "landing",
  "retention": "keep",
  "brief_template": "config/tillr/charters/git-lean/brief-template.md",
  "hooks": null
}`)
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

func TestLoopCheckDefaultsAdaptersAndRejectsBareBinaries(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defJSON := `{"definition":"custom-build","version":1,"states":["not-started","blocked","in-queue","landed","resolved-elsewhere","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["landed","resolved-elsewhere","closed"],"transitions":[{"from":"in-queue","to":"landed"}],"prerequisites":[],"completes":"landing","brief_template":"brief.md","hooks":null}`
	if _, err := definition.Set(context.Background(), s, []byte(defJSON)); err != nil {
		s.Close()
		t.Fatalf("definition.Set: %v", err)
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
		t.Fatalf("loop --check without --gate/--land/--verdict exited %d, want 0:\n%s", code, out)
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

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "bare tillr-gate", args: []string{"--gate", "tillr-gate"}},
		{name: "bare tillr-land", args: []string{"--land", "tillr-land"}},
		{name: "bare tillr-item", args: []string{"--verdict", "tillr-item verdict"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{
				"loop", "--check",
				"--root", root,
				"--store", storePath,
				"--item-bin", itemStub,
				"--brief-template", filepath.Join(root, "brief.md"),
			}, tc.args...)
			code, out := invoke(t, args...)
			if code != 2 {
				t.Fatalf("loop --check with %v exited %d, want 2:\n%s", tc.args, code, out)
			}
			if !strings.Contains(string(out), "tillr-loop") {
				t.Fatalf("expected tillr-loop guidance in output:\n%s", out)
			}
		})
	}
}
