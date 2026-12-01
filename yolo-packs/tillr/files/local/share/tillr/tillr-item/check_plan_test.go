package main_test

import (
	"encoding/json"
	"os"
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
}
