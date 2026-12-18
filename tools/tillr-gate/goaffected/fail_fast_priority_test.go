package goaffected_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

// hintRepo builds a one-module repo whose packages a, b and c have no test files, so each
// selected package is one whole-package invocation. The fake runner sees the import path as
// the last command argument.
func hintRepo(t *testing.T) (string, *goaffected.Selection) {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/hints\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YOLO_DURABLE_DIR", t.TempDir())
	var sel goaffected.Selection
	for _, name := range []string{"a", "b", "c"} {
		if err := os.MkdirAll(filepath.Join(repo, name), 0o755); err != nil {
			t.Fatal(err)
		}
		sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
			Module:     ".",
			ImportPath: "example.com/hints/" + name,
			DirRel:     name,
		})
	}
	return repo, &sel
}

// runHinted runs the selection one package at a time (so the order is observable) and
// returns the import paths in the order the runner started them, with the run's rc.
func runHinted(t *testing.T, repo string, sel *goaffected.Selection, failing string) ([]string, int) {
	t.Helper()
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	var mu sync.Mutex
	var started []string
	rc, _, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		DisableProgress: true,
		RunCommand: func(cmd []string, _ string, _ []string, _ func(string)) (int, string, error) {
			pkg := cmd[len(cmd)-1]
			mu.Lock()
			started = append(started, pkg)
			mu.Unlock()
			if strings.HasSuffix(pkg, "/"+failing) && failing != "" {
				return 1, "{\"Action\":\"fail\",\"Package\":\"" + pkg + "\"}\n", nil
			}
			return 0, "{\"Action\":\"pass\",\"Package\":\"" + pkg + "\"}\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	return started, rc
}

func writeUnits(t *testing.T, units []string) string {
	t.Helper()
	raw, err := json.Marshal(units)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "units.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGoAffectedDefaultOrderWithHintsUnset(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	t.Setenv(goaffected.PriorityUnitsEnv, "")
	repo, sel := hintRepo(t)
	started, rc := runHinted(t, repo, sel, "")
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	want := []string{"example.com/hints/a", "example.com/hints/b", "example.com/hints/c"}
	if strings.Join(started, " ") != strings.Join(want, " ") {
		t.Fatalf("started = %v, want %v (full run, selection order)", started, want)
	}
}

func TestGoAffectedPriorityUnitsRunFirst(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	repo, sel := hintRepo(t)
	t.Setenv(goaffected.PriorityUnitsEnv, writeUnits(t, []string{"example.com/hints/c"}))
	started, rc := runHinted(t, repo, sel, "")
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	want := []string{"example.com/hints/c", "example.com/hints/a", "example.com/hints/b"}
	if strings.Join(started, " ") != strings.Join(want, " ") {
		t.Fatalf("started = %v, want %v", started, want)
	}
}

func TestGoAffectedPriorityUnitsMatchPackageTestAndRelativeForms(t *testing.T) {
	// "pkg:Test" and a bare package path both prioritise the package. Test-name units need a
	// test list, which whole-package fixtures lack, so they are not covered here.
	cases := map[string][]string{
		"pkg:Test":         {"example.com/hints/b:TestX"},
		"relative path":    {"b"},
		"unknown is inert": {"example.com/hints/zzz"},
	}
	for name, units := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv(goaffected.FailFastEnv, "")
			repo, sel := hintRepo(t)
			t.Setenv(goaffected.PriorityUnitsEnv, writeUnits(t, units))
			started, _ := runHinted(t, repo, sel, "")
			if name == "unknown is inert" {
				if started[0] != "example.com/hints/a" {
					t.Fatalf("started = %v, want selection order for an inert unit", started)
				}
				return
			}
			if started[0] != "example.com/hints/b" {
				t.Fatalf("started = %v, want b first", started)
			}
		})
	}
}

