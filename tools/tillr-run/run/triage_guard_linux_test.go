//go:build linux

package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestTriageMountOpsBindsActiveLaneRootReadOnly(t *testing.T) {
	t.Run("items-root", func(t *testing.T) {
		root := t.TempDir()
		itemsRoot := filepath.Join(root, ".tillr", "items")
		laneDir := filepath.Join(itemsRoot, "triage-1")
		workDir := filepath.Join(laneDir, "worktree")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		mounts := triageMountOps(root, itemsRoot, laneDir, workDir, "", "", filepath.Join(root, ".tillr"))
		assertMount := func(dst string, wantRO bool) int {
			t.Helper()
			idx := -1
			for i, m := range mounts {
				if m.Dst == dst && m.ReadOnly == wantRO {
					if idx != -1 {
						t.Fatalf("duplicate mount for %s (ro=%v): %+v", dst, wantRO, mounts)
					}
					idx = i
				}
			}
			if idx == -1 {
				t.Fatalf("missing mount for %s (ro=%v) in %+v", dst, wantRO, mounts)
			}
			return idx
		}

		roIdx := assertMount(itemsRoot, true)
		rwIdx := assertMount(laneDir, false)
		if roIdx >= rwIdx {
			t.Fatalf("lane root read-only mount (%d) must precede writable laneDir mount (%d)", roIdx, rwIdx)
		}
	})

	t.Run("lanes-and-custom-root", func(t *testing.T) {
		root := t.TempDir()
		lanesRoot := filepath.Join(root, ".tillr", "lanes")
		itemsRoot := filepath.Join(root, ".tillr", "items")
		loopRoot := filepath.Join(root, ".tillr", "loop")
		customRoot := filepath.Join(t.TempDir(), "custom-lanes")
		laneDir := filepath.Join(customRoot, "triage-2")
		for _, d := range []string{lanesRoot, itemsRoot, loopRoot, laneDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		mounts := triageMountOps(root, customRoot, laneDir, filepath.Join(laneDir, "worktree"), "", "", "")
		wantRO := map[string]bool{customRoot: false, lanesRoot: false, itemsRoot: false, loopRoot: false}
		var laneDirIdx, customIdx int
		for i, m := range mounts {
			if _, ok := wantRO[m.Dst]; ok && m.ReadOnly {
				if wantRO[m.Dst] {
					t.Fatalf("duplicate read-only mount for %s: %+v", m.Dst, mounts)
				}
				wantRO[m.Dst] = true
				if m.Dst == customRoot {
					customIdx = i
				}
			}
			if m.Dst == laneDir && !m.ReadOnly {
				laneDirIdx = i
			}
		}
		for dir, seen := range wantRO {
			if !seen {
				t.Fatalf("missing read-only mount for %s in %+v", dir, mounts)
			}
		}
		if customIdx >= laneDirIdx {
			t.Fatalf("custom lane root read-only mount (%d) must precede writable laneDir mount (%d)", customIdx, laneDirIdx)
		}
	})

	t.Run("trace-dir-writable-after-loop-ro", func(t *testing.T) {
		root := t.TempDir()
		lanesRoot := filepath.Join(root, ".tillr", "lanes")
		loopRoot := filepath.Join(root, ".tillr", "loop")
		laneDir := filepath.Join(lanesRoot, "triage-1")
		workDir := filepath.Join(laneDir, "work")
		traceDir := filepath.Join(loopRoot, "run-triage-1")
		for _, d := range []string{lanesRoot, loopRoot, workDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		mounts := triageMountOps(root, lanesRoot, laneDir, workDir, "", traceDir, filepath.Join(root, ".tillr"))
		loopROIdx := -1
		traceRWIdx := -1
		for i, m := range mounts {
			if m.Dst == loopRoot && m.ReadOnly {
				loopROIdx = i
			}
			if m.Dst == traceDir && !m.ReadOnly {
				traceRWIdx = i
			}
		}
		if loopROIdx == -1 {
			t.Fatalf("missing read-only mount for %s in %+v", loopRoot, mounts)
		}
		if traceRWIdx == -1 {
			t.Fatalf("missing writable mount for %s in %+v", traceDir, mounts)
		}
		if loopROIdx >= traceRWIdx {
			t.Fatalf(".tillr/loop read-only mount (%d) must precede writable traceDir mount (%d)", loopROIdx, traceRWIdx)
		}

		if CanUseReadOnlyMountNS() {
			cmd := exec.Command("/bin/true")
			usedNS, err := prepareTriageExecCmd(cmd, "/bin/true", nil, root, lanesRoot, laneDir, workDir, "", traceDir, filepath.Join(root, ".tillr"))
			if err != nil {
				t.Fatalf("prepareTriageExecCmd: %v", err)
			}
			if !usedNS {
				t.Fatalf("expected prepareTriageExecCmd to use mount namespace when CanUseReadOnlyMountNS is true")
			}
			if info, err := os.Stat(traceDir); err != nil || !info.IsDir() {
				t.Fatalf("expected prepareTriageExecCmd to create traceDir %s: %v", traceDir, err)
			}
		}
	})
}
