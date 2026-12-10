package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestForkFenceNarrowsOnlyTheRecordedTarget(t *testing.T) {
	t.Parallel()
	target := checkoutForDelivery(t.TempDir(), "lane-3", deliveryDecision{Kind: "fork", Fork: "pi"})
	fence := itemDeliveryFence(target, []string{".forks/lanes/lane-1/pi-subagents/", ".forks/lanes/lane-1/pi/src/"})
	if len(fence) != 1 || fence[0] != ".forks/lanes/lane-3/pi/src/" {
		t.Fatalf("fence = %v", fence)
	}
}

// A fork checkout is a repository inside this one, so its diff names paths relative to the
// checkout while the fence is repo-relative. The prefix is what joins the two spellings.
//
// The prefix is a fact about REPOSITORIES, not about path shapes, so this test builds a
// real one: a repository with a fork checkout inside it. It used to assert against a
// `/repo` that does not exist, which is why it could not tell "a checkout of another
// repository" from "a path with .forks in it".
func TestFencePrefixNamesOnlyACheckoutInsideTheRepository(t *testing.T) {
	t.Parallel()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	writeForkFile(t, filepath.Join(root, "README.md"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "base")

	fork := filepath.Join(root, ".forks", "lanes", "lane-1", "pi")
	if err := os.MkdirAll(fork, 0o755); err != nil {
		t.Fatalf("creating the fork checkout failed: %v", err)
	}
	runGit(t, fork, "init", "-b", "main")

	loop := &Loop{cfg: LoopConfig{Root: root}}
	if got, want := loop.fencePrefix(context.Background(), fork), ".forks/lanes/lane-1/pi/"; got != want {
		t.Fatalf("the fork checkout's prefix is %q, want %q", got, want)
	}

	// A worktree of the main repository is inside `root` and is still not a checkout of
	// another repository, so it gains no prefix.
	worktree := filepath.Join(root, ".tillr", "lanes", "lane-1", "worktree")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("creating the lane directory failed: %v", err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane-1", worktree, "main")
	if got := loop.fencePrefix(context.Background(), worktree); got != "" {
		t.Fatalf("the lane worktree's prefix is %q, want empty", got)
	}

	for _, outside := range []string{
		filepath.Join(root, "..", "elsewhere", "pi"),
		root,
	} {
		if got := loop.fencePrefix(context.Background(), outside); got != "" {
			t.Fatalf("the prefix for %s is %q, want empty", outside, got)
		}
	}
	if !insideFence(".forks/lanes/lane-1/pi/src/foo.ts", []string{".forks/lanes/lane-1/pi"}) {
		t.Fatalf("a file under the checkout is outside a fence that names the checkout")
	}
}

// A fork checkout is a repository of its own, so its diff names paths relative to that
// checkout while the fence is repo-relative. The fence check joins the two spellings: a
// file under the checkout is inside a fence that names the checkout, and a file the fence
// does not name is reported with the repo-relative path an operator can find.
func TestFenceViolationScopesAForkCheckoutToItsRepoRelativePath(t *testing.T) {
	t.Parallel()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	writeForkFile(t, filepath.Join(root, "README.md"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "base")

	fork := filepath.Join(root, ".forks", "lanes", "lane-1", "pi")
	if err := os.MkdirAll(filepath.Join(fork, "src"), 0o755); err != nil {
		t.Fatalf("creating the fork checkout failed: %v", err)
	}
	runGit(t, fork, "init", "-b", "main")
	writeForkFile(t, filepath.Join(fork, "src", "foo.ts"), "base\n")
	runGit(t, fork, "add", ".")
	runGit(t, fork, "commit", "-m", "base")
	base := runGit(t, fork, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(fork, "src", "foo.ts"), "changed\n")
	runGit(t, fork, "commit", "-qam", "change")
	head := runGit(t, fork, "rev-parse", "HEAD")

	laneRoot := filepath.Join(scratchUnderDurable(t), "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatalf("creating the lane directory failed: %v", err)
	}
	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}
	candidate := Candidate{ItemID: "item", LaneID: "lane-1", RunID: "run", Worktree: fork, BaseSHA: base, HeadSHA: head}

	if err := os.WriteFile(filepath.Join(laneDir, FenceFile), []byte(".forks/lanes/lane-1/pi\n"), 0o644); err != nil {
		t.Fatalf("writing the fence failed: %v", err)
	}
	escape, err := loop.fenceViolation(context.Background(), candidate)
	if err != nil {
		t.Fatalf("reading the fence failed: %v", err)
	}
	if escape != "" {
		t.Fatalf("a change inside the fork checkout was refused: %s", escape)
	}

	if err := os.WriteFile(filepath.Join(laneDir, FenceFile), []byte("docs/\n"), 0o644); err != nil {
		t.Fatalf("writing the fence failed: %v", err)
	}
	escape, err = loop.fenceViolationAt(context.Background(), candidate, filepath.Join(laneDir, FenceFile))
	if err != nil {
		t.Fatalf("reading the fence failed: %v", err)
	}
	if !strings.Contains(escape, ".forks/lanes/lane-1/pi/src/foo.ts") {
		t.Fatalf("the escape does not name the repo-relative path: %q", escape)
	}
	// A lane-3 dispatch's rebound fence does not authorize a candidate in lane-1.
	if err := os.WriteFile(filepath.Join(laneDir, FenceFile), []byte(".forks/lanes/lane-3/pi/\n"), 0644); err != nil {
		t.Fatal(err)
	}
	escape, err = loop.fenceViolationAt(context.Background(), candidate, filepath.Join(laneDir, FenceFile))
	if err != nil || !strings.Contains(escape, ".forks/lanes/lane-1/pi/src/foo.ts") {
		t.Fatalf("a sibling checkout escaped the rebound fence check: escape=%q error=%v", escape, err)
	}
}

// A worktree of the main repository is not a repository of its own: its diff is already
// repo-relative, so the fence check must not prefix it. Measured 2026-11-14, take 7: every
// candidate came back `boundary-scope-escape` naming a path that was inside its fence,
// because the lane worktree at <root>/.tillr/lanes/<lane>/worktree was prefixed with its
// own repo-relative path. This is the case the fork test above could not fail on, since
// every checkout it builds is a separate repository.
func TestFenceViolationAcceptsAMainRepoWorktree(t *testing.T) {
	t.Parallel()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-view"), 0o755); err != nil {
		t.Fatalf("creating the directory failed: %v", err)
	}
	writeForkFile(t, filepath.Join(root, "tools", "tillr-view", "README.md"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "base")

	laneRoot := filepath.Join(root, ".tillr", "lanes")
	worktree := filepath.Join(laneRoot, "lane-1", "worktree")
	if err := os.MkdirAll(filepath.Join(laneRoot, "lane-1"), 0o755); err != nil {
		t.Fatalf("creating the lane directory failed: %v", err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane-1", worktree, "main")
	base := runGit(t, worktree, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(worktree, "tools", "tillr-view", "README.md"), "changed\n")
	runGit(t, worktree, "commit", "-qam", "change")
	head := runGit(t, worktree, "rev-parse", "HEAD")

	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}
	candidate := Candidate{ItemID: "item", LaneID: "lane-1", RunID: "run", Worktree: worktree, BaseSHA: base, HeadSHA: head}
	if err := os.WriteFile(filepath.Join(laneRoot, "lane-1", FenceFile), []byte("tools/tillr-view/\n"), 0o644); err != nil {
		t.Fatalf("writing the fence failed: %v", err)
	}
	escape, err := loop.fenceViolation(context.Background(), candidate)
	if err != nil {
		t.Fatalf("reading the fence failed: %v", err)
	}
	if escape != "" {
		t.Fatalf("a change inside the lane worktree was refused: %s", escape)
	}

	if err := os.WriteFile(filepath.Join(laneRoot, "lane-1", FenceFile), []byte("docs/\n"), 0o644); err != nil {
		t.Fatalf("writing the fence failed: %v", err)
	}
	escape, err = loop.fenceViolationAt(context.Background(), candidate, filepath.Join(laneRoot, "lane-1", FenceFile))
	if err != nil {
		t.Fatalf("reading the fence failed: %v", err)
	}
	if !strings.Contains(escape, "tools/tillr-view/README.md") {
		t.Fatalf("the escape does not name the repo-relative path: %q", escape)
	}
	if strings.Contains(escape, ".tillr/lanes/lane-1/worktree/tools/tillr-view/README.md") {
		t.Fatalf("the escape names the worktree's own path, not the repo-relative one: %q", escape)
	}
}

func hasGitCommitSubcommand(args []string) bool {
	for _, arg := range args {
		if arg == "commit" || arg == "commit-tree" {
			return true
		}
	}
	return false
}

func clearGitRepoEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
			"GIT_PREFIX", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func requireFixtureCommitRepo(t testing.TB, dir string, args []string) {
	t.Helper()
	if !hasGitCommitSubcommand(args) {
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("resolving fixture git dir %q: %v", dir, err)
	}
	cmd := exec.Command("git", "-C", absDir, "rev-parse", "--git-dir")
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range clearGitRepoEnv(os.Environ()) {
		if strings.HasPrefix(entry, "GIT_CEILING_DIRECTORIES=") {
			continue
		}
		env = append(env, entry)
	}
	cmd.Env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(absDir))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("refusing git %v in %s: directory is not its own repository (%v: %s)", args, dir, err, strings.TrimSpace(string(out)))
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return runGitEnv(t, dir, nil, args...)
}

// fixedGitDates pins both commit dates so a rebuilt commit has the same hash; it is passed to
// runGitEnv as that one git child's environment rather than set on the whole process.
var fixedGitDates = []string{"GIT_AUTHOR_DATE=2026-11-15T00:00:00Z", "GIT_COMMITTER_DATE=2026-11-15T00:00:00Z"}

// runGitEnv is runGit with extra NAME=value entries for this one git child only.
func runGitEnv(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	requireFixtureCommitRepo(t, dir, args)
	if len(env) == 0 {
		if out, err, handled := boundaryPkg.RevParseFast(dir, args...); handled && err == nil {
			return strings.TrimSpace(out)
		}
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(clearGitRepoEnv(os.Environ()),
		"GIT_AUTHOR_NAME=tillr", "GIT_AUTHOR_EMAIL=tillr@example.invalid",
		"GIT_COMMITTER_NAME=tillr", "GIT_COMMITTER_EMAIL=tillr@example.invalid"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeForkFile(t *testing.T, path, body string) {
	t.Helper()
	if err := writeForkSafe(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s failed: %v", path, err)
	}
}

// sharedTempDirs holds the directories shared test binaries are built into, so the
// package's TestMain can remove them when the run ends.
var (
	sharedTempDirsMu sync.Mutex
	sharedTempDirs   []string
)

func registerSharedTempDir(dir string) {
	sharedTempDirsMu.Lock()
	defer sharedTempDirsMu.Unlock()
	sharedTempDirs = append(sharedTempDirs, dir)
}

func removeSharedTempDirs() {
	sharedTempDirsMu.Lock()
	defer sharedTempDirsMu.Unlock()
	for _, dir := range sharedTempDirs {
		_ = os.RemoveAll(dir)
	}
	sharedTempDirs = nil
}

var (
	forkTestLandBinOnce sync.Once
	forkTestLandBinPath string
	forkTestLandBinErr  error
)

func forkTestLandBin(t *testing.T) string {
	t.Helper()
	declareSiblingInputs(t)
	forkTestLandBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-land-bin-")
		if err != nil {
			forkTestLandBinErr = err
			return
		}
		registerSharedTempDir(dir)
		bin := filepath.Join(dir, "tillr-land")
		build := exec.Command("go", "build", "-o", bin, ".")
		build.Dir = filepath.Join("..", "..", "tillr-land")
		if out, err := build.CombinedOutput(); err != nil {
			forkTestLandBinErr = os.ErrInvalid
			t.Logf("build tillr-land: %v: %s", err, out)
			return
		}
		forkTestLandBinPath = bin
	})
	if forkTestLandBinErr != nil {
		t.Fatalf("build tillr-land failed: %v", forkTestLandBinErr)
	}
	return forkTestLandBinPath
}

func TestForkLandCandidateObservesPatchRefWhenMainMoved(t *testing.T) {
	t.Parallel()
	_, _ = repositoryFile(t, "tools/tillr-loop/go.mod")
	scratch := scratchUnderDurable(t)
	bin := forkTestLandBin(t)

	root := filepath.Join(scratch, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "-q", "-b", "main")
	writeForkFile(t, filepath.Join(root, "base.txt"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base")
	writeForkFile(t, filepath.Join(root, "main-moved.txt"), "moved\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "main moved independently")
	mainMoved := runGit(t, root, "rev-parse", "main")

	fork := filepath.Join(root, ".forks", "lanes", "lane-1", "pi")
	if err := os.MkdirAll(fork, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, fork, "init", "-q", "-b", "main")
	writeForkFile(t, filepath.Join(fork, "fork.txt"), "fork base\n")
	runGit(t, fork, "add", ".")
	runGit(t, fork, "commit", "-qm", "fork base")
	patchBase := runGit(t, fork, "rev-parse", "HEAD")
	runGit(t, root, "fetch", "--no-tags", "-q", fork, "HEAD:refs/heads/patch/pi")

	writeForkFile(t, filepath.Join(fork, "fork.txt"), "fork change\n")
	runGit(t, fork, "add", ".")
	runGit(t, fork, "commit", "-qm", "feat: fork change")
	patchHead := runGit(t, fork, "rev-parse", "HEAD")
	patchTree := runGit(t, fork, "rev-parse", "HEAD^{tree}")
	runGit(t, root, "fetch", "--no-tags", "-q", fork, patchHead)

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(laneDir, TargetFile), fork+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemFenceFile), ".forks/lanes/lane-1/pi/\n")

	db := filepath.Join(scratch, "state.db")
	st, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	run := "run-item-fork-a1"
	payload, err := json.Marshal(map[string]any{
		"verdict_id":      "verdict-fork",
		"plan_id":         "plan-fork",
		"registry_digest": "sha256:fixture",
		"base_sha":        patchBase,
		"tree_sha":        patchTree,
		"result":          "pass",
		"checks":          []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := record.Encode(record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "gate.verdict",
		ID:            "verdict-fork",
		Producer:      record.Producer{System: record.System, Utility: "gate", Version: "0.1.0"},
		CreatedAt:     time.Date(2026, 11, 17, 2, 8, 36, 0, time.UTC),
		Payload:       payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeRunRecord(t, RunDir(root, run), string(verdict))

	steps := &ProcessSteps{
		Root:           root,
		Store:          db,
		Now:            time.Now,
		ItemBin:        executable(t, ""),
		LandProgram:    "tillr-loop land --store " + db + " --tillr-land " + bin,
		VerdictProgram: executable(t, ""),
	}
	l, err := NewLoop(LoopConfig{
		Root:     root,
		Store:    db,
		LaneRoot: filepath.Join(root, ".tillr", "lanes"),
		Lanes:    []string{"lane-1"},
		Policy:   minimalDrainPolicy(),
		Steps:    steps,
		Stage:    noopStager{},
		Now:      time.Now,
	})
	if err != nil {
		t.Fatalf("NewLoop: %v", err)
	}
	ctx := context.Background()
	if _, err := l.observeTrunk(ctx, ""); err != nil {
		t.Fatalf("observeTrunk: %v", err)
	}

	var res LoopResult
	_, landed, err := l.landCandidate(ctx, Candidate{
		ItemID:   "item-fork",
		LaneID:   "lane-1",
		RunID:    run,
		Worktree: fork,
		BaseRef:  "refs/heads/patch/pi",
		BaseSHA:  patchBase,
		HeadSHA:  patchHead,
	}, &res, nil)
	if err != nil || !landed {
		t.Fatalf("landCandidate failed for fork candidate when main moved independently: landed=%v err=%v", landed, err)
	}
	if gotMain := runGit(t, root, "rev-parse", "main"); gotMain != mainMoved {
		t.Fatalf("main moved from %s to %s", mainMoved, gotMain)
	}
	if gotPatchTree := runGit(t, root, "rev-parse", "refs/heads/patch/pi^{tree}"); gotPatchTree != patchTree {
		t.Fatalf("patch/pi tree = %s, want %s", gotPatchTree, patchTree)
	}
	st, err = store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var observed, lost string
		if err := r.QueryRow(`SELECT observed_tip, lost_tip FROM trunk_history WHERE id=1`).Scan(&observed, &lost); err != nil {
			return err
		}
		if observed != mainMoved || lost != "" {
			t.Fatalf("trunk_history modified by fork landing: observed=%s lost=%s, want observed=%s lost=''", observed, lost, mainMoved)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
