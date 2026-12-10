package item

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompanionPlanAllowsUncreatedPathsWithoutCreatesField(t *testing.T) {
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

### Task p1: Add new auth proxy package
- **After:** none
- **Seat:** build
- **Paths:** `+"`internal/httpauthproxy/proxy.go`"+`, `+"`internal/httpauthproxy/proxy_test.go`"+`
- **Criteria:**
  - **c1:** Implement `+"`internal/httpauthproxy/`"+` without needing a `+"`- **Creates:**`"+` bullet.

### Task p2: Wire proxy into server
- **After:** p1
- **Seat:** build
- **Scope:** `+"`internal/httpauthproxy/proxy.go:10-45`"+`, `+"`internal/server/main.go`"+` (`+"`NewServer`"+`, `+"`ServeHTTP`"+`)
- **Criteria:**
  - **c1:** Wire `+"`internal/httpauthproxy/`"+` into [server](../../internal/server/main.go).
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want 0 (companion plans do not block on path existence)", report.Findings)
	}

	reportWithOpts, err := CheckCompanionPlanWithOptions(dir, planRel, CheckPlanOptions{
		TrunkRef:    "main",
		AddedPaths:  []string{"docs/design/topic-plan.md"},
		FinishedIDs: map[string]bool{"item-topic-p1": true},
	})
	if err != nil {
		t.Fatalf("CheckCompanionPlanWithOptions: %v", err)
	}
	if len(reportWithOpts.Findings) != 0 {
		t.Fatalf("findings with options = %+v, want 0", reportWithOpts.Findings)
	}
}

func TestCompanionPlanAllowsLegacyCreatesBullet(t *testing.T) {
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

### Task t1: Legacy plan with Creates bullet
- **After:** none
- **Seat:** build
- **Creates:** `+"`tools/newpkg/`"+`
- **Criteria:**
  - **c1:** Create `+"`tools/newpkg/foo.go`"+`.
`)

	report, err := CheckCompanionPlan(dir, planRel)
	if err != nil {
		t.Fatalf("CheckCompanionPlan: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("findings = %+v, want 0", report.Findings)
	}
}
