package bench_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/bench"
	"github.com/mschulkind-oss/tillr/bench/benchfixture"
)

func freeze(t *testing.T, r *benchfixture.Repo, out string, opt bench.Options, ids ...string) error {
	t.Helper()
	_, err := bench.Freeze(context.Background(), r.Root, out, ids, opt)
	return err
}

func read(t *testing.T, path ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFreezeWritesInputsAndSealed(t *testing.T) {
	r := benchfixture.New(t)
	brief := "# odd bytes\r\n\tkeep \x00 me  \n\n"
	r.AddRun(t, benchfixture.Run{ID: "run-a", Brief: brief})
	conflict := filepath.Join(r.Root, ".tillr", "loop", "run-a", "conflict.json")
	if err := os.WriteFile(conflict, []byte("{\"c\":1}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refs := r.Refs(t)
	out := t.TempDir()
	if err := freeze(t, r, out, bench.Options{}, "run-a"); err != nil {
		t.Fatal(err)
	}
	task := filepath.Join(out, "run-a")
	if got := read(t, task, "inputs", "brief.md"); got != brief {
		t.Errorf("brief.md = %q, want it byte for byte %q", got, brief)
	}
	for _, f := range []string{"inputs/fence.txt", "inputs/base_sha", "inputs/run-a.request.json", "inputs/conflict.json", "inputs/repo.bundle",
		"sealed/change.patch", "sealed/report.md", "sealed/gate.verdict.json", "sealed/run.record.json", "sealed/run-a.log", "sealed/meta.json"} {
		if _, err := os.Stat(filepath.Join(task, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	for _, f := range []string{"brief.md", "change.patch", "report.md", "meta.json"} {
		if _, err := os.Stat(filepath.Join(task, "inputs", f)); f != "brief.md" && err == nil {
			t.Errorf("sealed file %s leaked into inputs/", f)
		}
	}
	meta := read(t, task, "sealed", "meta.json")
	for _, want := range []string{r.Head, r.Squash, r.GatedTree, "digest-1", "pi 1.2", "ext-1"} {
		if !strings.Contains(meta, want) {
			t.Errorf("meta.json lacks %s:\n%s", want, meta)
		}
	}
	// Direct export from head_sha: applying the patch to the base tree gives the head tree.
	if tree := applyToBase(t, r, read(t, task, "sealed", "change.patch")); tree != r.GatedTree {
		t.Errorf("change.patch gives tree %s, want head tree %s", tree, r.GatedTree)
	}
	if r.Refs(t) != refs {
		t.Error("freeze changed the source repository's refs")
	}
	if entries, _ := os.ReadDir(out); len(entries) != 1 {
		t.Errorf("out holds %d entries, want only the task directory", len(entries))
	}
}

// applyToBase replays patch onto the base commit in a throwaway clone and answers the tree.
func applyToBase(t *testing.T, r *benchfixture.Repo, patch string) string {
	t.Helper()
	dir := t.TempDir()
	gitIn := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(filteredEnv(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitIn("", "init", "-q")
	gitIn("", "fetch", "-q", r.Root, r.Base)
	gitIn("", "checkout", "-q", "FETCH_HEAD")
	gitIn(patch, "apply", "--index", "--binary")
	return gitIn("", "write-tree")
}

func filteredEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}

func TestFreezeBundleHoldsOnlyTheStartingCommit(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "run-a"})
	out := t.TempDir()
	if err := freeze(t, r, out, bench.Options{}, "run-a"); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(out, "run-a", "inputs", "repo.bundle")
	heads := bundleGit(t, "bundle", "list-heads", bundle)
	if lines := strings.Split(strings.TrimSpace(heads), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], r.Base+" ") {
		t.Fatalf("bundle refs = %q, want exactly one ref at %s", heads, r.Base)
	}
	if strings.Contains(heads, "refs/tillr") {
		t.Errorf("bundle carries a refs/tillr ref: %s", heads)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	bundleGit(t, "clone", "-q", "--no-checkout", bundle, clone)
	for _, later := range []string{r.Head, r.Concurrent, r.Squash} {
		cmd := exec.Command("git", "-C", clone, "cat-file", "-e", later+"^{commit}")
		cmd.Env = filteredEnv()
		if cmd.Run() == nil {
			t.Errorf("commit %s, made after base_sha, is in the bundle", later)
		}
	}
	if got := strings.TrimSpace(bundleGit(t, "-C", clone, "rev-list", "--count", "--all")); got != "1" {
		t.Errorf("bundle holds %s commits, want 1", got)
	}
}

func bundleGit(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = filteredEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func TestFreezeReconstructsPatchWhenHeadIsGone(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "run-a", HeadSHA: strings.Repeat("b", 40)})
	out := t.TempDir()
	if err := freeze(t, r, out, bench.Options{}, "run-a"); err != nil {
		t.Fatal(err)
	}
	patch := read(t, out, "run-a", "sealed", "change.patch")
	if tree := applyToBase(t, r, patch); tree != r.GatedTree {
		t.Errorf("reconstructed patch gives tree %s, want gated_tree %s", tree, r.GatedTree)
	}
	if !strings.Contains(read(t, out, "run-a", "sealed", "meta.json"), strings.Repeat("b", 40)) {
		t.Error("meta.json should still record the landing's head_sha")
	}
}

func TestFreezeRefusesReconstructionThatDoesNotReproduceGatedTree(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "run-a", HeadSHA: strings.Repeat("b", 40)})
	// Point gated_tree at a tree the replay cannot produce.
	other := r.Git(t, "rev-parse", r.Base+"^{tree}")
	if _, err := r.DB.Exec(`UPDATE landings SET gated_tree = ?`, other); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	err := freeze(t, r, out, bench.Options{}, "run-a")
	if err == nil || !strings.Contains(err.Error(), "missing piece change.patch") || !strings.Contains(err.Error(), "not gated_tree") {
		t.Fatalf("error = %v, want a refusal naming change.patch and gated_tree", err)
	}
	assertNoTaskDirectory(t, out)
}

func assertNoTaskDirectory(t *testing.T, out string) {
	t.Helper()
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("a refused freeze left %v in the output directory", names)
	}
}

func TestFreezeRefusesWithMissingPieceAndLeavesNothing(t *testing.T) {
	cases := map[string]struct {
		run  benchfixture.Run
		want string
	}{
		"no log":     {benchfixture.Run{ID: "r", NoLog: true}, "run-a.log"},
		"no request": {benchfixture.Run{ID: "r", NoRequest: true}, "r.request.json"},
		"no record":  {benchfixture.Run{ID: "r", SkipFile: "run.record.json"}, "run.record.json"},
		"no report":  {benchfixture.Run{ID: "r", SkipReport: true, NoLog: true}, "report.md"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := benchfixture.New(t)
			tc.run.ID = "r"
			// "no record" is also a shortlist pass because run.finish carries usage.
			r.AddRun(t, tc.run)
			out := t.TempDir()
			err := freeze(t, r, out, bench.Options{}, "r")
			want := strings.Replace(tc.want, "run-a", "r", 1)
			if err == nil || !strings.Contains(err.Error(), "missing piece") || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want a missing-piece refusal naming %s", err, want)
			}
			assertNoTaskDirectory(t, out)
		})
	}
}

