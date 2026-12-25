package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Compare while the adapter runs: the worktree may be a symlink to a warm
// slot that the drain releases before invoke returns. Record only the verdict.
func laneRootObservation(wantWorktree, observed string) string {
	return fmt.Sprintf(`worktree=%q
if [ . -ef "$worktree" ]; then
  echo match
elif [ -d "$worktree" ]; then
  echo different
else
  echo missing
fi > %q`, wantWorktree, observed)
}

func TestLaneRootObservation(t *testing.T) {
	base := t.TempDir()
	slot := filepath.Join(base, "slot")
	if err := os.Mkdir(slot, 0o755); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(base, "worktree")
	if err := os.Symlink(slot, worktree); err != nil {
		t.Fatal(err)
	}
	// The old substring check accepted this unrelated directory because
	// the recorded path itself ended in the success marker.
	wrong := filepath.Join(base, "WT_MATCH=1")
	if err := os.Mkdir(wrong, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, cwd, target, want string }{
		{"warm-symlink", slot, worktree, "match\n"},
		{"wrong-directory", wrong, worktree, "different\n"},
		{"missing-worktree", slot, filepath.Join(base, "missing"), "missing\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := filepath.Join(t.TempDir(), "observed")
			cmd := exec.Command("/bin/sh", "-eu", "-c", laneRootObservation(tc.target, observed))
			cmd.Dir = tc.cwd
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(observed)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("expected only the %q verdict", tc.want)
			}
		})
	}
}

