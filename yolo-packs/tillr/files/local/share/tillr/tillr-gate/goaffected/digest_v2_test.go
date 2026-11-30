package goaffected_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

// v2Digest computes the whole-package digest of disabledPkg in repo with a fresh cache, so each
// call re-reads the Go environment and the tree.
func v2Digest(t *testing.T, repo string) string {
	t.Helper()
	graph, err := goaffected.LoadTillrGraph(repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	edges, err := goaffected.LoadEdges(repo)
	if err != nil {
		t.Fatal(err)
	}
	return goaffected.ComputePackageVerdictDigest(repo, disabledPkg, graph, edges, nil, goaffected.NewVerdictDigestCache())
}

func requireGo(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("go", "version").CombinedOutput(); err != nil {
		t.Skipf("go unavailable: %s", out)
	}
}

func TestVerdictDigestV2SensitiveToGoEnvironment(t *testing.T) {
	requireGo(t)
	repo := disabledRepo(t, sel(), sel())
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOEXPERIMENT", "")
	base := v2Digest(t, repo)
	if base == "" {
		t.Fatal("baseline digest must be computable")
	}
	if again := v2Digest(t, repo); again != base {
		t.Fatalf("digest must be stable: %q vs %q", again, base)
	}
	for name, set := range map[string]func(*testing.T){
		"GOFLAGS":      func(t *testing.T) { t.Setenv("GOFLAGS", "-tags=gc3probe") },
		"GOEXPERIMENT": func(t *testing.T) { t.Setenv("GOEXPERIMENT", "jsonv2") },
		"GOOS":         func(t *testing.T) { t.Setenv("GOOS", "plan9") },
		"GOARCH":       func(t *testing.T) { t.Setenv("GOARCH", "riscv64") },
	} {
		t.Run(name, func(t *testing.T) {
			set(t)
			if got := v2Digest(t, repo); got == "" || got == base {
				t.Fatalf("%s must change the digest: %q vs %q", name, got, base)
			}
		})
	}
}

func TestVerdictDigestV2Symlinks(t *testing.T) {
	requireGo(t)
	repo := disabledRepo(t, sel(), sel())
	pkg := filepath.Join(repo, "tools", "tillr-m", "a")
	writeFiles(t, repo, map[string]string{
		"tools/tillr-m/a/testdata/real.txt": "one\n",
		"tools/tillr-m/shared/data.txt":     "shared-one\n",
	})
	base := v2Digest(t, repo)

	// An intra-repo file symlink resolves; editing its target changes the digest.
	link := filepath.Join(pkg, "testdata", "link.txt")
	if err := os.Symlink(filepath.Join("..", "..", "shared", "data.txt"), link); err != nil {
		t.Fatal(err)
	}
	withLink := v2Digest(t, repo)
	if withLink == "" || withLink == base {
		t.Fatalf("intra-repo symlink must be hashed: %q vs %q", withLink, base)
	}
	writeFiles(t, repo, map[string]string{"tools/tillr-m/shared/data.txt": "shared-two\n"})
	if edited := v2Digest(t, repo); edited == "" || edited == withLink {
		t.Fatalf("editing a symlink target must change the digest: %q vs %q", edited, withLink)
	}

	// An intra-repo directory symlink under testdata/ is walked.
	if err := os.Symlink(filepath.Join("..", "..", "shared"), filepath.Join(pkg, "testdata", "dir")); err != nil {
		t.Fatal(err)
	}
	if d := v2Digest(t, repo); d == "" {
		t.Fatal("intra-repo directory symlink must stay cacheable")
	}
	if err := os.Remove(filepath.Join(pkg, "testdata", "dir")); err != nil {
		t.Fatal(err)
	}

	// A broken symlink is uncacheable.
	broken := filepath.Join(pkg, "testdata", "broken.txt")
	if err := os.Symlink("missing.txt", broken); err != nil {
		t.Fatal(err)
	}
	if d := v2Digest(t, repo); d != "" {
		t.Fatalf("broken symlink must fail closed, got %q", d)
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}

	// A repo-escaping symlink, to a file or a directory, is uncacheable.
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"secret.txt": "outside\n"})
	escape := filepath.Join(pkg, "testdata", "escape.txt")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), escape); err != nil {
		t.Fatal(err)
	}
	if d := v2Digest(t, repo); d != "" {
		t.Fatalf("escaping file symlink must fail closed, got %q", d)
	}
	if err := os.Remove(escape); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pkg, "testdata", "escapedir")); err != nil {
		t.Fatal(err)
	}
	if d := v2Digest(t, repo); d != "" {
		t.Fatalf("escaping directory symlink must fail closed, got %q", d)
	}
}

func TestVerdictDigestV2DisabledToggleNeverMatchesWhileSkipped(t *testing.T) {
	requireGo(t)
	repo := disabledRepo(t, sel(), sel())
	graph, err := goaffected.LoadTillrGraph(repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	edges, err := goaffected.LoadEdges(repo)
	if err != nil {
		t.Fatal(err)
	}
	record := func(list string) *goaffected.PackageVerdicts {
		writeFiles(t, repo, map[string]string{"gate/disabled.json": list})
		d, err := goaffected.LoadDisabledTests(repo, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		cache := goaffected.NewVerdictDigestCache()
		cache.Disabled = d
		store := &goaffected.PackageVerdicts{Schema: 1}
		if !goaffected.RecordPackageVerdict(repo, disabledPkg, graph, edges, store, nil, cache) {
			t.Fatal("record failed")
		}
		return store
	}
	reusable := func(store *goaffected.PackageVerdicts, list string) bool {
		writeFiles(t, repo, map[string]string{"gate/disabled.json": list})
		d, err := goaffected.LoadDisabledTests(repo, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		cache := goaffected.NewVerdictDigestCache()
		cache.Disabled = d
		return goaffected.PackageVerdictReusable(repo, disabledPkg, graph, edges, store, nil, cache)
	}
	skipped := record(sel("TestOne"))
	if !reusable(skipped, sel("TestOne")) {
		t.Fatal("a verdict recorded while TestOne was disabled is reusable while it stays disabled")
	}
	if reusable(skipped, sel()) {
		t.Fatal("re-enabling TestOne must never match a digest computed while it was skipped")
	}
}

// Cross-worktree skipping stays off until OQ-GC1 is ruled: a run reads only its own verdicts
// (and a -cfix run its same-item predecessors'), never a sibling run's.
func TestCrossWorktreeVerdictSkippingStaysOff(t *testing.T) {
	loop := t.TempDir()
	a := filepath.Join(loop, "run-item-a-a1-n2")
	b := filepath.Join(loop, "run-item-b-a1-n2")
	writeRunRecord(t, a, "item-a")
	writeRunRecord(t, b, "item-b")
	writeVerdictsFile(t, a, goaffected.GoPackageVerdictsFile, "pkg/a")
	if got := goaffected.LoadPriorRunVerdicts(b); got != nil {
		t.Fatalf("another worktree's verdicts were reused: %+v", got)
	}
	if in, err := goaffected.MaterializePriorVerdictsIn(b); err != nil || in != "" {
		t.Fatalf("materialized %q, %v", in, err)
	}
}
