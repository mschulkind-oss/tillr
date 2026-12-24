package land

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func historyGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tillr Test", "GIT_AUTHOR_EMAIL=tillr-test@example.invalid",
		"GIT_COMMITTER_NAME=Tillr Test", "GIT_COMMITTER_EMAIL=tillr-test@example.invalid",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func historyRepo(t *testing.T) (*Trunk, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	historyGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "seed"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	historyGit(t, dir, "add", "seed")
	historyGit(t, dir, "commit", "-q", "-m", "seed")
	tr, err := OpenTrunk(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tr, dir, historyGit(t, dir, "rev-parse", "HEAD")
}

func TestBoundedFirstParentSpanStopsAtCapAndKeepsTip(t *testing.T) {
	tr, dir, base := historyRepo(t)
	base = base[:40]
	tip := base
	tree := historyGit(t, dir, "rev-parse", "HEAD^{tree}")[:40]
	for i := 0; i <= trunkFirstParentWalkLimit; i++ {
		out := historyGit(t, dir, "commit-tree", tree, "-p", tip, "-m", strconv.Itoa(i))
		tip = out[:40]
	}
	var walks [][]string
	OwnerHooks.GitCall = func(_ string, args []string) {
		if len(args) > 0 && args[0] == "rev-list" {
			walks = append(walks, slices.Clone(args))
		}
	}
	t.Cleanup(ResetOwnerHooks)
	commits, complete, err := tr.firstParentSpan(base, tip)
	if err != nil {
		t.Fatal(err)
	}
	if complete || len(commits) != trunkFirstParentWalkLimit || commits[len(commits)-1] != tip {
		t.Fatalf("bounded span complete=%v len=%d last=%q tip=%q", complete, len(commits), commits[len(commits)-1], tip)
	}
	if len(walks) != 1 || !slices.Contains(walks[0], "--first-parent") ||
		!slices.Contains(walks[0], "--max-count="+strconv.Itoa(trunkFirstParentWalkLimit+1)) {
		t.Fatalf("unbounded walk arguments: %v", walks)
	}
}

func TestHistoryAncestorUsesBoundedWalkAndExactFallback(t *testing.T) {
	tr, dir, base := historyRepo(t)
	base = base[:40]
	tip := base
	tree := historyGit(t, dir, "rev-parse", base+"^{tree}")[:40]
	for i := 0; i <= trunkFirstParentWalkLimit; i++ {
		out := historyGit(t, dir, "commit-tree", tree, "-p", tip, "-m", strconv.Itoa(i))
		tip = out[:40]
	}
	var calls [][]string
	OwnerHooks.GitCall = func(_ string, args []string) { calls = append(calls, slices.Clone(args)) }
	t.Cleanup(ResetOwnerHooks)
	ok, err := tr.historyAncestor(base, tip)
	if err != nil || !ok {
		t.Fatalf("ancestor fallback = %v, %v", ok, err)
	}
	if len(calls) != 2 || calls[0][0] != "rev-list" || calls[1][0] != "merge-base" {
		t.Fatalf("history ancestor commands = %v", calls)
	}
	if !slices.Contains(calls[0], "--first-parent") ||
		!slices.Contains(calls[0], "--max-count="+strconv.Itoa(trunkFirstParentWalkLimit)) {
		t.Fatalf("history ancestor walk is not bounded: %v", calls[0])
	}
}

func TestLostLandingPatchMatchUsesBoundedFirstParentCommits(t *testing.T) {
	tr, dir, base := historyRepo(t)
	base = base[:40]
	if err := os.WriteFile(filepath.Join(dir, "landed"), []byte("landed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	historyGit(t, dir, "add", "landed")
	historyGit(t, dir, "commit", "-q", "-m", "landed")
	old := historyGit(t, dir, "rev-parse", "HEAD")[:40]
	historyGit(t, dir, "reset", "--hard", base)
	if err := os.WriteFile(filepath.Join(dir, "landed"), []byte("landed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	historyGit(t, dir, "add", "landed")
	historyGit(t, dir, "commit", "-q", "--date=2000-01-02T00:00:00Z", "-m", "rebased landed")
	tip := historyGit(t, dir, "rev-parse", "HEAD")[:40]
	if old == tip {
		t.Fatal("test fixture did not rewrite the landing")
	}
	var historyCommands [][]string
	OwnerHooks.GitCall = func(_ string, args []string) {
		if len(args) > 0 && (args[0] == "rev-list" || args[0] == "log") {
			historyCommands = append(historyCommands, slices.Clone(args))
		}
	}
	t.Cleanup(ResetOwnerHooks)
	lost, err := tr.hasLostLandingInSpan(base, old, tip, landedHistory{landed: map[string]bool{old: true}})
	if err != nil || lost {
		t.Fatalf("rebased landing lost=%v err=%v", lost, err)
	}
	for _, args := range historyCommands {
		if args[0] == "rev-list" {
			if !slices.Contains(args, "--first-parent") || !slices.ContainsFunc(args, func(arg string) bool {
				return len(arg) > len("--max-count=") && arg[:len("--max-count=")] == "--max-count="
			}) {
				t.Fatalf("unbounded rev-list: %v", args)
			}
		}
		if args[0] == "log" && slices.Contains(args, base+".."+tip) {
			t.Fatalf("patch log traversed an unbounded range: %v", args)
		}
	}
}
