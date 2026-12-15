package goaffected_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

// RunCommand replaces go test. Check parsed results, not just callback counts:
// the runner prints only the failing package's output.
func TestRunSelectedTestsWorkerBudgetPreservesAllResults(t *testing.T) {
	// Do not parallelize: both scheduler and environment settings are process-wide.
	old := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(old)
	t.Setenv("GOMAXPROCS", "2")
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(t.TempDir(), "durable"))
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tools/gate/go-test-edges.json", "{}\n")
	write("tools/go-test-durations.json", "{}\n")
	const jobs = 32 // More work than the original 16-worker pool can take at once.
	sel := &goaffected.Selection{}
	want := make(map[string]int64, jobs)
	for i := 0; i < jobs; i++ {
		ip := fmt.Sprintf("example.test/budget/p%02d", i)
		dir := fmt.Sprintf("tools/budget/p%02d", i)
		write(dir+"/go.mod", "module "+ip+"\n\ngo 1.22\n")
		body := ""
		if i == jobs-1 {
			body = `t.Fatal("budget final failure")`
		}
		write(dir+"/budget_test.go", "package budget\nimport \"testing\"\nfunc TestBudget(t *testing.T) {"+body+"}\n")
		sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
			ImportPath: ip, Module: dir, DirRel: dir,
			TestFiles: []string{"budget_test.go"}, SelectedTests: []string{"TestBudget"}, Reason: "import",
		})
		want[ip] = int64(i+1) * 1000
	}

	var mu sync.Mutex
	active, peak := 0, 0
	seen := make(map[string]int, jobs)
	var badCommands []string
	fake := func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
		// Validate before indexing so malformed commands report a useful failure.
		if len(cmd) < 3 {
			mu.Lock()
			badCommands = append(badCommands, fmt.Sprint(cmd))
			mu.Unlock()
			return 2, "malformed fake go test command\n", nil
		}
		ip := cmd[len(cmd)-1]
		elapsedMS, known := want[ip]
		mu.Lock()
		if cmd[0] != "go" || cmd[1] != "test" || !known {
			badCommands = append(badCommands, fmt.Sprint(cmd))
		}
		seen[ip]++
		active++
		if active > peak {
			peak = active
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			active--
			mu.Unlock()
		}()

		// Unique package/elapsed pairs let evidence detect discarded results;
		// the runner intentionally omits passing readable output. Keep a named
		// test and package failure so a nonzero exit alone cannot satisfy this.
		action, rc := "pass", 0
		if ip == "example.test/budget/p31" {
			action, rc = "fail", 1
		}
		out := fmt.Sprintf("{\"Action\":\"run\",\"Package\":%q,\"Test\":\"TestBudget\"}\n", ip)
		out += fmt.Sprintf("{\"Action\":\"output\",\"Package\":%q,\"Output\":%q}\n", ip, "budget-result:"+ip+"\n")
		out += fmt.Sprintf("{\"Action\":%q,\"Package\":%q,\"Test\":\"TestBudget\",\"Elapsed\":%d}\n", action, ip, elapsedMS/1000)
		out += fmt.Sprintf("{\"Action\":%q,\"Package\":%q,\"Elapsed\":%d}\n", action, ip, elapsedMS/1000)
		return rc, out, nil
	}
	// Synchronous completion joins every runner worker before global restoration
	// and TempDir cleanup. An authorized test process supplies the outer timeout.
	rc, out, ev, err := goaffected.RunSelectedTests(root, sel, goaffected.RunOptions{
		DisableProgress: true, RunCommand: fake,
	})
	if err != nil || rc != 1 {
		t.Errorf("runner rc=%d err=%v; want rc=1 from retained final failure", rc, err)
	}
	const failedIP = "example.test/budget/p31"
	if n := strings.Count(out, "budget-result:"+failedIP+"\n"); n != 1 {
		t.Errorf("final failure result markers=%d; want once", n)
	}
	wantSummary := goaffected.FormatFailureSummary([]goaffected.FailedPackage{
		{Package: failedIP, Tests: []string{"TestBudget"}},
	})
	if !strings.HasSuffix(out, wantSummary) {
		t.Errorf("missing exact final package/test failure summary: %s", out)
	}

	mu.Lock()
	defer mu.Unlock()
	// Observe the entire callback lifetime, without requiring overlap. This is
	// a tripwire for observed excess, not deterministic worker-admission proof.
	if peak > 2 {
		t.Errorf("peak callback concurrency=%d; want at most 2", peak)
	}
	if active != 0 || len(seen) != jobs || len(badCommands) != 0 {
		t.Errorf("active=%d distinct=%d badCommands=%v", active, len(seen), badCommands)
	}
	for ip := range want {
		if seen[ip] != 1 {
			t.Errorf("%s invoked %d times; want once", ip, seen[ip])
		}
	}
	if ev == nil {
		t.Fatal("missing evidence")
	}
	evidenceCounts := make(map[string]int, jobs)
	for _, p := range ev.Packages {
		evidenceCounts[p.ImportPath]++
		elapsedMS, known := want[p.ImportPath]
		if !known {
			t.Errorf("unexpected evidence package %s", p.ImportPath)
		}
		if p.ElapsedMS != elapsedMS || p.Shards != 1 || p.Cached || p.Reused || p.CachedShards != 0 {
			t.Errorf("%s parsed evidence=%+v; want elapsed_ms=%d, one uncached shard", p.ImportPath, p, elapsedMS)
		}
	}
	if len(ev.Packages) != jobs {
		t.Errorf("evidence packages=%d; want %d", len(ev.Packages), jobs)
	}
	for ip := range want {
		if evidenceCounts[ip] != 1 {
			t.Errorf("%s evidence entries=%d; want once", ip, evidenceCounts[ip])
		}
	}
}
