package item

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCompanionPlanMissingPathValidation(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")
	mustWrite("tools/existing/keep.go", "package existing\n")
	mustWrite("tools/sub/nested/deep.go", "package nested\n")

	// Missing path in inline span, link, and - **Paths:**, deduplicated per (task, path),
	// while ignoring Verify, Waits on questions, fenced blocks, URLs, globs, refs/...,
	// domain-prefixed module paths, and suffix-matched shorthands.
	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Check existing and missing paths
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/existing/keep.go`"+`, `+"`tools/missing/from-paths.go`"+`
- **Verify:** `+"`go test ./tools/nonexistent/verify.go`"+`
- **Waits on questions:** `+"`docs/design/missing-question.md#OQ-1`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/existing/keep.go`"+` and `+"`tools/missing/from-paths.go`"+` and `+"`tools/missing/from-c1.go:42`"+`.
  - **c2:** See [missing link](../missing/from-link.md#anchor) and shorthand `+"`nested/deep.go`"+`, ignore `+"`https://example.com/a/b`"+`, `+"`github.com/org/repo/pkg`"+`, `+"`refs/heads/main`"+`, `+"`tools/*/glob.go`"+`, and `+"`/api/v1/route`"+`.

`+"```go\n// tools/missing/in-fence.go\n```"+`
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 3 {
		t.Fatalf("findings = %d (%+v), want 3 deduplicated missing-path findings", len(report.Findings), report.Findings)
	}
	wantPaths := []string{
		"tools/missing/from-paths.go",
		"tools/missing/from-c1.go",
		"docs/missing/from-link.md",
	}
	for i, want := range wantPaths {
		f := report.Findings[i]
		if f.Rule != ruleTaskMissingPath {
			t.Errorf("finding[%d].Rule = %q, want %q", i, f.Rule, ruleTaskMissingPath)
		}
		if f.Path != want {
			t.Errorf("finding[%d].Path = %q, want %q", i, f.Path, want)
		}
		if f.File != planRel || f.Heading != "Task t1: Check existing and missing paths" || f.ItemID != "item-topic-t1" || f.Line <= 0 {
			t.Errorf("finding[%d] metadata unexpected: %+v", i, f)
		}
	}
}

func TestCompanionPlanCreationsAndTransitiveAfter(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")

	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Create base files
- **After:** none
- **Seat:** build
- **Creates:** `+"`tools/newpkg/`"+`, `+"`tools/created-explicit.go`"+`
- **Paths:** `+"`tools/annotated-new.go`"+` (new)
- **Criteria:**
  - **c1:** Create `+"`tools/prose-created.go`"+` and `+"`tools/newpkg/sub.go`"+`.

### Task t2: Middle step
- **After:** t1
- **Seat:** build
- **Criteria:**
  - **c1:** Wire `+"`tools/created-explicit.go`"+`.

### Task t3: Consume transitive predecessor creations
- **After:** t2
- **Seat:** build
- **Criteria:**
  - **c1:** Import `+"`tools/newpkg/another.go`"+`, `+"`tools/annotated-new.go`"+`, and `+"`tools/prose-created.go`"+`.

### Task t4: Cancelled task with missing path
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/does-not-exist.go`"+`
- **Cancelled by ruling:** `+"`docs/design/topic.md#D-1`"+` — superseded
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want 0", report.Findings)
	}
}

func TestCompanionPlanCreatedFileDoesNotMaskUnrelatedMissingFilesUnderParentDir(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")
	mustWrite("tools/existing/keep.go", "package existing\n")

	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Create one file and reference a missing sibling
- **After:** none
- **Seat:** build
- **Creates:** `+"`tools/existing/new.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/removed/gone.go`"+` and check `+"`tools/existing/`"+`.

### Task t2: Downstream task referencing unrelated missing file
- **After:** t1
- **Seat:** build
- **Criteria:**
  - **c1:** Update `+"`tools/completely/missing.go`"+`.
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 2 {
		t.Fatalf("findings = %+v, want 2 missing-path findings", report.Findings)
	}
	if report.Findings[0].ItemID != "item-topic-t1" || report.Findings[0].Path != "tools/removed/gone.go" {
		t.Errorf("finding[0] = %+v, want item-topic-t1 tools/removed/gone.go", report.Findings[0])
	}
	if report.Findings[1].ItemID != "item-topic-t2" || report.Findings[1].Path != "tools/completely/missing.go" {
		t.Errorf("finding[1] = %+v, want item-topic-t2 tools/completely/missing.go", report.Findings[1])
	}
}

