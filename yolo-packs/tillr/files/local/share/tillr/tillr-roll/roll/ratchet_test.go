package roll

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// ratchetFixture builds a repo with tools/alpha (2 tests), tools/beta (3 tests, local replace of alpha)
// and tools/gamma (1 test), and returns scoring deps whose `go test` fails for modules in failing.
type ratchetFixture struct {
	t       *testing.T
	root    string
	live    string
	git     func(args ...string) string
	failing map[string]bool
	ran     []string
	ranMu   sync.Mutex
	stderr  *bytes.Buffer
	deps    *Deps
}

func newRatchetFixture(t *testing.T) *ratchetFixture {
	t.Helper()
	work := t.TempDir()
	f := &ratchetFixture{t: t, root: filepath.Join(work, "repo"), live: filepath.Join(work, "bin", "live"), failing: map[string]bool{}, stderr: &bytes.Buffer{}}
	if err := os.MkdirAll(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	f.git = func(args ...string) string { return runGitFixture(t, f.root, args...) }
	f.git("init", "-q")
	f.write("alpha", "go.mod", "module example.invalid/alpha\n\ngo 1.23\n")
	f.write("alpha", "a_test.go", "package a\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\n")
	f.write("beta", "go.mod", "module example.invalid/beta\n\ngo 1.23\n\nreplace example.invalid/alpha => ../alpha\n")
	f.write("beta", "b_test.go", "package b\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\nfunc TestC(t *testing.T) {}\n")
	f.write("gamma", "go.mod", "module example.invalid/gamma\n\ngo 1.23\n")
	f.write("gamma", "g_test.go", "package g\nfunc TestG(t *testing.T) {}\n")
	f.commit("init")
	f.deps = &Deps{
		Stdout: io.Discard,
		Stderr: f.stderr,
		Run: func(args []string, opts RunOpts) (CmdResult, error) {
			if args[0] == "git" {
				return Run(args, opts, nil)
			}
			if args[0] == "go" && args[1] == "test" {
				name := filepath.Base(opts.Dir)
				f.ranMu.Lock()
				f.ran = append(f.ran, name)
				f.ranMu.Unlock()
				if f.failing[name] {
					return CmdResult{}, errors.New("exit status 1")
				}
				return CmdResult{}, nil
			}
			return CmdResult{}, errors.New("unavailable: " + args[0])
		},
	}
	return f
}

func (f *ratchetFixture) write(module, file, content string) {
	f.t.Helper()
	dir := filepath.Join(f.root, "tools", module)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *ratchetFixture) commit(msg string) string {
	f.git("add", "-A")
	f.git("commit", "-qm", msg)
	return f.git("rev-parse", "HEAD")
}

func (f *ratchetFixture) score() RollProof {
	f.t.Helper()
	f.ranMu.Lock()
	f.ran = nil
	f.ranMu.Unlock()
	tip := f.git("rev-parse", "HEAD")
	proof, err := ScoreCommit(f.root, f.root, f.t.TempDir(), tip, filepath.Join(f.root, "none.db"), f.live, map[string]BuildFact{}, nil, f.deps)
	if err != nil {
		f.t.Fatalf("ScoreCommit: %v", err)
	}
	return proof
}

func (f *ratchetFixture) ranModules() []string {
	f.ranMu.Lock()
	defer f.ranMu.Unlock()
	out := append([]string(nil), f.ran...)
	sort.Strings(out)
	return out
}

func TestScoreCommitCacheHitSkipsUnchangedModulesAndMissRerunsOnDependencyChange(t *testing.T) {
	f := newRatchetFixture(t)
	proof := f.score()
	if len(proof.FailedModules) != 0 || len(proof.PassedModules) != 3 || proof.TotalPassedTests != 6 {
		t.Fatalf("first score = %+v", proof)
	}
	if got := strings.Join(f.ranModules(), ","); got != "alpha,beta,gamma" {
		t.Fatalf("first run ran %q", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.live), ProofCacheFile)); err != nil {
		t.Fatalf("cache not written: %v", err)
	}

	f.stderr.Reset()
	proof = f.score()
	if len(f.ranModules()) != 0 || proof.TotalPassedTests != 6 {
		t.Fatalf("cached score ran %v, proof %+v", f.ranModules(), proof)
	}
	if !strings.Contains(f.stderr.String(), "tillr-roll: alpha: cached pass (2 tests, hash ") {
		t.Fatalf("missing cached-pass log: %q", f.stderr.String())
	}

	// A change to alpha, a local replace dependency of beta, invalidates alpha and beta but not gamma.
	f.write("alpha", "a.go", "package a\n")
	f.commit("touch alpha")
	proof = f.score()
	if got := strings.Join(f.ranModules(), ","); got != "alpha,beta" {
		t.Fatalf("after dependency change ran %q, want alpha,beta", got)
	}
	if len(proof.PassedModules) != 3 {
		t.Fatalf("proof = %+v", proof)
	}

	// A change to gamma alone reruns only gamma.
	f.write("gamma", "g.go", "package g\n")
	f.commit("touch gamma")
	f.score()
	if got := strings.Join(f.ranModules(), ","); got != "gamma" {
		t.Fatalf("after gamma change ran %q", got)
	}
}

