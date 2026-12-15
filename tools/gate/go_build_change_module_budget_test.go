package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

// This test intentionally does not run in parallel: GOMAXPROCS is process-global.
func TestGoBuildChangeModuleBudgetGOMAXPROCS2(t *testing.T) {
	t.Setenv("GOMAXPROCS", "2")
	previous := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previous)

	modules := []string{"a", "b", "c", "d", "e", "f"}
	files := make(map[string]string)
	changes := make(map[string]string)
	for _, mod := range modules {
		name := "tools/" + mod + "/go.mod"
		files[name] = "module fixture/" + mod + "\n\ngo 1.26.0\n"
		files["tools/"+mod+"/p.go"] = "package fixture\n"
		// Module-wide changes avoid the package-query fallback entirely.
		changes[name] = files[name] + "\n// changed module metadata\n"
	}
	root := initGoVetFixtureRepo(t, files)
	writeGoVetFixtureFiles(t, root, changes)
	base, head := commitGoVetFixture(t, root, "change six independent modules")
	scratch := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		// All synchronization channels are created inside the bubble, so blocked
		// fake commands are durably blocked and Wait needs no wall-clock timeout.
		release := make(chan struct{})
		done := make(chan struct{})
		var mu sync.Mutex
		active, peak := 0, 0
		visited := make(map[string]int)
		tool := filepath.Join(scratch, "fake-toolexec")
		run := func(args []string, dir string, env []string) (int, string, string, error) {
			if len(args) < 2 || args[0] != "go" || args[1] != "test" {
				return 0, "", "", fmt.Errorf("unexpected fake command: %v", args)
			}
			if !strings.Contains(strings.Join(args, " "), "-toolexec "+tool+" ") {
				return 0, "", "", fmt.Errorf("expected fixture tool in %v", args)
			}
			if !strings.Contains("\n"+strings.Join(env, "\n")+"\n", "\nGOMAXPROCS=2\n") {
				return 0, "", "", fmt.Errorf("fake command did not inherit GOMAXPROCS=2")
			}
			mu.Lock()
			visited[filepath.Base(dir)]++
			active++
			if active > peak {
				peak = active
			}
			mu.Unlock()
			<-release
			mu.Lock()
			active--
			mu.Unlock()
			return 0, "", "", nil
		}
		var stdout, stderr strings.Builder
		var code int
		go func() {
			defer close(done)
			// The fake command never executes a tool. Avoid installing the real
			// linker wrapper in the user's cache just to exercise admission.
			toolPath := func() (string, error) { return tool, nil }
			code = runGoBuildChangeWithTool(root, base, head, scratch, run, toolPath, &stdout, &stderr)
		}()

		synctest.Wait()
		mu.Lock()
		initialActive, initialPeak := active, peak
		mu.Unlock()
		// Nonfatal checks ensure even a red regression releases and joins all jobs.
		if initialActive != 2 {
			t.Errorf("initial blocked module jobs = %d, want 2 with GOMAXPROCS=2", initialActive)
		}
		if initialPeak > 2 {
			t.Errorf("peak module jobs before release = %d, budget 2", initialPeak)
		}
		close(release)
		<-done
		synctest.Wait()

		mu.Lock()
		finalActive, finalPeak := active, peak
		visits := make(map[string]int, len(visited))
		for mod, count := range visited {
			visits[mod] = count
		}
		mu.Unlock()
		if finalPeak != 2 || finalActive != 0 {
			t.Errorf("completed module jobs: peak=%d active=%d, want peak=2 active=0", finalPeak, finalActive)
		}
		if len(visits) != len(modules) {
			t.Errorf("visited %d modules, want %d: %v", len(visits), len(modules), visits)
		}
		lastReport := -1
		for _, mod := range modules {
			if visits[mod] != 1 {
				t.Errorf("module %s visited %d times, want once", mod, visits[mod])
			}
			report := "go-build: compiling tools/" + mod + " ("
			index := strings.Index(stdout.String(), report)
			if index < 0 || index <= lastReport {
				t.Errorf("missing or out-of-order report %q: %s", report, stdout.String())
			}
			lastReport = index
		}
		if code != 0 || stderr.Len() != 0 || !strings.HasSuffix(stdout.String(), "go-build: ok (6 modules)\n") {
			t.Errorf("exit=%d stdout=%q stderr=%q, want successful six-module report", code, stdout.String(), stderr.String())
		}
	})
}