func TestCompanionPlanSkipsNonDecidedStagesAndFinishedIDs(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")

	for _, stage := range []string{"SKETCH", "DESIGN", "BUILT", "GRADUATED", "SUPERSEDED"} {
		planRel := "docs/design/topic-plan.md"
		mustWrite(planRel, "---\ntitle: Topic Plan\nstage: "+stage+"\nplanning-actions: none\ndepends-on:\n  - topic.md\n---\n## Tasks\n\n### Task t1: Missing\n- **After:** none\n- **Seat:** build\n- **Paths:** `tools/nonexistent.go`\n- **Criteria:**\n  - **c1:** Use `tools/nonexistent.go`.\n")
		report, err := CheckCompanionPlan(dir, planRel)
		if err != nil {
			t.Fatalf("stage %s: %v", stage, err)
		}
		if len(report.Findings) != 0 {
			t.Fatalf("stage %s: findings = %+v, want 0", stage, report.Findings)
		}
	}

	// DECIDED plan with FinishedIDs skips finished task, and AddedPaths overlays candidate additions.
	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Already finished
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/removed-later.go`"+`
- **Criteria:**
  - **c1:** Check `+"`tools/removed-later.go`"+`.

### Task t2: Candidate added file
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Check `+"`tools/added-in-candidate.go`"+`.
`)
	report, err := CheckCompanionPlanWithOptions(dir, planRel, CheckPlanOptions{
		AddedPaths:  []string{"tools/added-in-candidate.go"},
		FinishedIDs: map[string]bool{"item-topic-t1": true},
	})
	if err != nil {
		t.Fatalf("CheckCompanionPlanWithOptions: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want 0", report.Findings)
	}
}

func TestCompanionPlanTrunkRefOption(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-b", "main")
	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")
	mustWrite("tools/live.go", "package tools\n")
	git("add", ".")
	git("commit", "-m", "trunk base")

	// Delete tools/live.go on main (simulating trunk moving ahead), while candidate branch still has it.
	git("checkout", "-b", "candidate")
	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Reference trunk file
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Update `+"`tools/live.go`"+`.
`)
	git("add", ".")
	git("commit", "-m", "add plan")

	git("checkout", "main")
	git("rm", "tools/live.go")
	git("commit", "-m", "remove live.go on main")

	git("checkout", "candidate")
	// Against HEAD (candidate), tools/live.go exists.
	reportHead, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan HEAD: %v", err)
	}
	if len(reportHead.Findings) != 0 {
		t.Fatalf("HEAD findings = %+v, want 0", reportHead.Findings)
	}

	// Against --trunk main, tools/live.go is missing!
	reportTrunk, err := CheckCompanionPlanWithOptions(dir, planRel, CheckPlanOptions{TrunkRef: "main"})
	if err != nil {
		t.Fatalf("CheckCompanionPlanWithOptions main: %v", err)
	}
	if len(reportTrunk.Findings) != 1 || reportTrunk.Findings[0].Rule != ruleTaskMissingPath || reportTrunk.Findings[0].Path != "tools/live.go" {
		t.Fatalf("trunk findings = %+v, want 1 plan-task-missing-path for tools/live.go", reportTrunk.Findings)
	}
}

func TestCompanionPlanIgnoresParentheticalProseAndBareSymbols(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")
	mustWrite("internal/packload/patchedtrees.go", "package packload\n")
	mustWrite("internal/host/cli.go", "package host\n")

	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Ignore parenthetical prose and bare Go symbols
- **After:** none
- **Seat:** build
- **Paths:** `+"`internal/packload/patchedtrees.go`"+` (`+"`loadPatchedTrees`"+`, `+"`mergePatchedTrees`"+`, `+"`applyOverlay`"+`), `+"`internal/host/cli.go`"+` (and its fake host CLI testdata, if any)
- **Writes:**
  - `+"`internal/packload/patchedtrees.go`"+` (`+"`Config.Load`"+`, `+"`Validate`"+`)
  - (and its fake host CLI testdata, if any)
  - `+"`BareSymbol`"+`, prose word
- **Criteria:**
  - **c1:** Update `+"`internal/packload/patchedtrees.go`"+` (`+"`loadPatchedTrees`"+`, `+"`mergePatchedTrees`"+`) and `+"`internal/host/cli.go`"+` (and its fake host CLI testdata, if any, e.g. `+"`testdata/fake-cli/fixture.json`"+`).
  - **c2:** Also touch `+"`internal/missing/real.go`"+`.
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("findings = %d (%+v), want 1 finding for internal/missing/real.go only", len(report.Findings), report.Findings)
	}
	if report.Findings[0].Rule != ruleTaskMissingPath || report.Findings[0].Path != "internal/missing/real.go" {
		t.Fatalf("finding[0] = %+v, want plan-task-missing-path for internal/missing/real.go", report.Findings[0])
	}
}

func TestCompanionPlanStripsLineRangeSuffixes(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")
	mustWrite("internal/packload/patchedtrees.go", "package packload\n")

	planRel := "docs/design/topic-plan.md"
	mustWrite(planRel, `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task t1: Strip line-range suffixes before trunk lookup
- **After:** none
- **Seat:** build
- **Paths:** `+"`internal/packload/patchedtrees.go:229-256`"+`
- **Criteria:**
  - **c1:** Refactor `+"`internal/packload/patchedtrees.go:229-256`"+` and `+"`internal/packload/patchedtrees.go:42`"+`.
  - **c2:** Check missing range `+"`internal/packload/missing.go:229-256`"+`.
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 1 {
		t.Fatalf("findings = %d (%+v), want 1 finding for internal/packload/missing.go", len(report.Findings), report.Findings)
	}
	if report.Findings[0].Rule != ruleTaskMissingPath || report.Findings[0].Path != "internal/packload/missing.go" {
		t.Fatalf("finding[0] = %+v, want plan-task-missing-path for internal/packload/missing.go", report.Findings[0])
	}
}
