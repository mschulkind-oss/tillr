//go:build linux

package goaffected_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
)

func initGitRepoForSingleCompile(t *testing.T, repo string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"add", "."},
		{"commit", "-qm", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestGoAffectedSingleCompileDurationTargetedCancelResumeAndZeroLeakage(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	if childRepo := os.Getenv("TILLR_TEST_GOAFFECTED_CANCEL_CHILD_REPO"); childRepo != "" {
		sel := &goaffected.Selection{
			Selected: []goaffected.SelectedPackage{
				{
					Module:     "tools/tillr-sc",
					ImportPath: "github.com/mschulkind-oss/tillr-sc",
					DirRel:     "tools/tillr-sc",
					TestFiles:  []string{"sc_test.go"},
					Reason:     "import",
				},
			},
		}
		rc, out, _, err := goaffected.RunSelectedTests(childRepo, sel, goaffected.RunOptions{
			Landlock:        true,
			SharedVerdicts:  true,
			DisableProgress: true,
		})
		if err != nil || rc != 0 {
			t.Fatalf("child RunSelectedTests failed: rc=%d err=%v\n%s", rc, err, out)
		}
		return
	}

	t.Setenv("TILLR_RUN_ID", "")
	root := t.TempDir()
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
func TestSlowC(t *testing.T) { time.Sleep(1500 * time.Millisecond) }
func TestSlowD(t *testing.T) { time.Sleep(1500 * time.Millisecond) }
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
	if err := os.WriteFile(filepath.Join(repo, "tools", "go-test-durations.json"), []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	initGitRepoForSingleCompile(t, repo)

	durable := filepath.Join(root, "durable")
	t.Setenv("YOLO_DURABLE_DIR", durable)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestGoAffectedSingleCompileDurationTargetedCancelResumeAndZeroLeakage$")
	cmd.Env = append(os.Environ(),
		"TILLR_TEST_GOAFFECTED_CANCEL_CHILD_REPO="+repo,
		"YOLO_DURABLE_DIR="+durable,
		"TILLR_RUN_ID=",
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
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
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if passCount == 0 {
		t.Fatalf("expected at least 1 immediate shard .pass.json checkpoint before cancellation")
	}
	if passCount >= 3 {
		t.Fatalf("expected mid-run cancellation before all 3 shards finished, got %d", passCount)
	}

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				Module:     "tools/tillr-sc",
				ImportPath: "github.com/mschulkind-oss/tillr-sc",
				DirRel:     "tools/tillr-sc",
				TestFiles:  []string{"sc_test.go"},
				Reason:     "import",
			},
		},
	}
	rc, out, ev, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err != nil || rc != 0 {
		t.Fatalf("resumed RunSelectedTests failed: rc=%d err=%v\n%s", rc, err, out)
	}
	if ev == nil || len(ev.Packages) != 1 || ev.Packages[0].Shards != 3 {
		t.Fatalf("expected 3 shards in resumed evidence, got %+v", ev)
	}
	if ev.Packages[0].CachedShards < passCount || ev.Packages[0].CachedShards >= 3 {
		t.Fatalf("expected %d..2 cached shards on resume, got %+v", passCount, ev.Packages[0])
	}

	// Repeat run must skip all 3 shards.
	rc2, out2, ev2, err2 := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err2 != nil || rc2 != 0 {
		t.Fatalf("repeat RunSelectedTests failed: rc=%d err=%v\n%s", rc2, err2, out2)
	}
	if ev2 == nil || len(ev2.Packages) != 1 || ev2.Packages[0].CachedShards != 3 {
		t.Fatalf("expected 3/3 cached shards on repeat, got %+v", ev2)
	}
}

