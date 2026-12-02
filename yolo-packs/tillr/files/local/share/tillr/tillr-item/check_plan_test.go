package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestSyncCheckPlanCLI(t *testing.T) {
	dir := scratch(t, "check-plan")
	designDir := filepath.Join(dir, "docs", "design")
	if err := os.MkdirAll(designDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(designDir, "topic.md"), []byte("---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	writePlan := func(name, content string) string {
		p := filepath.Join("docs", "design", name)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	validDecided := writePlan("topic-plan.md", `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task s1: Build the thing
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** It builds cleanly.
`)

	// Valid DECIDED plan exits 0 and never creates .tillr/state.db.
	code, out := run(t, "sync", "--root", dir, "--check-plan", validDecided, "--json")
	if code != 0 {
		t.Fatalf("valid DECIDED plan exit = %d, want 0:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf(".tillr/state.db should not be created or opened by --check-plan (err=%v)", err)
	}

	// Valid SKETCH plan exits 0.
	validSketch := writePlan("sketch-plan.md", "---\ntitle: Sketch\nstage: SKETCH\n---\n# Sketch\n")
	if code, out := run(t, "sync", "--root", dir, "--check-plan", validSketch, "--json"); code != 0 {
		t.Fatalf("valid SKETCH plan exit = %d, want 0:\n%s", code, out)
	}

	decodeFindings := func(raw []byte) []item.SyncNote {
		t.Helper()
		var env struct {
			Payload item.SyncReport `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("decode sync envelope: %v\n%s", err, raw)
		}
		return env.Payload.Findings
	}

	// plan-has-question exits non-zero with structured finding.
	hasQuestion := writePlan("question-plan.md", "---\ntitle: Bad\nstage: SKETCH\n---\n<!-- vantage: question id=OQ-1 -->\n")
	code, out = run(t, "sync", "--root", dir, "--check-plan", hasQuestion, "--json")
	if code == 0 {
		t.Fatalf("plan-has-question exited 0, want non-zero:\n%s", out)
	}
	findings := decodeFindings(out)
	if len(findings) != 1 || findings[0].Rule != "plan-has-question" {
		t.Fatalf("findings = %+v, want 1 plan-has-question finding", findings)
	}

	// plan-task-invalid exits non-zero with structured finding.
	invalidTask := writePlan("invalid-plan.md", `---
title: Invalid Task
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task s1: Missing criteria
- **After:** none
- **Seat:** build
`)
	code, out = run(t, "sync", "--root", dir, "--check-plan", invalidTask, "--json")
	if code == 0 {
		t.Fatalf("plan-task-invalid exited 0, want non-zero:\n%s", out)
	}
	findings = decodeFindings(out)
	if len(findings) == 0 || findings[0].Rule != "plan-task-invalid" {
		t.Fatalf("findings = %+v, want plan-task-invalid finding", findings)
	}

	// BUILT plan skips task and missing-path validation.
	builtPlan := writePlan("built-plan.md", `---
title: Built Plan
stage: BUILT
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task s1: References removed file
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/removed/gone.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/removed/gone.go`"+`.
`)
	if code, out = run(t, "sync", "--root", dir, "--check-plan", builtPlan, "--json"); code != 0 {
		t.Fatalf("BUILT plan exit = %d, want 0:\n%s", code, out)
	}

	// plan-task-missing-path exits non-zero with structured finding including Path.
	if err := os.WriteFile(filepath.Join(designDir, "missing-path.md"), []byte("---\ntitle: Missing Path\nstage: DECIDED\n---\n# Missing Path\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingPathPlan := writePlan("missing-path-plan.md", `---
title: Missing Path Plan
stage: DECIDED
planning-actions: none
depends-on:
  - missing-path.md
---
## Tasks

### Task s1: Update missing file
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Edit `+"`tools/does/not/exist.go`"+`.
`)
	code, out = run(t, "sync", "--root", dir, "--check-plan", missingPathPlan, "--json")
	if code == 0 {
		t.Fatalf("plan-task-missing-path exited 0, want non-zero:\n%s", out)
	}
	findings = decodeFindings(out)
	if len(findings) != 1 || findings[0].Rule != "plan-task-missing-path" || findings[0].Path != "tools/does/not/exist.go" || findings[0].ItemID != "item-missing-path-s1" {
		t.Fatalf("findings = %+v, want 1 plan-task-missing-path finding for tools/does/not/exist.go", findings)
	}
}

func TestSyncCheckPlanTrunkFlagCLI(t *testing.T) {
	dir := scratch(t, "check-plan-trunk")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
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
	mustWrite("tools/target.go", "package tools\n")
	git("add", ".")
	git("commit", "-m", "base")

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

### Task s1: Touch target
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Update `+"`tools/target.go`"+`.
`)
	git("add", ".")
	git("commit", "-m", "plan")

	git("checkout", "main")
	git("rm", "tools/target.go")
	git("commit", "-m", "drop target on main")

	git("checkout", "candidate")
	code, out := run(t, "sync", "--root", dir, "--check-plan", planRel, "--trunk", "main", "--json")
	if code == 0 {
		t.Fatalf("expected non-zero exit with --trunk main, got 0:\n%s", out)
	}
	var env struct {
		Payload item.SyncReport `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decode sync envelope: %v\n%s", err, out)
	}
	if len(env.Payload.Findings) != 1 || env.Payload.Findings[0].Rule != "plan-task-missing-path" || env.Payload.Findings[0].Path != "tools/target.go" {
		t.Fatalf("findings = %+v, want 1 plan-task-missing-path for tools/target.go", env.Payload.Findings)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf(".tillr/state.db should not be created or opened by --check-plan --trunk (err=%v)", err)
	}
}