func runDefaultLaneRootLoopTest(t *testing.T, withLegacyLanes bool, explicit bool) {
	t.Helper()
	runBin, itemBin := faceSiblingBins(t)
	itemID := "item_root_default"
	root, explicitRoot, storePath, tmpl := newFaceLoopRepo(t, "", faceItemRecord(itemID, "in-queue", ""))
	if withLegacyLanes {
		if err := os.MkdirAll(filepath.Join(root, ".tillr", "lanes"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	wantRoot := filepath.Join(root, ".tillr", "items")
	wantReason := "default"
	if withLegacyLanes {
		wantRoot = filepath.Join(root, ".tillr", "lanes")
		wantReason = fmt.Sprintf("%s already exists", wantRoot)
	}
	if explicit {
		wantRoot = explicitRoot
		wantReason = "--lane-root given explicitly"
	}
	wantWorktree := filepath.Join(wantRoot, itemID, "worktree")

	scripts := scratch(t, "scripts")
	observed := filepath.Join(scripts, "observed.txt")
	adapter := writeExecScript(t, scripts, "adapter.sh", fmt.Sprintf(`
# A health probe runs outside the worktree; only observe the worker turn.
if [ "${1:-}" = "--probe" ]; then exit 0; fi
%s
printf 'work\n' > change.txt
git add change.txt
git commit -q -m "work for %s"
printf 'RESULT: done\n'
`, laneRootObservation(wantWorktree, observed), itemID))
	writeFile(t, filepath.Join(scripts, "pause-kind"), "stops-where-it-stands\n")
	writeFile(t, filepath.Join(scripts, "ending-capability"), "footer\n")
	passStub := writeExecScript(t, scripts, "pass.sh", `exit 0`)
	landStub := writeFaceLandStub(t, scripts, root, storePath)
	policyPath := writeFaceAdapterPolicy(t, adapter)

	args := []string{
		"loop",
		"--root", root,
		"--store", storePath,
		"--policy", policyPath,
		"--run-bin", runBin,
		"--item-bin", itemBin,
		"--brief-template", tmpl,
		"--gate", passStub,
		"--land", landStub,
		"--verdict", passStub,
		"--replay", "",
		"--rolling", "",
		"--fixer-gate", passStub,
		"--lanes", "1",
		"--no-notify",
		"--fallback-poll", "50ms",
		"--exit-when-drained",
	}
	if explicit {
		args = append(args, "--lane-root", explicitRoot)
	}

	code, outBytes := invoke(t, args...)
	out := string(outBytes)
	if code != 0 {
		t.Fatalf("tillr-drain loop exited %d:\n%s", code, out)
	}

	wantLine := fmt.Sprintf("loop: lane-root %s (%s)", wantRoot, wantReason)
	if !strings.Contains(out, wantLine) {
		t.Fatalf("startup output missing %q:\n%s", wantLine, out)
	}

	raw, err := os.ReadFile(observed)
	if err != nil {
		t.Fatalf("reading adapter observation: %v\nloop output:\n%s", err, out)
	}
	if string(raw) != "match\n" {
		t.Fatalf("adapter directory verdict %q, want match for resolved %s\nloop output:\n%s", raw, wantWorktree, out)
	}
}

func TestLoopDefaultLaneRootUsesItemsOnFreshCheckout(t *testing.T) {
	runDefaultLaneRootLoopTest(t, false, false)
}

func TestLoopDefaultLaneRootKeepsExistingLanes(t *testing.T) {
	runDefaultLaneRootLoopTest(t, true, false)
}

func TestLoopExplicitLaneRootWinsInBothCases(t *testing.T) {
	t.Run("fresh-checkout", func(t *testing.T) {
		runDefaultLaneRootLoopTest(t, false, true)
	})
	t.Run("existing-lanes", func(t *testing.T) {
		runDefaultLaneRootLoopTest(t, true, true)
	})
}

func TestResumeFaceUsesSameDefaultLaneRootRule(t *testing.T) {
	runID := "run-missing-1"
	root, explicitRoot, storePath, _ := newFaceLoopRepo(t, "",
		faceItemRecord("item_resume_1", "in-queue", ""),
		envelope("run.record", runID, map[string]any{
			"run_id":      runID,
			"item_id":     "item_resume_1",
			"lane_id":     "item_resume_1",
			"backend":     "pi",
			"state":       "exited",
			"exit_code":   0,
			"started_at":  "2026-11-10T00:00:00Z",
			"finished_at": "2026-11-10T00:01:00Z",
		}),
	)

	// Fresh checkout defaults to <root>/.tillr/items when looking up the request record.
	code, outBytes := invoke(t, "resume", "--root", root, "--store", storePath, "--run", runID)
	out := string(outBytes)
	if code == 0 {
		t.Fatalf("expected resume to fail on missing run, got exit 0:\n%s", out)
	}
	wantItemsBrief := filepath.Join(root, ".tillr", "items", "item_resume_1", "brief.md")
	if !strings.Contains(out, wantItemsBrief) {
		t.Fatalf("fresh checkout resume error %q did not reference %s", out, wantItemsBrief)
	}

	// Existing <root>/.tillr/lanes keeps <root>/.tillr/lanes.
	if err := os.MkdirAll(filepath.Join(root, ".tillr", "lanes"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, outBytes = invoke(t, "resume", "--root", root, "--store", storePath, "--run", runID)
	out = string(outBytes)
	if code == 0 {
		t.Fatalf("expected resume to fail on missing run, got exit 0:\n%s", out)
	}
	wantLanesBrief := filepath.Join(root, ".tillr", "lanes", "item_resume_1", "brief.md")
	if !strings.Contains(out, wantLanesBrief) {
		t.Fatalf("legacy checkout resume error %q did not reference %s", out, wantLanesBrief)
	}

	// Explicit --lane-root wins even when .tillr/lanes exists.
	code, outBytes = invoke(t, "resume", "--root", root, "--store", storePath, "--lane-root", explicitRoot, "--run", runID)
	out = string(outBytes)
	if code == 0 {
		t.Fatalf("expected resume to fail on missing run, got exit 0:\n%s", out)
	}
	wantExplicitBrief := filepath.Join(explicitRoot, "item_resume_1", "brief.md")
	if !strings.Contains(out, wantExplicitBrief) {
		t.Fatalf("explicit --lane-root resume error %q did not reference %s", out, wantExplicitBrief)
	}
}
