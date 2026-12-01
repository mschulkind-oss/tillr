package item_test

import (
	"github.com/mschulkind-oss/tillr-item/item"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefinitionBodySelectsOnlyItsSection(t *testing.T) {
	root := scratch(t)
	doc := "# Document\n## Other\nnot ours\n## The item\nbody\n```md\n## Not a heading\n```\n### Child\nchild body\n## Next\nnot ours either\n"
	if err := os.WriteFile(filepath.Join(root, "doc.md"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := item.DefinitionBody(root, "doc.md#the-item", "item-a")
	if err != nil || !strings.Contains(body, "child body") || strings.Contains(body, "not ours") || !strings.Contains(body, "Not a heading") {
		t.Fatalf("body %q, err %v", body, err)
	}
	whole, err := item.DefinitionBody(root, "doc.md", "item-a")
	if err != nil || whole != doc {
		t.Fatalf("whole file %q %v", whole, err)
	}
	missing, err := item.DefinitionBody(root, "missing.md#anchor", "item-a")
	if err != nil || !strings.Contains(missing, "source missing") {
		t.Fatalf("missing %q %v", missing, err)
	}
	missing, err = item.DefinitionBody(root, "doc.md#absent", "item-a")
	if err != nil || !strings.Contains(missing, "anchor missing") {
		t.Fatalf("anchor %q %v", missing, err)
	}
}

func TestDefinitionBlockExistsRecognizesCompanionPlanTasks(t *testing.T) {
	plan := `---
title: Foo plan
stage: DECIDED
planning-actions: none
depends-on:
  - foo.md
---

## Overview

` + "```md\n## Tasks\n### Task fenced: Should be ignored\n```" + `

### Task outside: Outside tasks section

## Tasks

### Task t1: Build it

- **Seat:** build
- **Criteria:**
  - **c1:** done

### Task t2: Custom ID task

- **ID:** item-custom-t2
- **Seat:** build
- **Criteria:**
  - **c1:** done
`
	if !item.DefinitionBlockExists("docs/design/foo-plan.md", "item-foo-t1", []byte(plan)) {
		t.Fatal("expected item-foo-t1 to exist in companion plan")
	}
	if !item.DefinitionBlockExists("docs/design/foo-plan.md", "item-custom-t2", []byte(plan)) {
		t.Fatal("expected explicit ID item-custom-t2 to exist in companion plan")
	}
	if item.DefinitionBlockExists("docs/design/foo-plan.md", "item-foo-t2", []byte(plan)) {
		t.Fatal("expected overridden default ID item-foo-t2 not to match")
	}
	if item.DefinitionBlockExists("docs/design/foo-plan.md", "item-foo-fenced", []byte(plan)) {
		t.Fatal("expected fenced task heading not to match")
	}
	if item.DefinitionBlockExists("docs/design/foo-plan.md", "item-foo-outside", []byte(plan)) {
		t.Fatal("expected task heading outside ## Tasks not to match")
	}
	if item.DefinitionBlockExists("docs/design/foo-plan.md", "item-foo-missing", []byte(plan)) {
		t.Fatal("expected absent task not to match")
	}
	if item.DefinitionBlockExists("docs/design/foo.md", "item-foo-t1", []byte(plan)) {
		t.Fatal("expected non-plan document not to match task headings")
	}
}
