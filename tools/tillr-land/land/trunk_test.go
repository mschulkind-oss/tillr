package land_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

// The identity a fixture repository deploys. It is the value every fixture commit is made
// with, so a squash that publishes the deployed identity is visible as a commit whose
// author and committer are this, and a squash that copied the lane's would be a different
// one.
const (
	fixtureName  = "tillr"
	fixtureEmail = "tillr@example.invalid"
)

func gitEnv() []string {
	env := os.Environ()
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

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gitAs(t, dir, fixtureName, fixtureEmail, args...)
}

func requireFixtureCommitRepo(t testing.TB, dir string, args []string) {
	t.Helper()
	commit := false
	for _, arg := range args {
		if arg == "commit" || arg == "commit-tree" {
			commit = true
			break
		}
	}
	if !commit {
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("resolving fixture git dir %q: %v", dir, err)
	}
	cmd := exec.Command("git", "-C", absDir, "rev-parse", "--git-dir")
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range gitEnv() {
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

func gitAs(t *testing.T, dir, name, email string, args ...string) string {
	t.Helper()
	requireFixtureCommitRepo(t, dir, args)
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitEnv(),
		"GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s failed: %v", path, err)
	}
}

// deployIdentity points the test process's git at a config file that states the identity a
// landing publishes, which is the scope LandingIdentity reads.
func deployIdentity(t *testing.T) {
	t.Helper()
	path := filepath.Join(scratch(t), "gitconfig")
	write(t, path, "[user]\n\tname = "+fixtureName+"\n\temail = "+fixtureEmail+"\n")
	t.Setenv("GIT_CONFIG_GLOBAL", path)
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "")
	}
}

// repo is a trunk at base with a candidate branch one commit ahead, and the trunk checked
// out at base: the state every landing starts from.
type repo struct {
	dir     string
	base    string
	head    string
	headTre string
}

func newRepo(t *testing.T) repo {
	t.Helper()
	deployIdentity(t)
	dir := scratch(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "base.txt"), "base\n")
	git(t, dir, "add", "base.txt")
	git(t, dir, "commit", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "-b", "candidate")
	write(t, filepath.Join(dir, "candidate.txt"), "candidate\n")
	git(t, dir, "add", "candidate.txt")
	git(t, dir, "commit", "-m", "candidate")
	head := git(t, dir, "rev-parse", "HEAD")
	headTree := git(t, dir, "rev-parse", "HEAD^{tree}")
	git(t, dir, "checkout", "main")
	return repo{dir: dir, base: base, head: head, headTre: headTree}
}

func (r repo) trunk(t *testing.T) *land.Trunk {
	t.Helper()
	trunk, err := land.OpenTrunk(r.dir)
	if err != nil {
		t.Fatalf("opening the trunk: %v", err)
	}
	return trunk
}

// TestSquashWritesOneCommitWithNoItemTrailerAndTheDeployedIdentity is the whole of landing
// principle 10's squash: one commit, authored and committed by the deployed identity, that
// carries the head's message and names no queue item (ruling D-RS3: commits never carry a
// `Tillr-Item:` trailer; the shared receipt is the item block's absence).
func TestSquashWritesOneCommitWithNoItemTrailerAndTheDeployedIdentity(t *testing.T) {
	r := newRepo(t)
	trunk := r.trunk(t)
	at := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	squash, err := trunk.Squash(r.base, r.base, r.head, at)
	if err != nil {
		t.Fatalf("squashing: %v", err)
	}
	if squash.Conflicted() {
		t.Fatalf("a change onto its own base conflicted: %v", squash.Conflicts)
	}
	if got := git(t, r.dir, "rev-parse", squash.Commit+"^{tree}"); got != r.headTre {
		t.Fatalf("the squash tree is %s, want the head's tree %s", got, r.headTre)
	}
	if got := git(t, r.dir, "rev-parse", squash.Commit+"^"); got != r.base {
		t.Fatalf("the squash parent is %s, want the trunk %s", got, r.base)
	}
	message := git(t, r.dir, "log", "-1", "--format=%B", squash.Commit)
	if strings.Contains(message, "Tillr-Item") {
		t.Fatalf("the squash commit carries an item trailer:\n%s", message)
	}
	if !strings.Contains(message, "candidate") {
		t.Fatalf("the squash dropped the head's message:\n%s", message)
	}
	identity := git(t, r.dir, "log", "-1", "--format=%an <%ae>|%cn <%ce>", squash.Commit)
	want := fixtureName + " <" + fixtureEmail + ">|" + fixtureName + " <" + fixtureEmail + ">"
	if identity != want {
		t.Fatalf("the squash identity is %q, want %q", identity, want)
	}
}

