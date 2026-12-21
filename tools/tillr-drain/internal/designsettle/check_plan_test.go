package designsettle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateCompanionPlans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("creates DECIDED plan referencing uncreated paths allowed", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "tools/existing.go", "package tools\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Add new package without Creates
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/newpkg/proxy.go`"+`
- **Criteria:**
  - **c1:** Implement `+"`tools/newpkg/proxy.go`"+`.
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty (uncreated paths must not trigger a fence refusal)", got)
		}
	})

	t.Run("creates DECIDED plan with invalid task refused", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		base := commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-invalid") {
			t.Fatalf("got = %q, want plan-task-invalid", got)
		}
	})

	t.Run("promotes SKETCH plan with invalid task to DECIDED refused", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: SKETCH
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`)
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-invalid") {
			t.Fatalf("got = %q, want plan-task-invalid", got)
		}
	})

	t.Run("skips Design stamped at-only refresh on DECIDED plan", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
**Design stamped at:** `+"`1111111111111111111111111111111111111111`"+`

## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`)
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
**Design stamped at:** `+"`2222222222222222222222222222222222222222`"+`

## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty for Design-stamped-at-only refresh", got)
		}
	})
}

func TestValidateCompanionPlansAllowsGraduationDeletingCompanionPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, _ := initGitRepo(t)
	base := commitFile(t, dir, "docs/design/example.md", "---\nstage: DECIDED\n---\n# Example\n")
	base = commitFile(t, dir, "docs/design/example-plan.md", "---\nstage: DECIDED\nplanning-actions: none\ndepends-on: [example.md]\n---\n## Tasks\n\n### Task s1: Broken after graduation\n- **Seat:** build\n- **After:** none\n")
	if _, err := testGitRunner(ctx, dir, "rm", "docs/design/example.md", "docs/design/example-plan.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := testGitRunner(ctx, dir, "commit", "-m", "graduate documents"); err != nil {
		t.Fatal(err)
	}
	head, err := testGitRunner(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ValidateCompanionPlans(ctx, dir, strings.TrimSpace(base), strings.TrimSpace(head), testGitRunner)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("deleted companion plan was validated: %q", got)
	}
}

func TestValidateCompanionPlansAcceptsGraduatedPlanRetargetedFromDeletedDesign(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, _ := initGitRepo(t)
	base := commitFile(t, dir, "docs/design/example.md", "---\nstage: DECIDED\n---\n# Example\n")
	commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Build example
- **Seat:** build
- **After:** none
- **Criteria:**
  - **c1:** Example builds.
`)
	base = commitFile(t, dir, "docs/reference/example/README.md", "---\nstage: CURRENT\n---\n# Example\n")
	if err := os.Remove(filepath.Join(dir, "docs/design/example.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := testGitRunner(ctx, dir, "add", "-u", "docs/design/example.md"); err != nil {
		t.Fatal(err)
	}
	head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - ../reference/example/README.md
---
## Tasks

### Task s1: Preserve example
- **Seat:** build
- **After:** none
- **Criteria:**
  - **c1:** Example survives graduation.
`)

	got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
	if err != nil {
		t.Fatalf("ValidateCompanionPlans: %v", err)
	}
	if got != "" {
		t.Fatalf("got = %q, want empty when the plan's head depends-on follows the deleted design to its reference doc", got)
	}
}

