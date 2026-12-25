package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// piAgentDir is the agent directory a pi run's rig stages under its repository root. Its sessions
// entry is a symlink into <repo>/.yolo, as the deployed agent keeps it.
func piAgentDir(r *laneRig) string {
	return filepath.Join(r.root, ".yolo", "unified-home", ".pi", "agent")
}

// agentRig stages the rig with a pi agent directory whose sessions entry is a symlink into
// <repo>/.yolo. pinChild says whether the run pins this lane's pi child output directory; the
// output directory itself is not created, as at install time it is not yet. protectedName, when
// set, lists a file in that output directory as a lanes.protected_paths entry.
func agentRig(t *testing.T, pinChild bool, protectedName string) *laneRig {
	t.Helper()
	return newLaneRigMutated(t, true, func(r *laneRig, spec *LaneShimSpec) {
		agent := piAgentDir(r)
		store := filepath.Join(r.root, ".yolo", "sessions-store")
		mustMkdir(t, agent, store)
		if err := os.Symlink(store, filepath.Join(agent, "sessions")); err != nil {
			t.Fatal(err)
		}
		if !pinChild {
			return
		}
		out := piChildOutputDir(agent, r.lane1)
		spec.ChildOutputDir = out
		if protectedName != "" {
			spec.ProtectedPaths = []string{filepath.Join(out, protectedName)}
		}
	})
}

// A pi child writes its output file into its own output directory: the copy succeeds with no
// refusal and no bypass recorded.
func TestPiSubagentOutputCopyNeedsNoBypass(t *testing.T) {
	r := agentRig(t, true, "")
	out := piChildOutputDir(piAgentDir(r), r.lane1)
	src := filepath.Join(r.lane1, "context-src.md")
	mustWrite(t, src, "findings\n", 0o644)
	// Pi creates the output directory before the child writes into it.
	if _, errOut, code := r.sh(t, "mkdir -p "+out+" && cp "+src+" "+out+"/context.md"); code != 0 {
		t.Fatalf("cp into the pi child output directory: exit %d: %s", code, errOut)
	}
	if !exists(filepath.Join(out, "context.md")) {
		t.Fatalf("the child's output file was not written under %s", out)
	}
	if log := r.refusals(t); strings.Contains(log, `"kind":"shim.refusal"`) || strings.Contains(log, `"kind":"shim.bypass"`) {
		t.Errorf("a granted copy was still recorded as a refusal or bypass: %q", log)
	}
}

// The grant is narrow: every other copy under the same repository root stays refused.
func TestPiChildOutputGrantIsNarrow(t *testing.T) {
	r := agentRig(t, true, "")
	agent := piAgentDir(r)
	out := piChildOutputDir(agent, r.lane1)
	otherLane := piChildOutputDir(agent, r.lane2)
	src := filepath.Join(r.lane1, "context-src.md")
	mustWrite(t, src, "findings\n", 0o644)
	cases := []struct {
		name   string
		target string
	}{
		{"another lane's session output directory", filepath.Join(otherLane, "context.md")},
		{"this lane's session directory outside outputs", filepath.Join(filepath.Dir(out), "elsewhere", "context.md")},
		{"another path under the repository's .yolo", filepath.Join(r.root, ".yolo", "other", "context.md")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Dir(tc.target)
			_, errOut, code := r.sh(t, "mkdir -p "+dir+" && cp "+src+" "+tc.target)
			if code != 1 || !strings.Contains(errOut, "protected-path") {
				t.Fatalf("exit %d, want a protected-path refusal: %s", code, errOut)
			}
			if exists(tc.target) {
				t.Errorf("%s was written despite the refusal", tc.target)
			}
		})
	}
}

// A path listed in lanes.protected_paths stays refused even inside the granted directory.
func TestPiChildOutputGrantKeepsProtectedPaths(t *testing.T) {
	r := agentRig(t, true, "blocked.md")
	out := piChildOutputDir(piAgentDir(r), r.lane1)
	src := filepath.Join(r.lane1, "context-src.md")
	mustWrite(t, src, "findings\n", 0o644)
	_, errOut, code := r.sh(t, "mkdir -p "+out+" && cp "+src+" "+out+"/blocked.md")
	if code != 1 || !strings.Contains(errOut, "protected-path") {
		t.Fatalf("exit %d, want a protected-path refusal: %s", code, errOut)
	}
	if exists(filepath.Join(out, "blocked.md")) {
		t.Errorf("a protected path was written despite the refusal")
	}
}

// The worker cannot supply its own grant: config.env pins the value, so a worker-set
// TILLR_CHILD_OUTPUT_DIR names nothing.
func TestPiChildOutputGrantIgnoresWorkerEnvironment(t *testing.T) {
	r := agentRig(t, true, "")
	evil := filepath.Join(r.root, ".yolo", "evil")
	src := filepath.Join(r.lane1, "context-src.md")
	mustWrite(t, src, "findings\n", 0o644)
	_, errOut, code := r.run(t, []string{"TILLR_CHILD_OUTPUT_DIR=" + evil}, "/bin/sh", "-c",
		"mkdir -p "+evil+" && cp "+src+" "+evil+"/context.md")
	if code != 1 || !strings.Contains(errOut, "protected-path") {
		t.Fatalf("exit %d, want a protected-path refusal: %s", code, errOut)
	}
	if exists(filepath.Join(evil, "context.md")) {
		t.Errorf("a worker-named directory was granted")
	}
}

// A run whose adapter is not pi pins no child output directory, so the same copy is refused.
func TestNonPiRunGetsNoChildOutputGrant(t *testing.T) {
	r := agentRig(t, false, "")
	out := piChildOutputDir(piAgentDir(r), r.lane1)
	src := filepath.Join(r.lane1, "context-src.md")
	mustWrite(t, src, "findings\n", 0o644)
	_, errOut, code := r.sh(t, "mkdir -p "+out+" && cp "+src+" "+out+"/context.md")
	if code != 1 || !strings.Contains(errOut, "protected-path") {
		t.Fatalf("exit %d, want a protected-path refusal on a non-pi run: %s", code, errOut)
	}
	if exists(filepath.Join(out, "context.md")) {
		t.Errorf("a non-pi run wrote into the pi child output directory")
	}
}

// piChildOutputDir names the directory exactly as run-pi names its session directory, and
// answers nothing when no agent directory is stated.
func TestPiChildOutputDirNaming(t *testing.T) {
	if got := piChildOutputDir("", "/workspace/.tillr/lanes/x/worktree"); got != "" {
		t.Errorf("no agent directory: got %q, want empty", got)
	}
	got := piChildOutputDir("/agent", "/workspace/.tillr/lanes/x/worktree")
	want := "/agent/sessions/--workspace-.tillr-lanes-x-worktree--/subagent-artifacts/outputs"
	if got != want {
		t.Errorf("piChildOutputDir = %q, want %q", got, want)
	}
}