func TestFreezeRecoversReportFromLog(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "run-a", SkipReport: true})
	var gotLog string
	opt := bench.Options{RecoverReport: func(_ context.Context, logPath string, req bench.RecoverRequest) ([]byte, error) {
		gotLog = logPath
		if req.Model != "model-x" || req.Adapter != "run-pi" {
			t.Errorf("recover request = %+v", req)
		}
		return []byte("# recovered\n"), nil
	}}
	out := t.TempDir()
	if err := freeze(t, r, out, opt, "run-a"); err != nil {
		t.Fatal(err)
	}
	if read(t, out, "run-a", "sealed", "report.md") != "# recovered\n" || !strings.HasSuffix(gotLog, "run-a.log") {
		t.Errorf("report was not recovered from the log (log %q)", gotLog)
	}
}

func TestFreezeReportFallbacks(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "legacy", SkipReport: true})
	r.AddRun(t, benchfixture.Run{ID: "node", SkipReport: true})
	lane := filepath.Join(r.Root, ".tillr", "lanes")
	for path, body := range map[string]string{
		filepath.Join(lane, "item-legacy", "durable", "legacy", "report.md"): "legacy\n",
		filepath.Join(r.Root, ".tillr", "loop", "node", "node-report.md"):    "node\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := t.TempDir()
	if err := freeze(t, r, out, bench.Options{}, "legacy", "node"); err != nil {
		t.Fatal(err)
	}
	if read(t, out, "legacy", "sealed", "report.md") != "legacy\n" || read(t, out, "node", "sealed", "report.md") != "node\n" {
		t.Error("report was not read from the legacy durable or node-report location")
	}
}

func TestFreezeRefusesToOverwriteAndToFreezeRejectedRuns(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "run-a"})
	r.AddRun(t, benchfixture.Run{ID: "bad", ExitCode: 3})
	out := t.TempDir()
	if err := freeze(t, r, out, bench.Options{}, "run-a"); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(out, "run-a", "sealed", "meta.json")
	before := read(t, sentinel)
	if err := freeze(t, r, out, bench.Options{}, "run-a"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second freeze error = %v, want refusal to overwrite", err)
	}
	if read(t, sentinel) != before {
		t.Error("a refused second freeze changed the record")
	}
	if err := freeze(t, r, t.TempDir(), bench.Options{}, "bad"); err == nil || !strings.Contains(err.Error(), "rule 1") {
		t.Errorf("freezing a rejected run: error = %v, want rule 1", err)
	}
}