// TestValidateCompanionPlansReadsCandidateHead pins that the companion-plan check
// validates the staged candidate's head blobs, not whatever the checker checkout
// holds: a stale or reset worktree must neither hide an invalid head plan nor
// refuse a valid one.
func TestValidateCompanionPlansReadsCandidateHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const invalidPlan = `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`
	const validPlan = `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Build example
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Example builds.
`
	const proseWaitPlan = `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Build budget-dependent part
- **After:** none
- **Seat:** build
- **Waits on questions:** ` + "`docs/design/other.md#budget` (\"What budget do we use?\")" + `
- **Criteria:**
  - **c1:** Budget is applied.
`
	t.Run("stale checkout without the head plan still refuses invalid head plan", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		base := commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", invalidPlan)
		if _, err := testGitRunner(ctx, dir, "reset", "-q", "--hard", base); err != nil {
			t.Fatalf("git reset: %v", err)
		}
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-invalid") {
			t.Fatalf("got = %q, want plan-task-invalid from the head blob", got)
		}
	})
	t.Run("stale checkout holding an invalid plan does not refuse valid head plan", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		base := commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", validPlan)
		if _, err := testGitRunner(ctx, dir, "checkout", "-q", "-b", "stale", base); err != nil {
			t.Fatalf("git checkout: %v", err)
		}
		commitFile(t, dir, "docs/design/example-plan.md", invalidPlan)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty: the valid head plan must be checked, not the stale checkout", got)
		}
	})
	t.Run("prose wait on a heading added at head is accepted when the checkout lacks it", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "docs/design/other.md", "# Other\n")
		commitFile(t, dir, "docs/design/other.md", "# Other\n\n## Budget\n\nWhat budget do we use?\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", proseWaitPlan)
		if _, err := testGitRunner(ctx, dir, "reset", "-q", "--hard", base); err != nil {
			t.Fatalf("git reset: %v", err)
		}
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty: the wait's heading exists at head", got)
		}
	})
	t.Run("prose wait on a heading removed at head is refused when the checkout still holds it", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "docs/design/other.md", "# Other\n\n## Budget\n\nWhat budget do we use?\n")
		commitFile(t, dir, "docs/design/other.md", "# Other\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", proseWaitPlan)
		if _, err := testGitRunner(ctx, dir, "reset", "-q", "--hard", base); err != nil {
			t.Fatalf("git reset: %v", err)
		}
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "has no heading with the anchor") {
			t.Fatalf("got = %q, want refusal: the wait's heading is absent at head", got)
		}
	})
}

// TestValidateCompanionPlansScopesToDesignDirs pins that the pre-gate fence checks only
// companion plans under [sync] design_dirs: a malformed docs/research/*-plan.md passes while
// the same malformed docs/design/*-plan.md is still refused with plan-task-invalid.
func TestValidateCompanionPlansScopesToDesignDirs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const malformedPlan = `---
title: Foo Plan
stage: DECIDED
planning-actions: none
depends-on:
  - foo.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`
	t.Run("non-companion docs/research plan passes the fence", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		base := commitFile(t, dir, "docs/research/seed.md", "# Seed\n")
		head := commitFile(t, dir, "docs/research/foo-plan.md", malformedPlan)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty: docs/research/*-plan.md is outside design_dirs", got)
		}
	})
	t.Run("malformed companion docs/design plan is still refused", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		base := commitFile(t, dir, "docs/design/seed.md", "# Seed\n")
		head := commitFile(t, dir, "docs/design/foo-plan.md", malformedPlan)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-invalid") {
			t.Fatalf("got = %q, want plan-task-invalid for docs/design/foo-plan.md", got)
		}
	})
}

// TestValidateCompanionPlansPreexistingTaskInvalid pins the plan-task-invalid fence to errors the
// candidate introduces: a plan already invalid at base_sha passes a link-only edit, while a new
// invalid task in the same plan still refuses.
func TestValidateCompanionPlansPreexistingTaskInvalid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const header = `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
- Read [the design](example.md) first.
`
	const linkEdited = `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
- Read [the design](example.md#example) first.
`
	const newInvalid = linkEdited + `
### Task s2: Also missing criteria
- **After:** none
- **Seat:** build
`

	t.Run("link-only edit on plan invalid at base passes", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "docs/design/example-plan.md", header)
		head := commitFile(t, dir, "docs/design/example-plan.md", linkEdited)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty (pre-existing plan-task-invalid must not refuse a link-only edit)", got)
		}
	})

	t.Run("new invalid task on plan invalid at base still refuses", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "docs/design/example-plan.md", header)
		head := commitFile(t, dir, "docs/design/example-plan.md", newInvalid)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-invalid") || !strings.Contains(got, "Also missing criteria") {
			t.Fatalf("got = %q, want plan-task-invalid for the new task s2", got)
		}
		if strings.Contains(got, "Missing criteria") && !strings.Contains(got, "Also missing criteria") {
			t.Fatalf("got = %q, pre-existing s1 finding leaked", got)
		}
	})
}
