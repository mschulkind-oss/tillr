package bench_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/bench"
	"github.com/mschulkind-oss/tillr/bench/benchfixture"
)

// identity gives the test process a Git identity to read, as a configured machine has.
func identity(t *testing.T) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, []byte("[user]\n\tname = Replay Tester\n\temail = replay@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
}

// frozen freezes one run and answers the records directory.
func frozen(t *testing.T, id string, mutate func(r *benchfixture.Repo)) (*benchfixture.Repo, string) {
	t.Helper()
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: id})
	if mutate != nil {
		mutate(r)
	}
	records := t.TempDir()
	if err := freeze(t, r, records, bench.Options{}, id); err != nil {
		t.Fatal(err)
	}
	return r, records
}

func verdict(digest string, checks ...map[string]any) []byte {
	result := "pass"
	for _, c := range checks {
		if c["result"] == "fail" {
			result = "fail"
		}
	}
	b, _ := json.Marshal(map[string]any{"record_version": 1, "kind": "gate.verdict", "payload": map[string]any{
		"registry_digest": digest, "result": result, "checks": checks}})
	return b
}

func check(id, result string, extra ...any) map[string]any {
	c := map[string]any{"check_id": id, "result": result}
	for i := 0; i+1 < len(extra); i += 2 {
		c[extra[i].(string)] = extra[i+1]
	}
	return c
}