func TestGoAffectedMalformedPriorityFileIsIgnored(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	repo, sel := hintRepo(t)
	bad := filepath.Join(t.TempDir(), "units.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(goaffected.PriorityUnitsEnv, bad)
	started, rc := runHinted(t, repo, sel, "")
	if rc != 0 || started[0] != "example.com/hints/a" {
		t.Fatalf("rc=%d started=%v, want default order and rc 0", rc, started)
	}
}

func TestGoAffectedFailFastCancelsUnstartedPackages(t *testing.T) {
	t.Setenv(goaffected.PriorityUnitsEnv, "")
	t.Setenv(goaffected.FailFastEnv, "1")
	repo, sel := hintRepo(t)
	started, rc := runHinted(t, repo, sel, "a")
	if rc == 0 {
		t.Fatal("rc = 0, want a failing run")
	}
	if len(started) != 1 || started[0] != "example.com/hints/a" {
		t.Fatalf("started = %v, want only the failing package a", started)
	}
}

func TestGoAffectedWithoutFailFastRunsEverythingAfterFailure(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	t.Setenv(goaffected.PriorityUnitsEnv, "")
	repo, sel := hintRepo(t)
	started, rc := runHinted(t, repo, sel, "a")
	if rc == 0 {
		t.Fatal("rc = 0, want a failing run")
	}
	if len(started) != 3 {
		t.Fatalf("started = %v, want all three packages", started)
	}
}

// TestGoAffectedFailFastVerdictsRecordOnlyCompletedPasses inspects the verdict file after a
// fail-fast run: the package that passed before the failure is recorded, while the failing
// package and the package cancelled behind it are not, so no reusable pass is published for
// tests that never ran.
func TestGoAffectedFailFastVerdictsRecordOnlyCompletedPasses(t *testing.T) {
	t.Setenv(goaffected.PriorityUnitsEnv, "")
	t.Setenv(goaffected.FailFastEnv, "1")
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tools/gate/go-test-edges.json", "{}\n")
	write("tools/go-test-durations.json", "{}\n")
	names := []string{"a", "b", "c"}
	for _, n := range names {
		write("tools/tillr-"+n+"/go.mod", "module github.com/mschulkind-oss/tillr-"+n+"\n\ngo 1.22\n")
		write("tools/tillr-"+n+"/"+n+".go", "package "+n+"\n")
		write("tools/tillr-"+n+"/"+n+"_test.go", "package "+n+"\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n")
	}
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "base")

	var sel goaffected.Selection
	for _, n := range names {
		sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
			Module: "tools/tillr-" + n, ImportPath: "github.com/mschulkind-oss/tillr-" + n,
			DirRel: "tools/tillr-" + n, TestFiles: []string{n + "_test.go"}, Reason: "direct",
		})
	}
	verdictsOut := filepath.Join(tmp, "out", goaffected.GoPackageVerdictsFile)
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(tmp, "durable"))

	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	rc, out, _, err := goaffected.RunSelectedTests(repo, &sel, goaffected.RunOptions{
		DisableProgress: true,
		VerdictsOut:     verdictsOut,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			pkg := "github.com/mschulkind-oss/" + filepath.Base(cwd)
			if strings.HasSuffix(cwd, "tillr-b") {
				return 1, `{"Action":"fail","Package":"` + pkg + `","Elapsed":0.01}` + "\n", nil
			}
			return 0, `{"Action":"pass","Package":"` + pkg + `","Elapsed":0.01}` + "\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	if rc == 0 {
		t.Fatalf("rc = 0, want a failing run\n%s", out)
	}
	final := goaffected.LoadPackageVerdictsFile(verdictsOut)
	if final == nil {
		t.Fatal("no verdict file written")
	}
	if _, ok := final.Packages["github.com/mschulkind-oss/tillr-a"]; !ok {
		t.Fatalf("verdicts = %+v, want the completed pass for a", final.Packages)
	}
	for _, n := range []string{"b", "c"} {
		if _, ok := final.Packages["github.com/mschulkind-oss/tillr-"+n]; ok {
			t.Fatalf("verdicts record %s, which did not complete a passing run", n)
		}
	}
}

// TestGoAffectedPriorityTestInUnshardedPackageRunsFirst: a priority test named inside a
// package too small to shard runs in a front invocation (-run on that test), and the rest of
// the package runs after it with that test skipped.
func TestGoAffectedPriorityTestInUnshardedPackageRunsFirst(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	t.Setenv(goaffected.PriorityUnitsEnv, writeUnits(t, []string{"example.com/hints/d:TestGamma"}))
	repo, _ := hintRepo(t)
	dir := filepath.Join(repo, "d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := "package d\n\nimport \"testing\"\n\nfunc TestAlpha(t *testing.T) {}\nfunc TestBeta(t *testing.T) {}\nfunc TestGamma(t *testing.T) {}\n"
	if err := os.WriteFile(filepath.Join(dir, "d_test.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	sel := &goaffected.Selection{Selected: []goaffected.SelectedPackage{{
		Module: ".", ImportPath: "example.com/hints/d", DirRel: "d",
	}}}

	var mu sync.Mutex
	var runs [][]string
	rc, _, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		DisableProgress: true,
		RunCommand: func(cmd []string, _ string, _ []string, _ func(string)) (int, string, error) {
			mu.Lock()
			runs = append(runs, cmd)
			mu.Unlock()
			return 0, "{\"Action\":\"pass\",\"Package\":\"example.com/hints/d\"}\n", nil
		},
	})
	if err != nil || rc != 0 {
		t.Fatalf("rc=%d err=%v", rc, err)
	}
	if len(runs) != 2 {
		t.Fatalf("got %d invocations, want the priority test then the rest: %v", len(runs), runs)
	}
	flagValue := func(cmd []string, flag string) string {
		for i, a := range cmd {
			if a == flag && i+1 < len(cmd) {
				return cmd[i+1]
			}
		}
		return ""
	}
	// The runner runs invocations concurrently, so pick them by flag, not start order.
	var front, rest []string
	for _, cmd := range runs {
		if flagValue(cmd, "-run") != "" {
			front = cmd
		} else {
			rest = cmd
		}
	}
	if front == nil || rest == nil {
		t.Fatalf("want a -run invocation and a -skip invocation, got %v", runs)
	}
	if got := flagValue(front, "-run"); !strings.Contains(got, "TestGamma") || strings.Contains(got, "TestAlpha") {
		t.Fatalf("front -run = %q, want only TestGamma", got)
	}
	if got := flagValue(rest, "-skip"); !strings.Contains(got, "TestGamma") || strings.Contains(got, "TestAlpha") {
		t.Fatalf("rest -skip = %q, want TestGamma skipped and TestAlpha run", got)
	}
}

