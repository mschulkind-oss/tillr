package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

// TestExecSymlinkedPoolWorktreeResolvesBriefFromItemLaneDir proves that when
// <lane-root>/<item>/worktree is a symlink to <tier2>/.pool-lanes/slot-0,
// brief.md resolves to <lane-root>/<item>/brief.md (absolute path, readable
// from the symlinked worktree, NOT .pool-lanes/brief.md) both when --brief is
// omitted and when a caller passes relative --brief ../brief.md.
func TestExecSymlinkedPoolWorktreeResolvesBriefFromItemLaneDir(t *testing.T) {
	ensureTestRunBin(t)
	backendsDir, err := filepath.Abs("../backends")
	if err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(backendsDir, "pi", "run-pi")

	cases := []struct {
		name      string
		extraArgs []string
	}{
		{name: "implicit-default-via-TILLR_BRIEF_PATH"},
		{name: "explicit-relative-dotdot-brief", extraArgs: []string{"--brief", "../brief.md"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, root := leaseFixture(t)
			laneRoot := filepath.Join(root, "lanes")
			laneDir := filepath.Join(laneRoot, "item-pool-1")
			tier2 := t.TempDir()
			poolSlot := filepath.Join(tier2, ".pool-lanes", "slot-0")
			binDir := filepath.Join(root, "bin")
			for _, d := range []string{laneDir, poolSlot, binDir} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// Symlink <lane-root>/<item>/worktree -> <tier2>/.pool-lanes/slot-0.
			workLink := filepath.Join(laneDir, "worktree")
			if err := os.Symlink(poolSlot, workLink); err != nil {
				t.Fatalf("symlink worktree: %v", err)
			}

			// Stage brief.md and its siblings in <lane-root>/<item>/ (NOT in .pool-lanes/).
			wantBrief := filepath.Join(laneDir, "brief.md")
			if err := os.WriteFile(wantBrief, []byte(minimalPiBrief), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(laneDir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(laneDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			// Poison .pool-lanes/brief.md absence check: ensure it does NOT exist.
			poolBrief := filepath.Join(tier2, ".pool-lanes", "brief.md")
			if _, err := os.Stat(poolBrief); !os.IsNotExist(err) {
				t.Fatalf("unexpected file at %s", poolBrief)
			}

			// Fake pi records BOARD_DRAIN_BRIEF, TILLR_BRIEF_PATH, pwd -P, and stdin.
			captureFile := filepath.Join(root, "captured.json")
			fakePi := `#!/bin/sh
cat > "` + filepath.Join(root, "stdin-brief.md") + `"
printf '{"board_drain_brief":"%s","tillr_brief_path":"%s","pwd":"%s"}\n' \
  "${BOARD_DRAIN_BRIEF:-}" "${TILLR_BRIEF_PATH:-}" "$(pwd -P)" > "` + captureFile + `"
printf '%s\n' '{"type":"turn_start"}' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"RESULT: done"}]}}'
exit 0
`
			if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte(fakePi), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("TILLR_PI_BUILDS_DIR", "")
			t.Setenv("TILLR_PI_AGENT_DIRS_DIR", "")

			cmd := []string{adapter, "--backend", "pi-scout", "--model", "fixture/model", "--effort", "low"}
			cmd = append(cmd, tc.extraArgs...)
			env, err := run.Exec(context.Background(), s, run.Request{
				RunID:      "run-symlink-brief-" + tc.name,
				ItemID:     "item-pool-1",
				LaneID:     "item-pool-1",
				Backend:    "pi-scout",
				WorkingDir: "worktree",
				Command:    cmd,
			}, run.ExecOptions{
				LaneRoot:    laneRoot,
				BackendsDir: backendsDir,
				Now:         time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var rec run.Record
			if err := json.Unmarshal(env.Payload, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.ExitCode == nil || *rec.ExitCode != 0 {
				logRaw, _ := os.ReadFile(filepath.Join(laneDir, "run-symlink-brief-"+tc.name+".log"))
				t.Fatalf("exit code = %v (end_cause=%s), want 0; stderr_tail=%q; log=%s", rec.ExitCode, rec.EndCause, rec.StderrTail, string(logRaw))
			}

			rawCap, err := os.ReadFile(captureFile)
			if err != nil {
				t.Fatalf("read capture: %v", err)
			}
			var got struct {
				BoardDrainBrief string `json:"board_drain_brief"`
				TillrBriefPath  string `json:"tillr_brief_path"`
				Pwd             string `json:"pwd"`
			}
			if err := json.Unmarshal(rawCap, &got); err != nil {
				t.Fatalf("decode capture %q: %v", string(rawCap), err)
			}
			wantRealBrief, err := filepath.EvalSymlinks(wantBrief)
			if err != nil {
				t.Fatal(err)
			}
			wantRealSlot, err := filepath.EvalSymlinks(poolSlot)
			if err != nil {
				t.Fatal(err)
			}
			if got.Pwd != wantRealSlot {
				t.Errorf("child pwd -P = %q, want pooled slot %q", got.Pwd, wantRealSlot)
			}
			if got.BoardDrainBrief != wantRealBrief {
				t.Errorf("BOARD_DRAIN_BRIEF = %q, want %q (not .pool-lanes/brief.md)", got.BoardDrainBrief, wantRealBrief)
			}
			if !filepath.IsAbs(got.TillrBriefPath) || got.TillrBriefPath != wantBrief {
				t.Errorf("TILLR_BRIEF_PATH = %q, want absolute %q", got.TillrBriefPath, wantBrief)
			}
			stdinBrief, err := os.ReadFile(filepath.Join(root, "stdin-brief.md"))
			if err != nil {
				t.Fatalf("read stdin brief: %v", err)
			}
			if string(stdinBrief) != minimalPiBrief {
				t.Errorf("stdin brief mismatch: got %q", string(stdinBrief))
			}
		})
	}
}