// TestSquashTitlesAMultiCommitChangeAfterTheFirstCommitAndListsTheRest: when an item's
// change spans more than one commit, the squashed commit carries the first commit's subject
// and lists the remaining commits' subjects in its body.
func TestSquashTitlesAMultiCommitChangeAfterTheFirstCommitAndListsTheRest(t *testing.T) {
	r := newRepo(t)
	git(t, r.dir, "checkout", "candidate")
	write(t, filepath.Join(r.dir, "second.txt"), "second\n")
	git(t, r.dir, "add", "second.txt")
	git(t, r.dir, "commit", "-m", "test(tillr): cover edge cases")
	write(t, filepath.Join(r.dir, "third.txt"), "third\n")
	git(t, r.dir, "add", "third.txt")
	git(t, r.dir, "commit", "-m", "docs(tillr): note new behavior")
	head := git(t, r.dir, "rev-parse", "HEAD")
	git(t, r.dir, "checkout", "main")

	squash, err := r.trunk(t).Squash(r.base, r.base, head, time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("squashing: %v", err)
	}
	if got, want := git(t, r.dir, "log", "-1", "--format=%s", squash.Commit), "candidate"; got != want {
		t.Fatalf("the squash subject is %q, want %q", got, want)
	}
	wantBody := "- test(tillr): cover edge cases\n- docs(tillr): note new behavior"
	if got := git(t, r.dir, "log", "-1", "--format=%b", squash.Commit); got != wantBody {
		t.Fatalf("the squash body is %q, want %q", got, wantBody)
	}
}

// TestSquashStampsTheCommitterDateInTheMachinesLocalZone: the landing's committer date is
// the landing instant written in the zone of the machine that landed it, not in UTC, so a
// landed commit reads in the same zone as a commit made by hand on that machine (owner
// ruling, 2026-11-15). The instant itself is unchanged.
func TestSquashStampsTheCommitterDateInTheMachinesLocalZone(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("fixture", -5*60*60)
	t.Cleanup(func() { time.Local = saved })

	r := newRepo(t)
	at := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	squash, err := r.trunk(t).Squash(r.base, r.base, r.head, at)
	if err != nil {
		t.Fatalf("squashing: %v", err)
	}
	if got, want := git(t, r.dir, "log", "-1", "--format=%cI", squash.Commit), "2026-11-15T07:00:00-05:00"; got != want {
		t.Fatalf("the committer date is %s, want the landing instant in the local zone, %s", got, want)
	}
}

// TestSquashOnAConflictNamesTheConflictAndNoCommit: a change and a trunk that touched the
// same line have no tree the verdict could be carried to, so the squash names the conflict
// and writes no commit.
func TestSquashOnAConflictNamesTheConflictAndNoCommit(t *testing.T) {
	deployIdentity(t)
	dir := scratch(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "base.txt"), "base\n")
	git(t, dir, "add", "base.txt")
	git(t, dir, "commit", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "-b", "candidate")
	write(t, filepath.Join(dir, "base.txt"), "candidate\n")
	git(t, dir, "commit", "-am", "candidate")
	head := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "main")
	write(t, filepath.Join(dir, "base.txt"), "trunk\n")
	git(t, dir, "commit", "-am", "trunk")
	trunk := git(t, dir, "rev-parse", "HEAD")

	opened, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("opening the trunk: %v", err)
	}
	squash, err := opened.Squash(base, trunk, head, time.Now())
	if err != nil {
		t.Fatalf("squashing: %v", err)
	}
	if !squash.Conflicted() {
		t.Fatalf("a same-line change squashed cleanly: %+v", squash)
	}
	if squash.Commit != "" {
		t.Fatalf("a conflicted squash named a commit %s", squash.Commit)
	}
}

