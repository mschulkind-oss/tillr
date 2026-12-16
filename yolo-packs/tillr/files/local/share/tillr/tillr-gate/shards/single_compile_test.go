//go:build linux

package shards

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
	"github.com/mschulkind-oss/tillr/procgroup"
)

func TestShardsSingleCompileDurationTargetedCancelResumeAndZeroLeakage(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := requireTempDir(t)
	repo := filepath.Join(root, "repo")
	mod := filepath.Join(repo, "tools", "tillr-sc")
	for _, d := range []string{
		filepath.Join(repo, "tools", "gate"),
		mod,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "disabled-tests.json"), []byte("{\"version\":1,\"disabled\":[]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-sc\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package sc

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var testMainState = "uninitialized"

func TestMain(m *testing.M) {
	marker := filepath.Join(os.TempDir(), "testmain-marker.txt")
	if _, err := os.Stat(marker); err == nil {
		fmt.Fprintf(os.Stderr, "cross-shard TMPDIR leakage: %s already exists\n", marker)
		os.Exit(2)
	}
	if err := os.WriteFile(marker, []byte("owned"), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write marker: %v\n", err)
		os.Exit(2)
	}
	testMainState = "initialized"
	os.Exit(m.Run())
}

func TestFastA(t *testing.T) {
	if testMainState != "initialized" {
		t.Fatalf("TestMain did not run")
	}
}
func TestFastB(t *testing.T) {}
func TestSlowC(t *testing.T) {
	if os.Getenv("TILLR_SC_BLOCK") == "1" {
		time.Sleep(5 * time.Minute)
	}
}
func TestSlowD(t *testing.T) {
	if os.Getenv("TILLR_SC_BLOCK") == "1" {
		time.Sleep(5 * time.Minute)
	}
}
`
	if err := os.WriteFile(filepath.Join(mod, "sc_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	durationsJSON := `{
  "github.com/mschulkind-oss/tillr-sc": {
    "TestFastA": 15.0,
    "TestFastB": 15.0,
    "TestSlowC": 15.0,
    "TestSlowD": 15.0
  }
}`
	durationsFile := filepath.Join(repo, "tools", "go-test-durations.json")
	if err := os.WriteFile(durationsFile, []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")

	durable := filepath.Join(root, "durable")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "shards", mod, "-k", "4", "--cache", "--landlock", "--shared-verdicts", "--durations", durationsFile)
	cmd.Dir = repo
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	envMap := EnvSliceToMap(os.Environ())
	delete(envMap, "TILLR_RUN_ID")
	envMap["YOLO_DURABLE_DIR"] = durable
	envMap["TILLR_SC_BLOCK"] = "1"
	cmd.Env = EnvMapToSlice(envMap)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start shards subprocess: %v", err)
	}

	verdictsDir := filepath.Join(repo, ".git", "tillr-gate", "test-verdicts")
	deadline := time.Now().Add(5 * time.Minute)
	var passCount int
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(verdictsDir)
		passCount = 0
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".pass.json") {
				passCount++
			}
		}
		if passCount >= 1 {
			break
		}
		<-ticker.C
	}
	_ = procgroup.Kill(cmd.Process.Pid)
	_ = cmd.Wait()
	if passCount == 0 {
		t.Fatalf("expected at least 1 immediate shard .pass.json checkpoint before cancellation")
	}
	if passCount >= 3 {
		t.Fatalf("expected mid-run cancellation before all 3 shards finished, got %d", passCount)
	}

	durations, err := LoadDurations(durationsFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("YOLO_DURABLE_DIR", durable)
	var countsResume CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s-resume"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &countsResume,
	}); err != nil {
		t.Fatalf("resume Run failed: %v", err)
	}
	if countsResume.Groups != 3 {
		t.Fatalf("expected 3 duration-targeted shards (60s / 25s), got %+v", countsResume)
	}
	if countsResume.CachedGroups < passCount || countsResume.CachedGroups >= 3 {
		t.Fatalf("expected resumed run to skip %d..2 completed shards, got %+v", passCount, countsResume)
	}

	var countsAllHit CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s-hit"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &countsAllHit,
	}); err != nil {
		t.Fatalf("all-hit Run failed: %v", err)
	}
	if countsAllHit.Hit != 1 || countsAllHit.CachedGroups != 3 {
		t.Fatalf("expected full 3/3 shard cache hit on repeat, got %+v", countsAllHit)
	}
}

func TestShardsSingleCompileNarrowedReadTestsInvalidation(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := requireTempDir(t)
	repo := filepath.Join(root, "repo")
	mod := filepath.Join(repo, "tools", "tillr-narrow")
	for _, d := range []string{
		filepath.Join(repo, "tools", "gate"),
		filepath.Join(repo, "data"),
		mod,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "disabled-tests.json"), []byte("{\"version\":1,\"disabled\":[]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "data", "a.txt"), []byte("a-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "data", "b.txt"), []byte("b-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	edgesJSON := `{
  "github.com/mschulkind-oss/tillr-narrow": {
    "reads": ["data/a.txt", "data/b.txt"],
    "read_tests": {
      "data/a.txt": ["TestAlpha"],
      "data/b.txt": ["TestBeta"]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte(edgesJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-narrow\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package narrow

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEdgeInputs(t *testing.T) { _ = os.Getenv("TILLR_GATE_EDGE_INPUTS") }
func TestAlpha(t *testing.T) {
	if _, err := os.ReadFile(filepath.Join("..", "..", "data", "a.txt")); err != nil {
		t.Fatal(err)
	}
}
func TestBeta(t *testing.T) {
	if _, err := os.ReadFile(filepath.Join("..", "..", "data", "b.txt")); err != nil {
		t.Fatal(err)
	}
}
`
	if err := os.WriteFile(filepath.Join(mod, "narrow_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	durationsJSON := `{
  "github.com/mschulkind-oss/tillr-narrow": {
    "TestAlpha": 15.0,
    "TestBeta": 15.0
  }
}`
	durationsFile := filepath.Join(repo, "tools", "go-test-durations.json")
	if err := os.WriteFile(durationsFile, []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")

	durations, err := LoadDurations(durationsFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(root, "durable"))

	var counts1 CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s1"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &counts1,
	}); err != nil {
		t.Fatalf("run1 failed: %v", err)
	}
	if counts1.Groups != 2 || counts1.CachedGroups != 0 {
		t.Fatalf("expected 2 uncached shards on run1, got %+v", counts1)
	}

	// Modify only data/a.txt; TestBeta's shard must still hit and skip.
	if err := os.WriteFile(filepath.Join(repo, "data", "a.txt"), []byte("a-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	var counts2 CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s2"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &counts2,
	}); err != nil {
		t.Fatalf("run2 failed: %v", err)
	}
	if counts2.Groups != 2 || counts2.CachedGroups != 1 || counts2.Partial != 1 {
		t.Fatalf("expected 1 of 2 shards cached (partial) after editing data/a.txt, got %+v", counts2)
	}
}

func TestShardsSingleCompileSubpackageRelativeTestdata(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := requireTempDir(t)
	repo := filepath.Join(root, "repo")
	mod := filepath.Join(repo, "tools", "tillr-sub")
	subpkg := filepath.Join(mod, "subpkg")
	for _, d := range []string{
		filepath.Join(repo, "tools", "gate"),
		filepath.Join(subpkg, "testdata"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "disabled-tests.json"), []byte("{\"version\":1,\"disabled\":[]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-sub\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subpkg, "testdata", "hello.txt"), []byte("hello-subpkg"), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package subpkg

import (
	"os"
	"testing"
)

func TestSubA(t *testing.T) {
	b, err := os.ReadFile("testdata/hello.txt")
	if err != nil || string(b) != "hello-subpkg" {
		t.Fatalf("read testdata/hello.txt: %v (%q)", err, string(b))
	}
}

func TestSubB(t *testing.T) {
	b, err := os.ReadFile("testdata/hello.txt")
	if err != nil || string(b) != "hello-subpkg" {
		t.Fatalf("read testdata/hello.txt: %v (%q)", err, string(b))
	}
}
`
	if err := os.WriteFile(filepath.Join(subpkg, "sub_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	durationsJSON := `{
  "github.com/mschulkind-oss/tillr-sub/subpkg": {
    "TestSubA": 15.0,
    "TestSubB": 15.0
  }
}`
	durationsFile := filepath.Join(repo, "tools", "go-test-durations.json")
	if err := os.WriteFile(durationsFile, []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")

	durations, err := LoadDurations(durationsFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(root, "durable"))

	var counts CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s-sub"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &counts,
	}); err != nil {
		t.Fatalf("subpackage sharded Run failed: %v", err)
	}
	if counts.Groups != 2 || counts.CachedGroups != 0 {
		t.Fatalf("expected 2 uncached shards on subpackage run1, got %+v", counts)
	}
}

func TestShardsSingleCompileNarrowedBuildTestsInvalidation(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := requireTempDir(t)
	repo := filepath.Join(root, "repo")
	mod := filepath.Join(repo, "tools", "tillr-buildnarrow")
	helperMod := filepath.Join(repo, "tools", "tillr-helper")
	for _, d := range []string{
		filepath.Join(repo, "tools", "gate"),
		mod,
		filepath.Join(helperMod, "cmd", "toolA"),
		filepath.Join(helperMod, "cmd", "toolB"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "disabled-tests.json"), []byte("{\"version\":1,\"disabled\":[]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helperMod, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-helper\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helperMod, "cmd", "toolA", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helperMod, "cmd", "toolB", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edgesJSON := `{
  "github.com/mschulkind-oss/tillr-buildnarrow": {
    "builds": [
      "github.com/mschulkind-oss/tillr-helper/cmd/toolA",
      "github.com/mschulkind-oss/tillr-helper/cmd/toolB"
    ],
    "build_tests": {
      "github.com/mschulkind-oss/tillr-helper/cmd/toolA": ["TestBuildA"],
      "github.com/mschulkind-oss/tillr-helper/cmd/toolB": ["TestBuildB"]
    }
  }
}`
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte(edgesJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-buildnarrow\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package buildnarrow

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestEdgeInputs(t *testing.T) { _ = os.Getenv("TILLR_GATE_EDGE_INPUTS") }
func TestBuildA(t *testing.T) {
	out, err := exec.Command("go", "-C", filepath.Join("..", "tillr-helper"), "buil"+"d", "-o", filepath.Join(t.TempDir(), "a"), "./cmd/toolA").CombinedOutput()
	if err != nil {
		t.Fatalf("build toolA: %v\n%s", err, out)
	}
}
func TestBuildB(t *testing.T) {
	out, err := exec.Command("go", "-C", filepath.Join("..", "tillr-helper"), "buil"+"d", "-o", filepath.Join(t.TempDir(), "b"), "./cmd/toolB").CombinedOutput()
	if err != nil {
		t.Fatalf("build toolB: %v\n%s", err, out)
	}
}
`
	if err := os.WriteFile(filepath.Join(mod, "bn_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	durationsJSON := `{
  "github.com/mschulkind-oss/tillr-buildnarrow": {
    "TestBuildA": 15.0,
    "TestBuildB": 15.0
  }
}`
	durationsFile := filepath.Join(repo, "tools", "go-test-durations.json")
	if err := os.WriteFile(durationsFile, []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")

	durations, err := LoadDurations(durationsFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(root, "durable"))

	var counts1 CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s1"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &counts1,
	}); err != nil {
		t.Fatalf("run1 failed: %v", err)
	}
	if counts1.Groups != 2 || counts1.CachedGroups != 0 {
		t.Fatalf("expected 2 uncached shards on run1, got %+v", counts1)
	}

	// Modify only toolA; TestBuildB's shard must remain cached and skip.
	if err := os.WriteFile(filepath.Join(helperMod, "cmd", "toolA", "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var counts2 CacheCounts
	if _, err := Run(mod, 4, durations, filepath.Join(root, "s2"), "0", RunOptions{
		Cache:          true,
		Landlock:       true,
		SharedVerdicts: true,
		CacheCounts:    &counts2,
	}); err != nil {
		t.Fatalf("run2 failed: %v", err)
	}
	if counts2.Groups != 2 || counts2.CachedGroups != 1 || counts2.Partial != 1 {
		t.Fatalf("expected 1 of 2 shards cached (partial) after editing toolA, got %+v", counts2)
	}
}
