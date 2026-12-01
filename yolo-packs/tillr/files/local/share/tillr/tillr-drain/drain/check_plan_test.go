package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