// TestPinAnswersTheRunRef: the ref a non-landing pins is refs/tillr/runs/<run_id>, at the
// head the landing inspected, so a garbage collection cannot take it.
func TestPinAnswersTheRunRef(t *testing.T) {
	r := newRepo(t)
	if err := r.trunk(t).Pin("run-1", r.head); err != nil {
		t.Fatalf("pinning: %v", err)
	}
	if got := git(t, r.dir, "rev-parse", "refs/tillr/runs/run-1"); got != r.head {
		t.Fatalf("refs/tillr/runs/run-1 is %s, want %s", got, r.head)
	}
}

// TestBranchRefusesADetachedHead: a landing onto no branch is a landing in the wrong place.
func TestBranchRefusesADetachedHead(t *testing.T) {
	r := newRepo(t)
	git(t, r.dir, "checkout", "--detach", r.base)
	if _, err := r.trunk(t).Branch(); err == nil {
		t.Fatal("a detached HEAD named a branch")
	}
}

// TestSquashExcludesTrunkCommitsFromMessageAndAuthorDate verifies that when base..head
// includes commits already reachable from trunk_before (for example, after restaging a lane
// onto a newer trunk while keeping an older recorded base), the squashed commit takes its
// message and author date only from commits the run made.
func TestSquashExcludesTrunkCommitsFromMessageAndAuthorDate(t *testing.T) {
	deployIdentity(t)
	dir := scratch(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "base.txt"), "base\n")
	git(t, dir, "add", "base.txt")
	git(t, dir, "commit", "--date=2026-11-25T10:00:00Z", "-m", "recorded base")
	base := git(t, dir, "rev-parse", "HEAD")

	// Advance main with another item's commit, then move trunk_before one commit further.
	write(t, filepath.Join(dir, "trunk1.txt"), "storelog\n")
	git(t, dir, "add", "trunk1.txt")
	git(t, dir, "commit", "--date=2026-11-26T09:00:00-05:00", "-m", "refactor(drain): extract internal/storelog from drain")
	restagedTrunk := git(t, dir, "rev-parse", "HEAD")

	write(t, filepath.Join(dir, "trunk2.txt"), "later\n")
	git(t, dir, "add", "trunk2.txt")
	git(t, dir, "commit", "--date=2026-11-26T10:00:00-05:00", "-m", "chore: later trunk commit")
	trunkTip := git(t, dir, "rev-parse", "HEAD")

	// Lane was restaged onto restagedTrunk, while base_sha still points at base.
	git(t, dir, "checkout", "-b", "candidate", restagedTrunk)
	write(t, filepath.Join(dir, "worker.txt"), "fix\n")
	git(t, dir, "add", "worker.txt")
	wantDate := "2026-11-26T11:30:00-05:00"
	wantSubject := "test(drain): restore strict heldBuildJudge"
	git(t, dir, "commit", "--date="+wantDate, "-m", wantSubject+"\n\nWorker body.")
	head := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "main")

	opened, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("opening trunk: %v", err)
	}
	squash, err := opened.Squash(base, trunkTip, head, time.Date(2026, 11, 26, 16, 33, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("squashing: %v", err)
	}
	if squash.Conflicted() || squash.Empty {
		t.Fatalf("unexpected squash result: %+v", squash)
	}
	if got := git(t, dir, "log", "-1", "--format=%s", squash.Commit); got != wantSubject {
		t.Fatalf("squash subject = %q, want %q", got, wantSubject)
	}
	if got := git(t, dir, "log", "-1", "--format=%b", squash.Commit); got != "Worker body." {
		t.Fatalf("squash body = %q, want %q", got, "Worker body.")
	}
	if got := git(t, dir, "log", "-1", "--format=%aI", squash.Commit); got != wantDate {
		t.Fatalf("squash author date = %q, want %q", got, wantDate)
	}

	// Also verify multi-commit run ranges exclude trunk commits.
	git(t, dir, "checkout", "candidate")
	write(t, filepath.Join(dir, "worker2.txt"), "follow-up\n")
	git(t, dir, "add", "worker2.txt")
	git(t, dir, "commit", "--date=2026-11-26T11:32:00-05:00", "-m", "test(drain): add follow-up assertion")
	head2 := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "main")

	squash2, err := opened.Squash(base, trunkTip, head2, time.Date(2026, 11, 26, 16, 35, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("squashing multi-commit range: %v", err)
	}
	if got := git(t, dir, "log", "-1", "--format=%s", squash2.Commit); got != wantSubject {
		t.Fatalf("multi-commit squash subject = %q, want %q", got, wantSubject)
	}
	wantBody2 := "Worker body.\n\n- test(drain): add follow-up assertion"
	if got := git(t, dir, "log", "-1", "--format=%b", squash2.Commit); got != wantBody2 {
		t.Fatalf("multi-commit squash body = %q, want %q", got, wantBody2)
	}
	if got := git(t, dir, "log", "-1", "--format=%aI", squash2.Commit); got != wantDate {
		t.Fatalf("multi-commit squash author date = %q, want %q", got, wantDate)
	}
}

