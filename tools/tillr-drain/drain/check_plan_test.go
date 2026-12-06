package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCheckPlanPreGateRefusesInvalidPlanToWarmPlanSession(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-other")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial decided design")

	indexFile := filepath.Join(t.TempDir(), "index-stub.json")
	payload := map[string]any{
		"index": map[string]any{
			"config": map[string]any{
				"stages": map[string]string{
					"SKETCH":  "open",
					"DESIGN":  "open",
					"DECIDED": "ready",
					"BUILT":   "built",
				},
			},
			"documents": []map[string]any{
				{
					"path":      "docs/design/example.md",
					"stage":     "DECIDED",
					"status":    "accepted",
					"questions": []any{},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var steps *zeroOQSteps
	steps = &zeroOQSteps{
		t: t,
		f: f,
		onRun: func(call int, req run.Request, target string) {
			if call == 1 {
				writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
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
				runGit(t, target, "add", "docs/design/example-plan.md")
				runGit(t, target, "commit", "-qm", "plan: invalid task without criteria")
				return
			}
			writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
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
`)
			runGit(t, target, "add", "docs/design/example-plan.md")
			runGit(t, target, "commit", "-qm", "plan: valid companion plan")
		},
	}

	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "design": "fixture", "build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	fenceRaw, _ := json.Marshal([]string{"docs/design/example.md", "docs/design/example-plan.md"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='plan', design_doc='docs/design/example.md', body_ref='', allowed_paths=? WHERE item_id='item-other'`, string(fenceRaw))
		return err
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v", err)
	}
	if result.RefusedSteps[RefusalFence] != 1 {
		t.Fatalf("RefusedSteps[%s] = %d, want 1 (all=%+v)", RefusalFence, result.RefusedSteps[RefusalFence], result.RefusedSteps)
	}
	if result.Landed != 1 {
		t.Fatalf("Landed = %d, want 1", result.Landed)
	}
	if steps.gateCalls != 1 {
		t.Fatalf("gateCalls = %d, want 1 (refused candidate must not reach gate)", steps.gateCalls)
	}
	if len(steps.sessions) != 2 || steps.sessions[0] == "" || steps.sessions[1] == "" {
		t.Fatalf("expected two plan runs, got sessions=%v", steps.sessions)
	}
	if !strings.Contains(steps.briefs[1], "plan-task-invalid") {
		t.Fatalf("expected second brief to mention plan-task-invalid, got:\n%s", steps.briefs[1])
	}
}

func TestCheckPlanPreGateRefusesStalePathToWarmPlanSession(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-other")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
	writeForkFile(t, filepath.Join(f.root, "tools/exists.go"), "package tools\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial decided design")

	indexFile := filepath.Join(t.TempDir(), "index-stub.json")
	payload := map[string]any{
		"index": map[string]any{
			"config": map[string]any{
				"stages": map[string]string{
					"SKETCH":  "open",
					"DESIGN":  "open",
					"DECIDED": "ready",
					"BUILT":   "built",
				},
			},
			"documents": []map[string]any{
				{
					"path":      "docs/design/example.md",
					"stage":     "DECIDED",
					"status":    "accepted",
					"questions": []any{},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var steps *zeroOQSteps
	steps = &zeroOQSteps{
		t: t,
		f: f,
		onRun: func(call int, req run.Request, target string) {
			if call == 1 {
				writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Touch missing path
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/does-not-exist.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/does-not-exist.go`"+`.
`)
				runGit(t, target, "add", "docs/design/example-plan.md")
				runGit(t, target, "commit", "-qm", "plan: stale path in task")
				return
			}
			writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Touch existing path
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/exists.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/exists.go`"+`.
`)
			runGit(t, target, "add", "docs/design/example-plan.md")
			runGit(t, target, "commit", "-qm", "plan: valid companion plan")
		},
	}

	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "design": "fixture", "build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	fenceRaw, _ := json.Marshal([]string{"docs/design/example.md", "docs/design/example-plan.md"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='plan', design_doc='docs/design/example.md', body_ref='', allowed_paths=? WHERE item_id='item-other'`, string(fenceRaw))
		return err
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v", err)
	}
	if result.RefusedSteps[RefusalFence] != 1 {
		t.Fatalf("RefusedSteps[%s] = %d, want 1 (all=%+v)", RefusalFence, result.RefusedSteps[RefusalFence], result.RefusedSteps)
	}
	if result.Landed != 1 {
		t.Fatalf("Landed = %d, want 1", result.Landed)
	}
	if steps.gateCalls != 1 {
		t.Fatalf("gateCalls = %d, want 1 (refused candidate must not reach gate)", steps.gateCalls)
	}
	if len(steps.sessions) != 2 || steps.sessions[0] == "" || steps.sessions[1] == "" {
		t.Fatalf("expected two plan runs, got sessions=%v", steps.sessions)
	}
	if !strings.Contains(steps.briefs[1], "plan-task-missing-path") || !strings.Contains(steps.briefs[1], "tools/does-not-exist.go") {
		t.Fatalf("expected second brief to mention plan-task-missing-path and tools/does-not-exist.go, got:\n%s", steps.briefs[1])
	}
}

type planGateHookSteps struct {
	*zeroOQSteps
	onGate func(gateCall int)
}

func (s *planGateHookSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	out, err := s.zeroOQSteps.Gate(ctx, c)
	if err == nil && s.onGate != nil {
		s.onGate(s.gateCalls)
	}
	return out, err
}

func TestCheckPlanLandCandidateRefusesLiveTrunkDeletionViaRefusalFence(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-other")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
	writeForkFile(t, filepath.Join(f.root, "tools/live.go"), "package tools\n")
	writeForkFile(t, filepath.Join(f.root, "tools/still-here.go"), "package tools\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial decided design")

	indexFile := filepath.Join(t.TempDir(), "index-stub.json")
	payload := map[string]any{
		"index": map[string]any{
			"config": map[string]any{
				"stages": map[string]string{
					"SKETCH":  "open",
					"DESIGN":  "open",
					"DECIDED": "ready",
					"BUILT":   "built",
				},
			},
			"documents": []map[string]any{
				{
					"path":      "docs/design/example.md",
					"stage":     "DECIDED",
					"status":    "accepted",
					"questions": []any{},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	baseSteps := &zeroOQSteps{
		t: t,
		f: f,
		onRun: func(call int, req run.Request, target string) {
			if call == 1 {
				writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Touch live path
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/live.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/live.go`"+`.
`)
				runGit(t, target, "add", "docs/design/example-plan.md")
				runGit(t, target, "commit", "-qm", "plan: references tools/live.go")
				return
			}
			writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
title: Example Plan
stage: DECIDED
planning-actions: none
depends-on:
  - example.md
---
## Tasks

### Task s1: Touch still-here path
- **After:** none
- **Seat:** build
- **Paths:** `+"`tools/still-here.go`"+`
- **Criteria:**
  - **c1:** Update `+"`tools/still-here.go`"+`.
`)
			runGit(t, target, "add", "docs/design/example-plan.md")
			runGit(t, target, "commit", "-qm", "plan: updated to tools/still-here.go")
		},
	}
	steps := &planGateHookSteps{
		zeroOQSteps: baseSteps,
		onGate: func(gateCall int) {
			if gateCall == 1 {
				// Simulate another item landing on trunk and deleting tools/live.go
				// after gate passed and before landCandidate runs.
				if err := os.Remove(filepath.Join(f.root, "tools/live.go")); err != nil {
					t.Fatal(err)
				}
				runGit(t, f.root, "add", "-A")
				runGit(t, f.root, "commit", "-qm", "trunk: remove tools/live.go")
			}
		},
	}

	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "design": "fixture", "build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	fenceRaw, _ := json.Marshal([]string{"docs/design/example.md", "docs/design/example-plan.md"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='plan', design_doc='docs/design/example.md', body_ref='', allowed_paths=? WHERE item_id='item-other'`, string(fenceRaw))
		return err
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v", err)
	}
	if result.RefusedSteps[RefusalFence] != 1 {
		t.Fatalf("RefusedSteps[%s] = %d, want 1 (all=%+v)", RefusalFence, result.RefusedSteps[RefusalFence], result.RefusedSteps)
	}
	if result.Landed != 1 {
		t.Fatalf("Landed = %d, want 1", result.Landed)
	}
	if baseSteps.gateCalls != 2 {
		t.Fatalf("gateCalls = %d, want 2", baseSteps.gateCalls)
	}
	if len(baseSteps.sessions) != 2 || baseSteps.sessions[0] == "" || baseSteps.sessions[1] == "" {
		t.Fatalf("expected two plan runs, got sessions=%v", baseSteps.sessions)
	}
	if !strings.Contains(baseSteps.briefs[1], "plan-task-missing-path") || !strings.Contains(baseSteps.briefs[1], "tools/live.go") {
		t.Fatalf("expected second brief to mention plan-task-missing-path and tools/live.go, got:\n%s", baseSteps.briefs[1])
	}
}

func TestCheckPlanPreGateRefusesInvalidPlanToFreshPlanRetry(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-other")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial decided design")

	indexFile := filepath.Join(t.TempDir(), "index-stub.json")
	payload := map[string]any{
		"index": map[string]any{
			"config": map[string]any{
				"stages": map[string]string{
					"SKETCH":  "open",
					"DESIGN":  "open",
					"DECIDED": "ready",
					"BUILT":   "built",
				},
			},
			"documents": []map[string]any{
				{
					"path":      "docs/design/example.md",
					"stage":     "DECIDED",
					"status":    "accepted",
					"questions": []any{},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var requests []run.Request
	var steps *zeroOQSteps
	steps = &zeroOQSteps{
		t: t,
		f: f,
		onRun: func(call int, req run.Request, target string) {
			requests = append(requests, req)
			if call == 1 {
				writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
title: Example Plan
stage: DECIDED
depends-on:
  - example.md
---
## Tasks

### Task 1 — Missing planning-actions and bad heading
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Example builds.
`)
				runGit(t, target, "add", "docs/design/example-plan.md")
				runGit(t, target, "commit", "-qm", "plan: missing planning-actions and malformed heading")
				return
			}
			writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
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
`)
			runGit(t, target, "add", "docs/design/example-plan.md")
			runGit(t, target, "commit", "-qm", "plan: valid companion plan")
		},
	}

	// No pause-kind: retries dispatch as fresh attempts (SessionTurn=false).
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "design": "fixture", "build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	fenceRaw, _ := json.Marshal([]string{"docs/design/example.md", "docs/design/example-plan.md"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='plan', design_doc='docs/design/example.md', body_ref='', allowed_paths=? WHERE item_id='item-other'`, string(fenceRaw))
		return err
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v", err)
	}
	if result.RefusedSteps[RefusalFence] != 1 {
		t.Fatalf("RefusedSteps[%s] = %d, want 1 (all=%+v)", RefusalFence, result.RefusedSteps[RefusalFence], result.RefusedSteps)
	}
	if result.Landed != 1 {
		t.Fatalf("Landed = %d, want 1", result.Landed)
	}
	if steps.gateCalls != 1 {
		t.Fatalf("gateCalls = %d, want 1 (refused candidate must not reach gate)", steps.gateCalls)
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	if requests[1].SessionTurn {
		t.Fatalf("expected second attempt to be dispatched as a fresh attempt (SessionTurn=false), got SessionTurn=true")
	}
	for _, want := range []string{"planning-actions: none", "### Task <local_id>: <Title>"} {
		if !strings.Contains(steps.briefs[0], want) {
			t.Fatalf("expected upfront seat=plan brief to contain %q, got:\n%s", want, steps.briefs[0])
		}
	}
	for _, want := range []string{
		"plan-task-invalid",
		"planning-actions: none",
		"a task heading reads `### Task <local_id>: <Title>`",
	} {
		if !strings.Contains(steps.briefs[1], want) {
			t.Fatalf("expected fresh-retry brief to contain %q, got:\n%s", want, steps.briefs[1])
		}
	}
}

func TestCheckPlanRepeatedPlanTaskInvalidTripsEscalationHold(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-other")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial decided design")

	indexFile := filepath.Join(t.TempDir(), "index-stub.json")
	payload := map[string]any{
		"index": map[string]any{
			"config": map[string]any{
				"stages": map[string]string{
					"SKETCH":  "open",
					"DESIGN":  "open",
					"DECIDED": "ready",
					"BUILT":   "built",
				},
			},
			"documents": []map[string]any{
				{
					"path":      "docs/design/example.md",
					"stage":     "DECIDED",
					"status":    "accepted",
					"questions": []any{},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var steps *zeroOQSteps
	steps = &zeroOQSteps{
		t: t,
		f: f,
		onRun: func(call int, req run.Request, target string) {
			writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), `---
title: Example Plan
stage: DECIDED
depends-on:
  - example.md
---
## Tasks

### Task 1 — Missing planning-actions and bad heading
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Example builds.
`)
			runGit(t, target, "add", "docs/design/example-plan.md")
			runGit(t, target, "commit", "-qm", "plan: repeated invalid plan")
		},
	}

	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	// Omit design seat so the repeated-refusal escalation holds for operator/whale without dispatching design.
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	fenceRaw, _ := json.Marshal([]string{"docs/design/example.md", "docs/design/example-plan.md"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='plan', design_doc='docs/design/example.md', body_ref='', allowed_paths=? WHERE item_id='item-other'`, string(fenceRaw))
		return err
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v", err)
	}
	if result.RefusedSteps[RefusalFence] != 2 {
		t.Fatalf("RefusedSteps[%s] = %d, want 2 (all=%+v)", RefusalFence, result.RefusedSteps[RefusalFence], result.RefusedSteps)
	}
	if result.Landed != 0 {
		t.Fatalf("Landed = %d, want 0", result.Landed)
	}
	if steps.gateCalls != 0 {
		t.Fatalf("gateCalls = %d, want 0", steps.gateCalls)
	}
	if len(steps.sessions) != 2 {
		t.Fatalf("expected exactly 2 plan runs before repeated-refusal guard tripped, got %d", len(steps.sessions))
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		c, ok := conflicts["item-other"]
		if !ok || c.Status != "owner" || c.WaitingOn != "owner" {
			t.Fatalf("expected owner-held conflict for item-other, got %+v (ok=%v)", c, ok)
		}
		if !strings.HasPrefix(c.Text, IdenticalRepeatPrefix) {
			t.Fatalf("expected conflict text to start with %q, got:\n%s", IdenticalRepeatPrefix, c.Text)
		}
		if !strings.Contains(c.Text, "plan-task-invalid") {
			t.Fatalf("expected conflict text to mention plan-task-invalid, got:\n%s", c.Text)
		}
		return nil
	})
}
