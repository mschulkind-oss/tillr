package designsettle

import (
	"context"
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