func TestGoAffectedSingleCompileNarrowedEdgeInvalidation(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := t.TempDir()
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
	if err := os.WriteFile(filepath.Join(repo, "tools", "go-test-durations.json"), []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	initGitRepoForSingleCompile(t, repo)
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(root, "durable"))

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				Module:     "tools/tillr-narrow",
				ImportPath: "github.com/mschulkind-oss/tillr-narrow",
				DirRel:     "tools/tillr-narrow",
				TestFiles:  []string{"narrow_test.go"},
				Reason:     "import",
			},
		},
	}

	rc1, out1, ev1, err1 := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err1 != nil || rc1 != 0 {
		t.Fatalf("run1 failed: rc=%d err=%v\n%s", rc1, err1, out1)
	}
	if ev1 == nil || len(ev1.Packages) != 1 || ev1.Packages[0].Shards != 2 || ev1.Packages[0].CachedShards != 0 {
		t.Fatalf("expected 2 uncached shards on run1, got %+v", ev1)
	}

	// Modify only data/a.txt; TestBeta's shard must remain cached and skip.
	if err := os.WriteFile(filepath.Join(repo, "data", "a.txt"), []byte("a-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc2, out2, ev2, err2 := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err2 != nil || rc2 != 0 {
		t.Fatalf("run2 failed: rc=%d err=%v\n%s", rc2, err2, out2)
	}
	if ev2 == nil || len(ev2.Packages) != 1 || ev2.Packages[0].Shards != 2 || ev2.Packages[0].CachedShards != 1 {
		t.Fatalf("expected 1 of 2 shards cached after editing data/a.txt, got %+v", ev2)
	}
}

func TestGoAffectedSingleCompileSubpackageRelativeTestdata(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := t.TempDir()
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
	if err := os.WriteFile(filepath.Join(repo, "tools", "go-test-durations.json"), []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	initGitRepoForSingleCompile(t, repo)
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(root, "durable"))

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				Module:     "tools/tillr-sub",
				ImportPath: "github.com/mschulkind-oss/tillr-sub/subpkg",
				DirRel:     "tools/tillr-sub/subpkg",
				TestFiles:  []string{"sub_test.go"},
				Reason:     "import",
			},
		},
	}

	rc, out, ev, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err != nil || rc != 0 {
		t.Fatalf("subpackage RunSelectedTests failed: rc=%d err=%v\n%s", rc, err, out)
	}
	if ev == nil || len(ev.Packages) != 1 || ev.Packages[0].Shards != 2 {
		t.Fatalf("expected 2 shards for subpackage, got %+v", ev)
	}
}

func TestGoAffectedSingleCompileNarrowedBuildTestsInvalidation(t *testing.T) {
	if runtime.GOOS != "linux" || !landlock.Available() {
		t.Skip("linux landlock not available")
	}
	t.Setenv("TILLR_RUN_ID", "")

	root := t.TempDir()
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
	if err := os.WriteFile(filepath.Join(repo, "tools", "go-test-durations.json"), []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	initGitRepoForSingleCompile(t, repo)
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(root, "durable"))

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				Module:     "tools/tillr-buildnarrow",
				ImportPath: "github.com/mschulkind-oss/tillr-buildnarrow",
				DirRel:     "tools/tillr-buildnarrow",
				TestFiles:  []string{"bn_test.go"},
				Reason:     "import",
			},
		},
	}

	rc1, out1, ev1, err1 := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err1 != nil || rc1 != 0 {
		t.Fatalf("run1 failed: rc=%d err=%v\n%s", rc1, err1, out1)
	}
	if ev1 == nil || len(ev1.Packages) != 1 || ev1.Packages[0].Shards != 2 || ev1.Packages[0].CachedShards != 0 {
		t.Fatalf("expected 2 uncached shards on run1, got %+v", ev1)
	}

	// Modify only toolA; TestBuildB's shard must remain cached and skip.
	if err := os.WriteFile(filepath.Join(helperMod, "cmd", "toolA", "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc2, out2, ev2, err2 := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		SharedVerdicts:  true,
		DisableProgress: true,
	})
	if err2 != nil || rc2 != 0 {
		t.Fatalf("run2 failed: rc=%d err=%v\n%s", rc2, err2, out2)
	}
	if ev2 == nil || len(ev2.Packages) != 1 || ev2.Packages[0].Shards != 2 || ev2.Packages[0].CachedShards != 1 {
		t.Fatalf("expected 1 of 2 shards cached after editing toolA, got %+v", ev2)
	}
}