// fiveHintRepo is hintRepo with two more whole-package invocations, d and e.
func fiveHintRepo(t *testing.T) (string, *goaffected.Selection) {
	t.Helper()
	repo, sel := hintRepo(t)
	for _, name := range []string{"d", "e"} {
		if err := os.MkdirAll(filepath.Join(repo, name), 0o755); err != nil {
			t.Fatal(err)
		}
		sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
			Module: ".", ImportPath: "example.com/hints/" + name, DirRel: name,
		})
	}
	return repo, sel
}

// runWithWorkers runs the selection with procs workers and returns, in order, each "start" and
// "end" event by package name. The slow package yields the processor many times before it ends,
// so an ordinary invocation that overlapped it would show a start before its end. failing
// names the package that reports a failure, or "".
func runWithWorkers(t *testing.T, repo string, sel *goaffected.Selection, procs int, failing, slow string) ([]string, int) {
	t.Helper()
	prev := runtime.GOMAXPROCS(procs)
	defer runtime.GOMAXPROCS(prev)

	var mu sync.Mutex
	var events []string
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	rc, _, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		DisableProgress: true,
		RunCommand: func(cmd []string, _ string, _ []string, _ func(string)) (int, string, error) {
			pkg := cmd[len(cmd)-1]
			name := pkg[strings.LastIndex(pkg, "/")+1:]
			record("start " + name)
			if name == slow {
				for range 10000 {
					runtime.Gosched()
				}
			}
			record("end " + name)
			if failing != "" && name == failing {
				return 1, "{\"Action\":\"fail\",\"Package\":\"" + pkg + "\"}\n", nil
			}
			return 0, "{\"Action\":\"pass\",\"Package\":\"" + pkg + "\"}\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	return events, rc
}

func eventPosition(events []string, ev string) int {
	for i, e := range events {
		if e == ev {
			return i
		}
	}
	return -1
}

// TestGoAffectedPriorityRoundFinishesBeforeOrdinaryStarts: with more workers than priority
// invocations, the ordinary invocations still start only after the priority round has ended.
func TestGoAffectedPriorityRoundFinishesBeforeOrdinaryStarts(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	t.Setenv(goaffected.PriorityUnitsEnv, writeUnits(t, []string{"example.com/hints/c"}))
	repo, sel := fiveHintRepo(t)
	events, rc := runWithWorkers(t, repo, sel, 8, "", "c")
	if rc != 0 {
		t.Fatalf("rc = %d, want 0; events %v", rc, events)
	}
	endC := eventPosition(events, "end c")
	if endC < 0 {
		t.Fatalf("priority package c never ended: %v", events)
	}
	for _, name := range []string{"a", "b", "d", "e"} {
		if pos := eventPosition(events, "start "+name); pos < endC {
			t.Fatalf("ordinary %s started (event %d) before priority c ended (event %d): %v", name, pos, endC, events)
		}
	}
}

// TestGoAffectedFailFastPriorityFailureLeavesOrdinaryUnstarted: with more workers than priority
// invocations and TILLR_GATE_FAIL_FAST=1, a failing priority invocation leaves every ordinary
// invocation unstarted.
func TestGoAffectedFailFastPriorityFailureLeavesOrdinaryUnstarted(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "1")
	t.Setenv(goaffected.PriorityUnitsEnv, writeUnits(t, []string{"example.com/hints/a"}))
	repo, sel := fiveHintRepo(t)
	events, rc := runWithWorkers(t, repo, sel, 8, "a", "")
	if rc == 0 {
		t.Fatalf("rc = 0, want a failing run; events %v", events)
	}
	if eventPosition(events, "start a") < 0 {
		t.Fatalf("priority package a never started: %v", events)
	}
	for _, name := range []string{"b", "c", "d", "e"} {
		if eventPosition(events, "start "+name) >= 0 {
			t.Fatalf("ordinary %s started after the priority failure: %v", name, events)
		}
	}
}

// TestGoAffectedPriorityMatchesRepoRelativeDir: a unit naming a package by its repository-relative
// directory matches it, even though the module-relative path of that directory differs.
func TestGoAffectedPriorityMatchesRepoRelativeDir(t *testing.T) {
	t.Setenv(goaffected.FailFastEnv, "")
	t.Setenv(goaffected.PriorityUnitsEnv, writeUnits(t, []string{"tools/x/cli:TestBroken"}))
	repo, sel := hintRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "tools", "x", "cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
		Module: "tools/x", ImportPath: "example.com/other/cli", DirRel: "tools/x/cli",
	})
	started, rc := runHinted(t, repo, sel, "")
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if len(started) != 4 || started[0] != "example.com/other/cli" {
		t.Fatalf("started = %v, want the repo-relative dir tools/x/cli first", started)
	}
}