// TestSquashAndLandUseActualMergeBaseAfterRebase reproduces TILLR-59: initial base A,
// trunk moves to B touching file X, lane rebases onto B and commits C touching the same
// line of X, and Squash/Land/RecoveredLanding are called with stale base_sha = A.
func TestSquashAndLandUseActualMergeBaseAfterRebase(t *testing.T) {
	deployIdentity(t)
	dir := scratch(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "x.txt"), "v1\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "initial base A")
	baseA := git(t, dir, "rev-parse", "HEAD")

	// Trunk moves to B touching x.txt.
	write(t, filepath.Join(dir, "x.txt"), "v2 from trunk B\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "trunk B updates x.txt")
	trunkB := git(t, dir, "rev-parse", "HEAD")

	// Lane rebases onto B and commits C modifying the same line of x.txt.
	git(t, dir, "checkout", "-b", "candidate", trunkB)
	write(t, filepath.Join(dir, "x.txt"), "v3 from rebased lane C\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "feat: update x.txt after rebase")
	headC := git(t, dir, "rev-parse", "HEAD")
	headCTree := git(t, dir, "rev-parse", "HEAD^{tree}")
	git(t, dir, "checkout", "main")

	opened, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("opening trunk: %v", err)
	}
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

	squash, err := opened.Squash(baseA, trunkB, headC, at)
	if err != nil {
		t.Fatalf("Squash with stale base A failed: %v", err)
	}
	if squash.Conflicted() || squash.Empty {
		t.Fatalf("Squash with stale base A = %+v, want clean non-empty squash", squash)
	}
	if squash.Tree != headCTree {
		t.Fatalf("squash tree = %s, want %s", squash.Tree, headCTree)
	}
	if got := git(t, dir, "show", squash.Commit+":x.txt"); got != "v3 from rebased lane C" {
		t.Fatalf("squashed x.txt = %q, want %q", got, "v3 from rebased lane C")
	}

	// Full Land call with stale base_sha = A must also land cleanly and support crash recovery.
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer s.Close()

	landing, err := land.Land(ctx, s, opened, land.LandingRequest{
		ItemID:  "item-rebased",
		RunID:   "run-rebased",
		BaseRef: "refs/heads/main",
		BaseSHA: baseA,
		HeadSHA: headC,
		At:      at,
		Verdict: land.Verdict{
			VerdictID: "verdict-rebased",
			BaseSHA:   baseA,
			TreeSHA:   headCTree,
			Result:    land.VerdictPass,
		},
	})
	if err != nil {
		t.Fatalf("Land with stale base A failed: %v", err)
	}
	if !landing.Landed() {
		t.Fatalf("Land result = %q (reason=%q conflicts=%v), want %q", landing.Result, landing.Reason, landing.ConflictPaths, land.ResultLanded)
	}
	if landing.LandedTree != headCTree {
		t.Fatalf("landed tree = %s, want %s", landing.LandedTree, headCTree)
	}
	if got := git(t, dir, "show", landing.TrunkAfter+":x.txt"); got != "v3 from rebased lane C" {
		t.Fatalf("landed x.txt = %q, want %q", got, "v3 from rebased lane C")
	}

	parent, recovered, err := opened.RecoveredLanding(baseA, headC, landing.TrunkAfter, landing.TrunkAfter)
	if err != nil {
		t.Fatalf("RecoveredLanding failed: %v", err)
	}
	if !recovered || parent != trunkB {
		t.Fatalf("RecoveredLanding = (parent=%s, ok=%v), want (parent=%s, ok=true)", parent, recovered, trunkB)
	}
}

// TestSquashUsesActualMergeBaseWhenTrunkAdvancesAfterRebase verifies that when a lane
// rebases onto B (past stale base A) and trunk then advances further to D on another file,
// Squash uses merge-base(D, C) = B and preserves both D's and C's changes without conflict.
func TestSquashUsesActualMergeBaseWhenTrunkAdvancesAfterRebase(t *testing.T) {
	deployIdentity(t)
	dir := scratch(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "x.txt"), "v1\n")
	write(t, filepath.Join(dir, "y.txt"), "y1\n")
	git(t, dir, "add", "x.txt", "y.txt")
	git(t, dir, "commit", "-m", "initial base A")
	baseA := git(t, dir, "rev-parse", "HEAD")

	// Trunk moves to B touching x.txt.
	write(t, filepath.Join(dir, "x.txt"), "v2 from trunk B\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "trunk B updates x.txt")
	trunkB := git(t, dir, "rev-parse", "HEAD")

	// Trunk moves further to D touching y.txt.
	write(t, filepath.Join(dir, "y.txt"), "y2 from trunk D\n")
	git(t, dir, "add", "y.txt")
	git(t, dir, "commit", "-m", "trunk D updates y.txt")
	trunkD := git(t, dir, "rev-parse", "HEAD")

	// Lane rebased onto B and committed C touching x.txt.
	git(t, dir, "checkout", "-b", "candidate", trunkB)
	write(t, filepath.Join(dir, "x.txt"), "v3 from lane C\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "feat: update x.txt on top of B")
	headC := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "main")

	opened, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("opening trunk: %v", err)
	}
	squash, err := opened.Squash(baseA, trunkD, headC, time.Date(2026, 11, 27, 12, 5, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Squash failed: %v", err)
	}
	if squash.Conflicted() || squash.Empty {
		t.Fatalf("Squash = %+v, want clean non-empty squash", squash)
	}
	if got := git(t, dir, "show", squash.Commit+":x.txt"); got != "v3 from lane C" {
		t.Fatalf("squashed x.txt = %q, want %q", got, "v3 from lane C")
	}
	if got := git(t, dir, "show", squash.Commit+":y.txt"); got != "y2 from trunk D" {
		t.Fatalf("squashed y.txt = %q, want %q", got, "y2 from trunk D")
	}
}

// TestSquashPreservesConflictForUnrebasedCandidate verifies that when head has NOT been
// rebased onto the moved trunk, Squash still performs a normal three-way merge against base
// and reports the genuine conflict.
func TestSquashPreservesConflictForUnrebasedCandidate(t *testing.T) {
	deployIdentity(t)
	dir := scratch(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "x.txt"), "v1\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "initial base A")
	baseA := git(t, dir, "rev-parse", "HEAD")

	// Trunk moves to B touching x.txt.
	write(t, filepath.Join(dir, "x.txt"), "v2 from trunk B\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "trunk B updates x.txt")
	trunkB := git(t, dir, "rev-parse", "HEAD")

	// Lane branched from A (NOT rebased onto B) and also modifies x.txt.
	git(t, dir, "checkout", "-b", "candidate", baseA)
	write(t, filepath.Join(dir, "x.txt"), "v3 from unrebased lane C\n")
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-m", "feat: conflicting x.txt edit")
	headC := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "main")

	opened, err := land.OpenTrunk(dir)
	if err != nil {
		t.Fatalf("opening trunk: %v", err)
	}
	squash, err := opened.Squash(baseA, trunkB, headC, time.Date(2026, 11, 27, 12, 10, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Squash returned error: %v", err)
	}
	if !squash.Conflicted() {
		t.Fatalf("unrebased conflicting candidate did not conflict: %+v", squash)
	}
}