func TestScoreCommitScoresEveryModuleAfterAFailure(t *testing.T) {
	f := newRatchetFixture(t)
	f.failing["alpha"] = true
	proof := f.score()
	if got := strings.Join(f.ranModules(), ","); got != "alpha,beta,gamma" {
		t.Fatalf("ran %q, want all modules scored", got)
	}
	if strings.Join(proof.FailedModules, ",") != "alpha" || strings.Join(proof.PassedModules, ",") != "beta,gamma" || proof.TotalPassedTests != 4 {
		t.Fatalf("proof = %+v", proof)
	}
	cache := LoadProofCache(f.live)
	if cached, ok := cache["alpha"]; ok && cached.TreeHash != "" {
		t.Fatal("failing module must not receive a passing cache entry")
	}
	if cache["beta"].PassedTests != 3 {
		t.Fatalf("cache = %+v", cache)
	}
}

func TestDecideRatchet(t *testing.T) {
	prior := &RollProof{PassedModules: []string{"a", "b"}, FailedModules: []string{"c"}, TotalPassedTests: 10, Partial: true}
	cases := []struct {
		name  string
		prior *RollProof
		cand  RollProof
		want  bool
	}{
		{"full pass", prior, RollProof{PassedModules: []string{"a", "b", "c"}, TotalPassedTests: 12}, true},
		{"more modules", prior, RollProof{PassedModules: []string{"a", "b", "c"}, FailedModules: []string{"d"}, TotalPassedTests: 10}, true},
		{"more tests", prior, RollProof{PassedModules: []string{"a", "b"}, FailedModules: []string{"c"}, TotalPassedTests: 11}, true},
		{"regression", prior, RollProof{PassedModules: []string{"a", "c"}, FailedModules: []string{"b"}, TotalPassedTests: 50}, false},
		{"equal", prior, RollProof{PassedModules: []string{"a", "b"}, FailedModules: []string{"c"}, TotalPassedTests: 10}, false},
		{"fewer", prior, RollProof{PassedModules: []string{"a"}, FailedModules: []string{"b"}, TotalPassedTests: 3}, false},
		{"no prior some pass", nil, RollProof{PassedModules: []string{"a"}, FailedModules: []string{"b"}}, true},
		{"no prior none pass", nil, RollProof{FailedModules: []string{"b"}}, false},
	}
	for _, c := range cases {
		if got, why := DecideRatchet(c.prior, c.cand); got != c.want {
			t.Errorf("%s: got %v (%s), want %v", c.name, got, why, c.want)
		}
	}
}

func verifyWith(t *testing.T, f *ratchetFixture) (*rollSession, error) {
	t.Helper()
	tip := f.git("rev-parse", "HEAD")
	s := &rollSession{root: f.root, live: f.live, tip: tip, deps: f.deps, old: map[string]BuildFact{}}
	f.ranMu.Lock()
	f.ran = nil
	f.ranMu.Unlock()
	_, err := s.VerifyCommitModules(nil, VerifyInput{Root: f.root, SourceDir: f.root, WorkDir: t.TempDir(), Tip: tip, Store: filepath.Join(f.root, "none.db")})
	return s, err
}

func TestRatchetRollFlow(t *testing.T) {
	f := newRatchetFixture(t)

	// Full pass rolls and records a non-partial proof.
	s, err := verifyWith(t, f)
	if err != nil || s.proof == nil || s.proof.Partial {
		t.Fatalf("full pass: proof=%+v err=%v", s.proof, err)
	}
	if err := SaveRollProof(f.live, *s.proof); err != nil {
		t.Fatal(err)
	}

	// A previously passing module failing is a regression: refused.
	f.failing["gamma"] = true
	f.write("gamma", "g.go", "package g\n")
	f.commit("break gamma")
	if _, err := verifyWith(t, f); err == nil || !strings.Contains(err.Error(), "gamma") {
		t.Fatalf("regression should refuse, err=%v", err)
	}
	var rf *RollFailedError
	if _, err := verifyWith(t, f); !errors.As(err, &rf) || rf.Step != "verify modules" {
		t.Fatalf("want RollFailedError for verify modules, got %v", err)
	}

	// Start from a partial rolled proof: gamma fails. A candidate that adds tests while gamma still fails rolls partially.
	partial := RollProof{Revision: "old", PassedModules: []string{"alpha", "beta"}, FailedModules: []string{"gamma"}, TotalPassedTests: 5, Partial: true,
		TestsByModule: map[string]int{"alpha": 2, "beta": 3}}
	if err := SaveRollProof(f.live, partial); err != nil {
		t.Fatal(err)
	}
	f.write("alpha", "a_extra_test.go", "package a\nfunc TestThree(t *testing.T) {}\n")
	f.commit("more alpha tests")
	s, err = verifyWith(t, f)
	if err != nil || s.proof == nil || !s.proof.Partial || s.proof.TotalPassedTests != 6 {
		t.Fatalf("improving partial: proof=%+v err=%v", s.proof, err)
	}
	if !strings.Contains(f.stderr.String(), "WARNING partial roll") || !strings.Contains(f.stderr.String(), "gamma") {
		t.Fatalf("missing partial warning: %q", f.stderr.String())
	}

	// Writing the proof after install records partial roll details.
	if err := SaveRollProof(f.live, *s.proof); err != nil {
		t.Fatal(err)
	}
	got := LoadRollProof(f.live)
	if got == nil || !got.Partial || strings.Join(got.FailedModules, ",") != "gamma" || got.TotalPassedTests != 6 {
		t.Fatalf("roll-proof.json = %+v", got)
	}

	// No improvement over the rolled partial proof: refused.
	f.write("gamma", "g2.go", "package g\n")
	f.commit("no change in score")
	if _, err := verifyWith(t, f); err == nil || !strings.Contains(err.Error(), "no improvement") {
		t.Fatalf("equal score should refuse, err=%v", err)
	}
}
