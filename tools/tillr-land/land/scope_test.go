package land_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// scopeFixture is a trunk with pkg/a/ and docs/ and a store, plus a helper that commits a
// candidate on its own branch off the base. The trunk moves only when a test lands.
type scopeFixture struct {
	repo    string
	baseSHA string
	store   *store.Store
	trunk   *land.Trunk
}

func newScopeFixture(t *testing.T) *scopeFixture {
	t.Helper()
	dir := scratch(t)
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "init", "-b", "main")
	home := filepath.Join(dir, "home")
	writeTestFile(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = Fixture User\n\temail = fixture@example.com\n")
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))

	writeTestFile(t, filepath.Join(repo, "pkg/a/a.go"), "package a\n")
	writeTestFile(t, filepath.Join(repo, "docs/guide.md"), "# guide\n")
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "initial")
	baseSHA := gitCmd(t, repo, "rev-parse", "HEAD")

	s, err := store.Open(context.Background(), filepath.Join(dir, "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	trunk, err := land.OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}
	return &scopeFixture{repo: repo, baseSHA: baseSHA, store: s, trunk: trunk}
}

// candidate commits files (path to content) on a branch off the base and returns its head
// and tree.
func (f *scopeFixture) candidate(t *testing.T, branch string, files map[string]string) (string, string) {
	t.Helper()
	gitCmd(t, f.repo, "checkout", "-b", branch, f.baseSHA)
	for path, content := range files {
		writeTestFile(t, filepath.Join(f.repo, path), content)
		gitCmd(t, f.repo, "add", path)
	}
	gitCmd(t, f.repo, "commit", "-m", "cand "+branch)
	head := gitCmd(t, f.repo, "rev-parse", "HEAD")
	tree := gitCmd(t, f.repo, "rev-parse", "HEAD^{tree}")
	gitCmd(t, f.repo, "checkout", "main")
	return head, tree
}

func (f *scopeFixture) land(t *testing.T, branch string, head, tree string, owns, shared []string) land.Landing {
	t.Helper()
	now := time.Now().UTC()
	res, err := land.Land(context.Background(), f.store, f.trunk, land.LandingRequest{
		ItemID: "item-" + branch, RunID: "run-" + branch, BaseRef: "main", BaseSHA: f.baseSHA, HeadSHA: head,
		Verdict:     land.Verdict{VerdictID: "v-" + branch, PlanID: "p", RegistryDigest: "d", BaseSHA: f.baseSHA, TreeSHA: tree, Result: land.VerdictPass},
		ScopeOwns:   owns,
		SharedPaths: shared,
		At:          now,
		CapNow:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Land(%s): %v", branch, err)
	}
	return res
}

func TestLandScopeRefusesOutOfScopeWithoutMovingTrunk(t *testing.T) {
	f := newScopeFixture(t)
	head, tree := f.candidate(t, "cand-out", map[string]string{
		"pkg/a/ok.go":   "package a\n",
		"docs/guide.md": "# changed\n",
		"config/x.json": "{}\n",
	})
	trunkBefore := gitCmd(t, f.repo, "rev-parse", "main")

	res := f.land(t, "cand-out", head, tree, []string{"pkg/a/**"}, nil)

	if res.Result != land.ResultRefused || res.Reason != land.ReasonScopeViolation {
		t.Fatalf("result = %q reason = %q, want refused %q", res.Result, res.Reason, land.ReasonScopeViolation)
	}
	if want := []string{"config/x.json", "docs/guide.md"}; !slices.Equal(res.ConflictPaths, want) {
		t.Fatalf("ConflictPaths = %v, want %v", res.ConflictPaths, want)
	}
	if after := gitCmd(t, f.repo, "rev-parse", "main"); after != trunkBefore {
		t.Fatalf("trunk moved from %s to %s on a scope refusal", trunkBefore, after)
	}
	if res.TrunkAfter != trunkBefore {
		t.Fatalf("TrunkAfter = %s, want unchanged %s", res.TrunkAfter, trunkBefore)
	}
}

func TestLandScopePermitsInScopeAndSharedPaths(t *testing.T) {
	f := newScopeFixture(t)
	inHead, inTree := f.candidate(t, "cand-in", map[string]string{"pkg/a/new.go": "package a\n"})
	if res := f.land(t, "cand-in", inHead, inTree, []string{"pkg/a/**"}, nil); res.Result != land.ResultLanded {
		t.Fatalf("in-scope candidate: result = %q reason = %q, want landed", res.Result, res.Reason)
	}

	sharedHead, sharedTree := f.candidate(t, "cand-shared", map[string]string{
		"pkg/a/more.go": "package a\n",
		"docs/guide.md": "# shared\n",
	})
	if res := f.land(t, "cand-shared", sharedHead, sharedTree, []string{"pkg/a/**"}, []string{"docs/*.md"}); res.Result != land.ResultLanded {
		t.Fatalf("shared-path candidate: result = %q reason = %q, want landed", res.Result, res.Reason)
	}
}

func TestLandScopeUnscopedLandingIsUnchanged(t *testing.T) {
	f := newScopeFixture(t)
	head, tree := f.candidate(t, "cand-unscoped", map[string]string{
		"config/x.json": "{}\n",
		"docs/guide.md": "# unscoped\n",
	})
	if res := f.land(t, "cand-unscoped", head, tree, nil, nil); res.Result != land.ResultLanded {
		t.Fatalf("unscoped candidate: result = %q reason = %q, want landed", res.Result, res.Reason)
	}
}

func TestLandScopeRefusesPathOutsideSharedPathsOnly(t *testing.T) {
	f := newScopeFixture(t)
	head, tree := f.candidate(t, "cand-partial", map[string]string{
		"pkg/a/x.go":    "package a\n",
		"config/x.json": "{}\n",
	})
	res := f.land(t, "cand-partial", head, tree, []string{"pkg/a/**"}, []string{"docs/*.md"})
	if res.Result != land.ResultRefused || res.Reason != land.ReasonScopeViolation {
		t.Fatalf("result = %q reason = %q, want refused %q", res.Result, res.Reason, land.ReasonScopeViolation)
	}
	if want := []string{"config/x.json"}; !slices.Equal(res.ConflictPaths, want) {
		t.Fatalf("ConflictPaths = %v, want %v", res.ConflictPaths, want)
	}
}

func TestReasonsNameScopeViolation(t *testing.T) {
	if !slices.Contains(land.Reasons(), "scope-violation") {
		t.Fatalf("Reasons() = %v, want scope-violation", land.Reasons())
	}
	if land.ReasonScopeViolation != "scope-violation" {
		t.Fatalf("ReasonScopeViolation = %q", land.ReasonScopeViolation)
	}
}

// edit commits the change that edit makes on a branch off the base and answers its head and
// tree. The repository is on main when it returns.
func (f *scopeFixture) edit(t *testing.T, branch string, change func()) (string, string) {
	t.Helper()
	gitCmd(t, f.repo, "checkout", "-b", branch, f.baseSHA)
	change()
	gitCmd(t, f.repo, "add", "-A")
	gitCmd(t, f.repo, "commit", "-m", "edit "+branch)
	head := gitCmd(t, f.repo, "rev-parse", "HEAD")
	tree := gitCmd(t, f.repo, "rev-parse", "HEAD^{tree}")
	gitCmd(t, f.repo, "checkout", "main")
	return head, tree
}

// scopeGate is a gate program that judges every head pass, as `one` runs it: it answers the
// gate.verdict record for the --base and --head it is given.
func scopeGate(t *testing.T) []string {
	t.Helper()
	path := filepath.Join(scratch(t), "gate.py")
	writeTestFile(t, path, `import json, subprocess, sys
args = sys.argv[1:]
def opt(name):
    return args[args.index(name) + 1]
base, head, wt = opt("--base"), opt("--head"), opt("--worktree")
tree = subprocess.run(["git", "-C", wt, "rev-parse", head + "^{tree}"], capture_output=True, text=True, check=True).stdout.strip()
print(json.dumps({"record_version": 1, "kind": "gate.verdict", "id": "verdict_001",
                  "producer": {"system": "tillr", "utility": "gate", "version": "0.1.0"},
                  "created_at": "2026-11-10T00:00:00Z",
                  "payload": {"verdict_id": "verdict_001", "plan_id": "plan_001",
                              "registry_digest": "sha256:0", "base_sha": base, "tree_sha": tree,
                              "result": "pass", "checks": []}}))
`)
	return []string{"python3", path}
}

// one gates and lands the branch onto main through land.One under the given scope.
func (f *scopeFixture) one(t *testing.T, branch string, owns, shared []string) land.Landing {
	t.Helper()
	now := time.Now().UTC()
	res, err := land.One(context.Background(), f.store, f.trunk, land.OneRequest{
		Branch: branch, Trunk: "main", Item: "item-" + branch, Run: "run-" + branch, Gate: scopeGate(t),
		ScopeOwns: owns, SharedPaths: shared, At: now, CapNow: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("One(%s): %v", branch, err)
	}
	return res
}

func TestOneScopeRefusesOutOfScopeWithoutMovingTrunk(t *testing.T) {
	f := newScopeFixture(t)
	gitCmd(t, f.repo, "checkout", "-b", "one-out", f.baseSHA)
	writeTestFile(t, filepath.Join(f.repo, "pkg/a/ok.go"), "package a\n")
	writeTestFile(t, filepath.Join(f.repo, "config/x.json"), "{}\n")
	gitCmd(t, f.repo, "add", "-A")
	gitCmd(t, f.repo, "commit", "-m", "one out")
	gitCmd(t, f.repo, "checkout", "main")
	trunkBefore := gitCmd(t, f.repo, "rev-parse", "main")

	res := f.one(t, "one-out", []string{"pkg/a/**"}, nil)

	if res.Result != land.ResultRefused || res.Reason != land.ReasonScopeViolation {
		t.Fatalf("result = %q reason = %q, want refused %q", res.Result, res.Reason, land.ReasonScopeViolation)
	}
	if want := []string{"config/x.json"}; !slices.Equal(res.ConflictPaths, want) {
		t.Fatalf("ConflictPaths = %v, want %v", res.ConflictPaths, want)
	}
	if after := gitCmd(t, f.repo, "rev-parse", "main"); after != trunkBefore {
		t.Fatalf("trunk moved from %s to %s on a scope refusal", trunkBefore, after)
	}
}

func TestOneScopeLandsInScopeCandidate(t *testing.T) {
	f := newScopeFixture(t)
	gitCmd(t, f.repo, "checkout", "-b", "one-in", f.baseSHA)
	writeTestFile(t, filepath.Join(f.repo, "pkg/a/new.go"), "package a\n")
	gitCmd(t, f.repo, "add", "-A")
	gitCmd(t, f.repo, "commit", "-m", "one in")
	gitCmd(t, f.repo, "checkout", "main")

	if res := f.one(t, "one-in", []string{"pkg/a/**"}, nil); res.Result != land.ResultLanded {
		t.Fatalf("in-scope branch: result = %q reason = %q, want landed", res.Result, res.Reason)
	}
}

func TestLandScopeRejectsInvalidGlobs(t *testing.T) {
	f := newScopeFixture(t)
	head, tree := f.candidate(t, "cand-glob", map[string]string{"pkg/a/x.go": "package a\n"})
	trunkBefore := gitCmd(t, f.repo, "rev-parse", "main")
	for _, bad := range []string{"/abs/**", "../escape/**", "pkg/a[/**"} {
		_, err := land.Land(context.Background(), f.store, f.trunk, land.LandingRequest{
			ItemID: "item-glob", RunID: "run-glob", BaseRef: "main", BaseSHA: f.baseSHA, HeadSHA: head,
			Verdict:   land.Verdict{VerdictID: "v-glob", PlanID: "p", RegistryDigest: "d", BaseSHA: f.baseSHA, TreeSHA: tree, Result: land.VerdictPass},
			ScopeOwns: []string{bad}, At: time.Now().UTC(),
		})
		var exit *land.ExitError
		if err == nil || !errors.As(err, &exit) || exit.Code != record.ExitUsage {
			t.Fatalf("scope glob %q: err = %v, want a usage error", bad, err)
		}
	}
	if after := gitCmd(t, f.repo, "rev-parse", "main"); after != trunkBefore {
		t.Fatalf("trunk moved on an invalid scope glob")
	}
}

func TestOneRejectsInvalidScopeGlob(t *testing.T) {
	f := newScopeFixture(t)
	_, err := land.One(context.Background(), f.store, f.trunk, land.OneRequest{
		Branch: "main", Trunk: "main", Item: "item-glob", Run: "run-one-glob", Gate: scopeGate(t),
		SharedPaths: []string{"./docs/*.md"}, At: time.Now().UTC(),
	})
	var exit *land.ExitError
	if err == nil || !errors.As(err, &exit) || exit.Code != record.ExitUsage {
		t.Fatalf("shared path ./docs/*.md: err = %v, want a usage error", err)
	}
}

func TestLandScopeRenamesAndDeletesAreChecked(t *testing.T) {
	f := newScopeFixture(t)
	cases := []struct {
		name   string
		change func(t *testing.T, f *scopeFixture)
		want   []string
		refuse bool
	}{
		{"rename in to out", func(t *testing.T, f *scopeFixture) {
			if err := os.MkdirAll(filepath.Join(f.repo, "config"), 0o755); err != nil {
				t.Fatal(err)
			}
			gitCmd(t, f.repo, "mv", "pkg/a/a.go", "config/a.go")
		}, []string{"config/a.go"}, true},
		{"rename out to in", func(t *testing.T, f *scopeFixture) { gitCmd(t, f.repo, "mv", "docs/guide.md", "pkg/a/guide.md") }, []string{"docs/guide.md"}, true},
		{"delete out of scope", func(t *testing.T, f *scopeFixture) { gitCmd(t, f.repo, "rm", "docs/guide.md") }, []string{"docs/guide.md"}, true},
	}
	for i, c := range cases {
		branch := fmt.Sprintf("cand-case-%d", i)
		head, tree := f.edit(t, branch, func() { c.change(t, f) })
		res := f.land(t, branch, head, tree, []string{"pkg/a/**"}, nil)
		if res.Result != land.ResultRefused || res.Reason != land.ReasonScopeViolation {
			t.Fatalf("%s: result = %q reason = %q, want refused %q", c.name, res.Result, res.Reason, land.ReasonScopeViolation)
		}
		if !slices.Equal(res.ConflictPaths, c.want) {
			t.Fatalf("%s: ConflictPaths = %v, want %v", c.name, res.ConflictPaths, c.want)
		}
	}
}

func TestLandScopeNonASCIIAndSpacedPaths(t *testing.T) {
	f := newScopeFixture(t)
	inHead, inTree := f.candidate(t, "cand-utf", map[string]string{
		"pkg/a/café.go":    "package a\n",
		"pkg/a/my file.go": "package a\n",
	})
	if res := f.land(t, "cand-utf", inHead, inTree, []string{"pkg/a/**"}, nil); res.Result != land.ResultLanded {
		t.Fatalf("in-scope UTF-8 and spaced paths: result = %q reason = %q, want landed", res.Result, res.Reason)
	}

	outHead, outTree := f.candidate(t, "cand-utf-out", map[string]string{"config/café.go": "package config\n"})
	res := f.land(t, "cand-utf-out", outHead, outTree, []string{"pkg/a/**"}, nil)
	if res.Result != land.ResultRefused || res.Reason != land.ReasonScopeViolation {
		t.Fatalf("out-of-scope UTF-8 path: result = %q reason = %q, want refused %q", res.Result, res.Reason, land.ReasonScopeViolation)
	}
	if want := []string{"config/café.go"}; !slices.Equal(res.ConflictPaths, want) {
		t.Fatalf("ConflictPaths = %v, want %v (C-quoted paths would not match)", res.ConflictPaths, want)
	}
}

func TestLandScopeOutOfScopeConflictWithTrunkIsScopeViolation(t *testing.T) {
	f := newScopeFixture(t)
	head, tree := f.edit(t, "cand-conflict", func() {
		writeTestFile(t, filepath.Join(f.repo, "docs/guide.md"), "# candidate\n")
	})
	// The trunk moves onto the same line the candidate changed, so the squash conflicts.
	writeTestFile(t, filepath.Join(f.repo, "docs/guide.md"), "# trunk\n")
	gitCmd(t, f.repo, "add", "docs/guide.md")
	gitCmd(t, f.repo, "commit", "-m", "trunk moves")
	trunkBefore := gitCmd(t, f.repo, "rev-parse", "main")

	res := f.land(t, "cand-conflict", head, tree, []string{"pkg/a/**"}, nil)

	if res.Result != land.ResultRefused || res.Reason != land.ReasonScopeViolation {
		t.Fatalf("result = %q reason = %q, want refused %q, not squash-conflict", res.Result, res.Reason, land.ReasonScopeViolation)
	}
	if want := []string{"docs/guide.md"}; !slices.Equal(res.ConflictPaths, want) {
		t.Fatalf("ConflictPaths = %v, want %v", res.ConflictPaths, want)
	}
	if after := gitCmd(t, f.repo, "rev-parse", "main"); after != trunkBefore {
		t.Fatalf("trunk moved from %s to %s on a scope refusal", trunkBefore, after)
	}
}