func readDryRun(t *testing.T, records, id string) bench.DryRunRecord {
	t.Helper()
	var rec bench.DryRunRecord
	if err := json.Unmarshal([]byte(read(t, records, id, "dry-run.json")), &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func noReplayRoots(t *testing.T, scratch string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(scratch, "replay-*"))
	if len(left) != 0 {
		t.Errorf("replay roots left behind: %v", left)
	}
}

func TestReplayRootIsStandaloneFromInputsAlone(t *testing.T) {
	identity(t)
	r, records := frozen(t, "run-a", func(r *benchfixture.Repo) {
		loop := filepath.Join(r.Root, ".tillr", "loop", "run-a")
		if err := os.WriteFile(filepath.Join(loop, "conflict.json"), []byte("{\"c\":1}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	task := filepath.Join(records, "run-a")
	// The record's sealed/ must never be read: staging works with it gone.
	if err := os.RemoveAll(filepath.Join(task, "sealed")); err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	root, err := bench.StageReplayRoot(context.Background(), filepath.Join(task, "inputs"), scratch, "run-a", storeBin(t))
	if err != nil {
		t.Fatal(err)
	}
	if root.Dir != filepath.Join(scratch, "replay-run-a") {
		t.Errorf("root dir = %s", root.Dir)
	}
	git := func(dir string, args ...string) string {
		out, err := execGit(dir, args...)
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(out)
	}
	if remotes := git(root.Dir, "remote"); remotes != "" {
		t.Errorf("replay root has remotes %q, want none", remotes)
	}
	if got := git(root.Dir, "rev-parse", "HEAD"); got != r.Base {
		t.Errorf("clone HEAD = %s, want base %s", got, r.Base)
	}
	if got := git(root.Worktree, "rev-parse", "HEAD"); got != r.Base {
		t.Errorf("worktree HEAD = %s, want base %s", got, r.Base)
	}
	if refs := git(root.Dir, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, "remotes/") || strings.Contains(refs, "tillr") {
		t.Errorf("replay root refs:\n%s", refs)
	}

	// Nothing from sealed/ is inside the root.
	sealedNames := map[string]bool{"sealed": true, "change.patch": true, "report.md": true, "meta.json": true, "gate.verdict.json": true, "run.record.json": true}
	err = filepath.WalkDir(root.Dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if sealedNames[d.Name()] || strings.HasSuffix(d.Name(), ".log") {
			t.Errorf("sealed piece %s inside the replay root", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The lane directory, at the path the brief's lane names.
	for _, f := range []string{"brief.md", "fence.txt", "base_sha", "conflict.json", "session-id"} {
		if _, err := os.Stat(filepath.Join(root.LaneDir, f)); err != nil {
			t.Errorf("lane missing %s: %v", f, err)
		}
	}
	if got := read(t, root.LaneDir, "brief.md"); got != read(t, task, "inputs", "brief.md") {
		t.Errorf("brief.md differs from the input")
	}
	if sid := strings.TrimSpace(read(t, root.LaneDir, "session-id")); !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(sid) {
		t.Errorf("session-id %q is not a UUID", sid)
	}

	// An empty store of its own, declared non-landing.
	out, err := exec.Command(storeBin(t), "definition", "--store", filepath.Join(root.Dir, ".tillr", "state.db")).CombinedOutput()
	if err != nil {
		t.Fatalf("tillr-store definition: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"default": false`) && !strings.Contains(string(out), `"default":false`) || !strings.Contains(string(out), `\"completes\": \"hook\"`) {
		t.Errorf("store definition is not a declared completes=hook:\n%s", out)
	}

	if err := root.Remove(); err != nil {
		t.Fatal(err)
	}
	noReplayRoots(t, scratch)
}

func TestReplayRootStagedAfresh(t *testing.T) {
	identity(t)
	_, records := frozen(t, "run-a", nil)
	scratch := t.TempDir()
	stale := filepath.Join(scratch, "replay-run-a", "half-made")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := bench.StageReplayRoot(context.Background(), filepath.Join(records, "run-a", "inputs"), scratch, "run-a", storeBin(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Remove()
	if _, err := os.Stat(stale); err == nil {
		t.Error("a half-made replay root was kept")
	}
}

func TestReplayRootLeavesNothingOnFailure(t *testing.T) {
	_, records := frozen(t, "run-a", nil)
	if err := os.Remove(filepath.Join(records, "run-a", "inputs", "repo.bundle")); err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if _, err := bench.StageReplayRoot(context.Background(), filepath.Join(records, "run-a", "inputs"), scratch, "run-a", storeBin(t)); err == nil {
		t.Fatal("staging without a bundle succeeded")
	}
	noReplayRoots(t, scratch)
}

func TestDryRunReproducesRecordedGatePass(t *testing.T) {
	identity(t)
	r, records := frozen(t, "run-a", nil)
	scratch := t.TempDir()
	var seen bench.GateRequest
	var headAtGate, rootAtGate string
	gate := func(ctx context.Context, req bench.GateRequest) ([]byte, error) {
		seen = req
		headAtGate, _ = execGit(req.Worktree, "rev-parse", "HEAD")
		rootAtGate = req.Worktree
		return verdict("digest-1", check("scratch", "pass"), check("format", "pass")), nil
	}
	recs, err := bench.DryRun(context.Background(), records, scratch, nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: gate})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %+v", recs)
	}
	got := readDryRun(t, records, "run-a")
	if got.Outcome != bench.OutcomeReproduced || !got.TreeMatch || !got.RegistryMatch || len(got.Reasons) != 0 {
		t.Errorf("dry-run.json = %+v", got)
	}
	if got.CandidateTree != r.GatedTree || got.GatedTree != r.GatedTree || got.BaseSHA != r.Base {
		t.Errorf("trees/base = %+v, want gated tree %s base %s", got, r.GatedTree, r.Base)
	}
	if strings.TrimSpace(headAtGate) != got.CandidateHead || seen.Head != got.CandidateHead || seen.Base != r.Base {
		t.Errorf("gate saw head %q base %q; candidate %s", headAtGate, seen.Base, got.CandidateHead)
	}
	if want := "GIT_CEILING_DIRECTORIES=" + scratch; !contains(seen.Env, want) {
		t.Errorf("gate env %v lacks %s", seen.Env, want)
	}
	if strings.HasPrefix(rootAtGate, scratch+string(filepath.Separator)+"replay-run-a") == false {
		t.Errorf("gate ran outside the replay root: %s", rootAtGate)
	}
	if r.Git(t, "rev-parse", "HEAD") != r.Squash {
		t.Error("the source repository moved")
	}
	noReplayRoots(t, scratch)
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestDryRunNotRunIsNotPassAndNotFail(t *testing.T) {
	identity(t)
	_, records := frozen(t, "run-a", nil)
	gate := func(context.Context, bench.GateRequest) ([]byte, error) {
		return verdict("digest-1",
			check("documents", "unavailable", "missing_needs", []map[string]string{{"need": "ref:refs/heads/patch/pi", "command": "git fetch origin"}}),
			check("uvx-check", "error", "last_output_line", "uvx: no network"),
			check("scratch", "pass")), nil
	}
	if _, err := bench.DryRun(context.Background(), records, t.TempDir(), nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: gate}); err != nil {
		t.Fatal(err)
	}
	got := readDryRun(t, records, "run-a")
	by := map[string]bench.CheckOutcome{}
	for _, c := range got.Checks {
		by[c.ID] = c
	}
	if c := by["documents"]; c.Result != bench.CheckNotRun || !strings.Contains(c.Reason, "ref:refs/heads/patch/pi") {
		t.Errorf("documents = %+v, want not-run naming the missing ref", c)
	}
	if c := by["uvx-check"]; c.Result != bench.CheckNotRun || !strings.Contains(c.Reason, "no network") {
		t.Errorf("uvx-check = %+v, want not-run with its reason", c)
	}
	if by["scratch"].Result != bench.CheckPass {
		t.Errorf("scratch = %+v", by["scratch"])
	}
	if got.Outcome != bench.OutcomeReproduced {
		t.Errorf("not-run checks dropped the task: %+v", got)
	}
}

func TestDryRunDropsATaskWhoseCheckFailsInIsolation(t *testing.T) {
	identity(t)
	_, records := frozen(t, "run-a", nil)
	scratch := t.TempDir()
	gate := func(context.Context, bench.GateRequest) ([]byte, error) {
		return verdict("digest-1", check("scratch", "pass"), check("go-vet", "fail", "last_output_line", "vet: boom")), nil
	}
	if _, err := bench.DryRun(context.Background(), records, scratch, nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: gate}); err != nil {
		t.Fatal(err)
	}
	got := readDryRun(t, records, "run-a")
	if got.Outcome != bench.OutcomeDropped || len(got.Reasons) == 0 || !strings.Contains(strings.Join(got.Reasons, " "), "go-vet") {
		t.Errorf("dry-run.json = %+v, want dropped naming go-vet", got)
	}
	var failed int
	for _, c := range got.Checks {
		if c.Result == bench.CheckFail {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("fail count = %d, want 1: %+v", failed, got.Checks)
	}
	noReplayRoots(t, scratch)
}

func TestDryRunDropsOnRegistryDigestMismatch(t *testing.T) {
	identity(t)
	_, records := frozen(t, "run-a", nil)
	gate := func(context.Context, bench.GateRequest) ([]byte, error) {
		return verdict("digest-other", check("scratch", "pass")), nil
	}
	if _, err := bench.DryRun(context.Background(), records, t.TempDir(), nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: gate}); err != nil {
		t.Fatal(err)
	}
	got := readDryRun(t, records, "run-a")
	if got.Outcome != bench.OutcomeDropped || got.RegistryMatch || got.ExecutedRegistryDigest != "digest-other" || got.RecordedRegistryDigest != "digest-1" {
		t.Errorf("dry-run.json = %+v", got)
	}
}

func TestDryRunDropsWhenTheCandidateTreeIsNotTheGatedTree(t *testing.T) {
	identity(t)
	_, records := frozen(t, "run-a", nil)
	patch := filepath.Join(records, "run-a", "sealed", "change.patch")
	b := []byte(read(t, patch))
	if err := os.WriteFile(patch, []byte(strings.Replace(string(b), "+new", "+different", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	called := false
	gate := func(context.Context, bench.GateRequest) ([]byte, error) { called = true; return nil, nil }
	scratch := t.TempDir()
	if _, err := bench.DryRun(context.Background(), records, scratch, nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: gate}); err != nil {
		t.Fatal(err)
	}
	got := readDryRun(t, records, "run-a")
	if got.Outcome != bench.OutcomeDropped || got.TreeMatch || called {
		t.Errorf("dry-run.json = %+v, gate called = %v", got, called)
	}
	noReplayRoots(t, scratch)
}

func TestDryRunDeletesTheReplayRootOnGateErrorAndCancellation(t *testing.T) {
	identity(t)
	_, records := frozen(t, "run-a", nil)

	scratch := t.TempDir()
	rootSeen := ""
	failing := func(_ context.Context, req bench.GateRequest) ([]byte, error) {
		rootSeen = req.Worktree
		if _, err := os.Stat(req.Worktree); err != nil {
			t.Errorf("worktree absent during the gate: %v", err)
		}
		return nil, errors.New("gate binary missing")
	}
	if _, err := bench.DryRun(context.Background(), records, scratch, nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: failing}); err != nil {
		t.Fatal(err)
	}
	if got := readDryRun(t, records, "run-a"); got.Outcome != bench.OutcomeDropped || !strings.Contains(strings.Join(got.Reasons, " "), "gate binary missing") {
		t.Errorf("dry-run.json = %+v", got)
	}
	noReplayRoots(t, scratch)
	if _, err := os.Stat(rootSeen); err == nil {
		t.Error("worktree survived")
	}

	scratch = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancelling := func(context.Context, bench.GateRequest) ([]byte, error) {
		cancel()
		return verdict("digest-1", check("scratch", "pass")), nil
	}
	if err := os.Remove(filepath.Join(records, "run-a", "dry-run.json")); err != nil {
		t.Fatal(err)
	}
	_, err := bench.DryRun(ctx, records, scratch, nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: cancelling})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	noReplayRoots(t, scratch)
	if _, err := os.Stat(filepath.Join(records, "run-a", "dry-run.json")); err == nil {
		t.Error("a cancelled dry run wrote a verdict")
	}
}

func TestDryRunWithoutAnIdentityDropsRatherThanInventsOne(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(cfg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "")
	t.Setenv("HOME", t.TempDir())
	_, records := frozen(t, "run-a", nil)
	scratch := t.TempDir()
	if _, err := bench.DryRun(context.Background(), records, scratch, nil, bench.DryRunOptions{StoreBin: storeBin(t), Gate: func(context.Context, bench.GateRequest) ([]byte, error) {
		t.Error("gate ran without a candidate")
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	if got := readDryRun(t, records, "run-a"); got.Outcome != bench.OutcomeDropped || !strings.Contains(strings.Join(got.Reasons, " "), "user.name") {
		t.Errorf("dry-run.json = %+v", got)
	}
	noReplayRoots(t, scratch)
}

func execGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_DIR=") && !strings.HasPrefix(kv, "GIT_WORK_TREE=") && !strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var (
	storeOnce sync.Once
	storePath string
	storeErr  error
)

// storeBin builds tillr-store once per test process: the replay root's store is made by
// that binary, the one writer of a store's definition.
func TestMain(m *testing.M) {
	code := m.Run()
	if storeDir != "" {
		_ = os.RemoveAll(storeDir)
	}
	os.Exit(code)
}

var storeDir string

func storeBin(t *testing.T) string {
	t.Helper()
	storeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-store-bin-")
		if err != nil {
			storeErr = err
			return
		}
		storeDir = dir
		storePath = filepath.Join(dir, "tillr-store")
		if out, err := exec.Command("go", "-C", filepath.Join("..", "..", "tillr-store"), "build", "-o", storePath, ".").CombinedOutput(); err != nil {
			storeErr = fmt.Errorf("building tillr-store: %v\n%s", err, out)
		}
	})
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	return storePath
}
