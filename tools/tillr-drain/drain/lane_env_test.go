package drain_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

func TestLoopDeliversRepositoryDeclaredLaneEnvAcrossRuns(t *testing.T) {
	sharedDir := scratch(t, "caller-shared-durable")
	const markerContent = "shared-state-from-caller\n"
	writeFile(t, filepath.Join(sharedDir, "shared-state.txt"), markerContent)
	t.Setenv("YOLO_DURABLE_DIR", sharedDir)

	recordsDir := scratch(t, "adapter-env-records")
	adapter := fmt.Sprintf(`#!/bin/sh
set -eu
out=%q/"$TILLR_ITEM_ID".txt
{
  printf 'SHARED_DURABLE_DIR=%%s\n' "${SHARED_DURABLE_DIR:-}"
  printf 'REPO_TOOL_MODE=%%s\n' "${REPO_TOOL_MODE:-}"
  printf 'YOLO_DURABLE_DIR=%%s\n' "${YOLO_DURABLE_DIR:-}"
  printf 'MARKER=%%s\n' "$(cat "${SHARED_DURABLE_DIR}/shared-state.txt")"
} > "$out"
cp ../brief.md %q/"$TILLR_ITEM_ID"-brief.md
printf '%%s\n' "$TILLR_ITEM_ID" > candidate.txt
git add candidate.txt
git commit -m "work $TILLR_ITEM_ID" >/dev/null
printf 'RESULT: done\n'
`, recordsDir, recordsDir)

	f := newLoopFixture(t, stub(t, "adapter", adapter))
	if strings.HasPrefix(f.laneRoot, f.root+string(filepath.Separator)) {
		t.Fatalf("expected f.laneRoot (%q) outside f.root (%q)", f.laneRoot, f.root)
	}

	writeFile(t, filepath.Join(f.root, ".tillr.toml"), `
[lanes.env]
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}"
REPO_TOOL_MODE = "shared"
`)
	git(t, f.root, "add", ".tillr.toml")
	git(t, f.root, "commit", "-m", "declare lanes.env")

	fixtureAt(t, f.store,
		fencedItemRecord("item-a", "in-queue", "candidate.txt"),
		fencedItemRecord("item-b", "in-queue", "candidate.txt"),
	)

	gate := always(t, "gate", 0)
	land := always(t, "land", 0)
	verdict := always(t, "verdict", 0)
	stager := &drain.LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.store,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      func() time.Time { return time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC) },
	}
	var report strings.Builder
	loop := f.newLoopWith(t, 1, f.steps(t, gate, land, verdict), stager, &report)

	result, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("loop.Run: %v\nreport:\n%s", err, report.String())
	}
	if result.Stop != drain.StopQueueDrained {
		t.Fatalf("loop stopped %q, want %q: %s\nreport:\n%s", result.Stop, drain.StopQueueDrained, result.Detail, report.String())
	}

	seenScratch := map[string]string{}
	for _, itemID := range []string{"item-a", "item-b"} {
		raw := readAll(t, filepath.Join(recordsDir, itemID+".txt"))
		env := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				env[k] = v
			}
		}
		if env["SHARED_DURABLE_DIR"] != sharedDir {
			t.Fatalf("%s SHARED_DURABLE_DIR = %q, want %q", itemID, env["SHARED_DURABLE_DIR"], sharedDir)
		}
		if env["MARKER"] != strings.TrimSpace(markerContent) {
			t.Fatalf("%s MARKER = %q, want %q", itemID, env["MARKER"], strings.TrimSpace(markerContent))
		}
		if env["REPO_TOOL_MODE"] != "shared" {
			t.Fatalf("%s REPO_TOOL_MODE = %q, want shared", itemID, env["REPO_TOOL_MODE"])
		}
		gotScratch := env["YOLO_DURABLE_DIR"]
		if gotScratch == "" || gotScratch == sharedDir {
			t.Fatalf("%s YOLO_DURABLE_DIR = %q, must be isolated per-run scratch (not %q)", itemID, gotScratch, sharedDir)
		}
		if !strings.HasPrefix(gotScratch, f.laneRoot+string(filepath.Separator)) || !strings.Contains(gotScratch, string(filepath.Separator)+"scratch"+string(filepath.Separator)+"run-"+itemID) {
			t.Fatalf("%s YOLO_DURABLE_DIR = %q, want under %s/.../scratch/run-%s*", itemID, gotScratch, f.laneRoot, itemID)
		}
		seenScratch[itemID] = gotScratch

		brief := readAll(t, filepath.Join(recordsDir, itemID+"-brief.md"))
		factsIdx := strings.Index(brief, "## Facts carried")
		if factsIdx < 0 {
			t.Fatalf("%s brief missing ## Facts carried:\n%s", itemID, brief)
		}
		factsBody := brief[factsIdx:]
		for _, want := range []string{
			"Repository lane environment (declared in `.tillr.toml` `[lanes.env]`):",
			fmt.Sprintf("`SHARED_DURABLE_DIR=%q`", sharedDir),
			"`REPO_TOOL_MODE=\"shared\"`",
			fmt.Sprintf("Note: `YOLO_DURABLE_DIR` remains this run's isolated scratch directory (`%s`)", gotScratch),
		} {
			if !strings.Contains(factsBody, want) {
				t.Fatalf("%s brief Facts carried missing %q:\n%s", itemID, want, factsBody)
			}
		}
	}
	if seenScratch["item-a"] == seenScratch["item-b"] {
		t.Fatalf("item-a and item-b shared the same scratch dir %q", seenScratch["item-a"])
	}
}
