package stager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestBriefLeftUndoneRuleGating(t *testing.T) {
	t.Parallel()
	tpl := filepath.Join(t.TempDir(), "brief-template.md")
	const templateBody = `# {{ITEM_ID}} — {{TITLE}}

## Header

- **Item:** {{ITEM_ID}}
- **Run:** {{RUN_ID}}
- **Backend:** {{BACKEND}}
- **Base sha:** {{BASE_SHA}}
- **Target:** {{TARGET}} ({{TARGET_KIND}})
- **Date:** {{DATE}}
- **Timeout:** {{TIMEOUT_SECONDS}}

## Task

{{TASK}}

{{CRITERION_1}}

## Scope and boundaries

{{OUT_OF_FENCE_PATHS}}

## Seats

{{SEAT_LINES}}

## Settled decisions

{{SETTLED}}

## Facts carried

{{FACTS}}

## Method

{{METHOD}}

## Verification commands

{{VERIFICATION}}

## Report shape

The only other ending is an **obstacle**:

Never run git checkout -- .

{{LEFT_UNDONE_RULE}}

Your final message on success is just RESULT: done.
`
	if err := os.WriteFile(tpl, []byte(templateBody), 0o644); err != nil {
		t.Fatal(err)
	}
	baseValues := func(filedRequest bool) BriefValues {
		return BriefValues{
			{Placeholder: "ITEM_ID", Text: "item-test"},
			{Placeholder: "TITLE", Text: "Test title"},
			{Placeholder: "TASK", Text: "Test task"},
			{Placeholder: "CRITERION_1", Text: "1. Criterion one."},
			{Placeholder: "RUN_ID", Text: "run-test"},
			{Placeholder: "BACKEND", Text: "fixture"},
			{Placeholder: "SEAT_LINES", Text: "- `build`"},
			{Placeholder: "BASE_SHA", Text: strings.Repeat("a", 40)},
			{Placeholder: "TARGET", Text: "/tmp/lane/worktree"},
			{Placeholder: "TARGET_KIND", Text: "lane worktree"},
			{Placeholder: "DATE", Text: "2026-12-08"},
			{Placeholder: "TIMEOUT_SECONDS", Text: "none"},
			{Placeholder: "OUT_OF_FENCE_PATHS", Text: OutOfFence("/tmp/durable")},
			{Placeholder: "LEFT_UNDONE_RULE", Text: LeftUndoneRuleFor(filedRequest)},
			{Placeholder: "SETTLED", Text: "None recorded."},
			{Placeholder: "FACTS", Text: "None carried."},
			{Placeholder: "METHOD", Text: "None."},
			{Placeholder: "VERIFICATION", Text: "None."},
		}
	}
	for _, capability := range []string{run.EndingFooter, run.EndingCallSuspends} {
		generated, err := RenderBriefWithEnding(tpl, "item-test", baseValues(false), capability)
		if err != nil {
			t.Fatalf("RenderBriefWithEnding(%s, filed=false): %v", capability, err)
		}
		if strings.Contains(generated, "LEFT-UNDONE:") {
			t.Fatalf("%s: generated item brief unexpectedly contains LEFT-UNDONE:\n%s", capability, generated)
		}
		filed, err := RenderBriefWithEnding(tpl, "item-test", baseValues(true), capability)
		if err != nil {
			t.Fatalf("RenderBriefWithEnding(%s, filed=true): %v", capability, err)
		}
		if !strings.Contains(filed, "LEFT-UNDONE:") {
			t.Fatalf("%s: filed request brief omits LEFT-UNDONE:\n%s", capability, filed)
		}
	}
}

func TestLeftUndoneBriefRuleNamesFilerCriteria(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"filer criterion", "`c1`", "`c4`", "quote", "amendment"} {
		if !strings.Contains(LeftUndoneBriefRule, want) {
			t.Fatalf("LeftUndoneBriefRule = %q, want it to mention %q", LeftUndoneBriefRule, want)
		}
	}
}
