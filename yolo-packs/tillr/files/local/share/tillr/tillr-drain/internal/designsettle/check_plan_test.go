package designsettle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestValidateCompanionPlans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("creates DECIDED plan with missing path refused", func(t *testing.T) {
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

### Task s1: Update missing file
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/missing.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/missing.go`"+`.
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, "", "", testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-missing-path") || !strings.Contains(got, "tools/missing.go") {
			t.Fatalf("got = %q, want plan-task-missing-path naming tools/missing.go", got)
		}
	})

	t.Run("creates DECIDED plan overlaying candidate added paths", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		base := commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		commitFile(t, dir, "tools/added.go", "package tools\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Use added file
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/added.go`"+`
- **Criteria:**
  - **c1:** Use `+"`tools/added.go`"+`.
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, base, "", testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty (added path overlaid onto trunkTip)", got)
		}
	})

	t.Run("promotes SKETCH plan to DECIDED with missing path refused", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		commitFile(t, dir, "tools/existing.go", "package tools\n")
		base := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: SKETCH
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Stale task
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/missing.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/missing.go`"+`.
`)
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Stale task
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/missing.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/missing.go`"+`.
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, "", "", testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if !strings.Contains(got, "plan-task-missing-path") || !strings.Contains(got, "tools/missing.go") {
			t.Fatalf("got = %q, want plan-task-missing-path naming tools/missing.go", got)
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

### Task s1: Old task
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/removed.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/removed.go`"+`.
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

### Task s1: Old task
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/removed.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/removed.go`"+`.
`)
		got, err := ValidateCompanionPlans(ctx, dir, base, head, "", "", testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty for Design-stamped-at-only refresh", got)
		}
	})

	t.Run("skips finished tasks in store.db", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		commitFile(t, dir, "tools/existing.go", "package tools\n")
		base := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Already landed
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/removed.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/removed.go`"+`.
`)
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Already landed
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/removed.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/removed.go`"+`.

### Task s2: New task
- **After:** s1
- **Seat:** build
- **Paths:** `+"`tools/existing.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/existing.go`"+`.
`)
		storePath := filepath.Join(t.TempDir(), "state.db")
		s, err := store.Open(ctx, storePath, true)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, updated_at) VALUES ('item-example-s1', 'Already landed', 'in-queue', 'build', 1), ('item-example-s2', 'New task', 'in-queue', 'build', 1)`); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-example-s1'`)
			return err
		}); err != nil {
			t.Fatalf("seed items: %v", err)
		}
		_ = s.Close()

		got, err := ValidateCompanionPlans(ctx, dir, base, head, "", storePath, testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans: %v", err)
		}
		if got != "" {
			t.Fatalf("got = %q, want empty (finished task s1 skipped)", got)
		}
	})

	t.Run("live trunk deletion caught via trunkTip", func(t *testing.T) {
		dir, _ := initGitRepo(t)
		commitFile(t, dir, "docs/design/example.md", "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
		base := commitFile(t, dir, "tools/live.go", "package tools\n")
		head := commitFile(t, dir, "docs/design/example-plan.md", `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Touch live file
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/live.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/live.go`"+`.
`)
		// Simulate another branch deleting tools/live.go on trunk.
		if _, err := testGitRunner(ctx, dir, "checkout", "-b", "trunk-sim", base); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "tools/live.go")); err != nil {
			t.Fatal(err)
		}
		if _, err := testGitRunner(ctx, dir, "add", "-A"); err != nil {
			t.Fatal(err)
		}
		if _, err := testGitRunner(ctx, dir, "commit", "-qm", "remove live.go"); err != nil {
			t.Fatal(err)
		}
		trunkTip, err := testGitRunner(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		trunkTip = strings.TrimSpace(trunkTip)
		// Switch back to candidate head.
		if _, err := testGitRunner(ctx, dir, "checkout", "-f", head); err != nil {
			t.Fatal(err)
		}

		if got, err := ValidateCompanionPlans(ctx, dir, base, head, base, "", testGitRunner); err != nil || got != "" {
			t.Fatalf("at base trunkTip: got=%q err=%v, want empty", got, err)
		}
		got, err := ValidateCompanionPlans(ctx, dir, base, head, trunkTip, "", testGitRunner)
		if err != nil {
			t.Fatalf("ValidateCompanionPlans at trunkTip: %v", err)
		}
		if !strings.Contains(got, "plan-task-missing-path") || !strings.Contains(got, "tools/live.go") {
			t.Fatalf("at trunkTip: got=%q, want plan-task-missing-path naming tools/live.go", got)
		}
	})
}
