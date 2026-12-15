package procguard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestScanRunSurvivorsMatchesOwnedRunExecMarker(t *testing.T) {
	dir := t.TempDir()
	procRoot := filepath.Join(dir, "proc")
	storePath := filepath.Join(dir, "state.db")
	writeFakeProcEntry(t, procRoot, 2001, "S", 1, []string{"worker"}, map[string]string{
		"TILLR_RUN_EXEC_ID": "exec-ended",
		"TILLR_LOOP_STORE":  storePath,
	})
	for _, name := range []string{"cwd", "exe"} {
		if err := os.Symlink(filepath.Join(dir, "unrelated"), filepath.Join(procRoot, "2001", name)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ScanRunSurvivors(SurvivorMatchInput{
		ProcRoot: procRoot, SelfPID: 99999, UID: uint32(os.Geteuid()), StorePath: storePath,
		RequireOwnedProcessMatch: true,
		Runs:                     []RunSurvivorSpec{{RunID: "ended", ExecIDs: map[string]bool{"exec-ended": true}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RunID != "ended" || got[0].Process.PID != 2001 {
		t.Fatalf("ScanRunSurvivors = %+v, want owned exec marker matched to ended run", got)
	}
}

func TestPathWithinPreparedDirFastFilterAndSymlinkCache(t *testing.T) {
	root := t.TempDir()
	realBase := filepath.Join(root, "real")
	aliasBase := filepath.Join(root, "alias")
	scratchDir := filepath.Join(realBase, "lanes", "lane-1", "scratch", "run-1")
	scratchDir10 := filepath.Join(realBase, "lanes", "lane-1", "scratch", "run-10")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scratchDir10, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBase, aliasBase); err != nil {
		t.Fatal(err)
	}
	siblingLink := filepath.Join(realBase, "lanes", "lane-1", "scratch", "cur-link")
	if err := os.Symlink(scratchDir, siblingLink); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(scratchDir, "out.log")
	if err := os.WriteFile(outFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Prepare dir once (pre-resolves symlinks).
	pd := prepareDir(scratchDir)
	if pd == nil {
		t.Fatal("prepareDir returned nil")
	}

	cache := newSymlinkResolveCache()

	// 1. Direct lexical match: zero EvalSymlinks calls.
	before := evalSymlinksCalls.Load()
	if !pathWithinCleanDirCached(outFile, *pd, cache) {
		t.Fatalf("direct path %q should match %q", outFile, pd.raw)
	}
	if got := evalSymlinksCalls.Load() - before; got != 0 {
		t.Fatalf("direct lexical match invoked EvalSymlinks %d times, want 0", got)
	}

	// 2. Unrelated absolute paths, flags, short tokens: zero EvalSymlinks calls.
	before = evalSymlinksCalls.Load()
	for _, unrelated := range []string{
		"/",
		"/usr/bin/node",
		"/lib/x86_64-linux-gnu/libc.so.6",
		"/etc/hosts",
		"/var/log/syslog",
		scratchDir10,
		filepath.Join(scratchDir10, "out.log"),
	} {
		if pathWithinCleanDirCached(unrelated, *pd, cache) {
			t.Fatalf("unrelated path %q unexpectedly matched %q", unrelated, pd.raw)
		}
	}
	if got := evalSymlinksCalls.Load() - before; got != 0 {
		// scratchDir10 shares parent with scratchDir so it may resolve once per unique path,
		// while /usr/bin/node, /lib/..., /etc/hosts, /var/log/syslog must not resolve at all.
		if got > 2 {
			t.Fatalf("unrelated paths invoked EvalSymlinks %d times, want <= 2 (only sibling-parent paths)", got)
		}
	}

	// Specifically verify completely unrelated prefixes make 0 EvalSymlinks calls.
	before = evalSymlinksCalls.Load()
	freshCache := newSymlinkResolveCache()
	for _, unrelated := range []string{
		"/",
		"/usr/bin/node",
		"/lib/x86_64-linux-gnu/libc.so.6",
		"/etc/hosts",
		"/var/log/syslog",
		"/opt/tool/bin/run",
	} {
		if pathWithinCleanDirCached(unrelated, *pd, freshCache) {
			t.Fatalf("unrelated path %q unexpectedly matched", unrelated)
		}
	}
	if got := evalSymlinksCalls.Load() - before; got != 0 {
		t.Fatalf("completely unrelated paths invoked EvalSymlinks %d times, want 0", got)
	}

	// 3. Symlinked ancestor path (contains basename "run-1"): matches and caches resolution.
	aliasedOut := filepath.Join(aliasBase, "lanes", "lane-1", "scratch", "run-1", "out.log")
	before = evalSymlinksCalls.Load()
	if !pathWithinCleanDirCached(aliasedOut, *pd, freshCache) {
		t.Fatalf("aliased path %q should match %q", aliasedOut, pd.raw)
	}
	if got := evalSymlinksCalls.Load() - before; got != 1 {
		t.Fatalf("first aliased path lookup invoked EvalSymlinks %d times, want 1", got)
	}
	// Repeat lookup hits cache with 0 EvalSymlinks calls.
	before = evalSymlinksCalls.Load()
	if !pathWithinCleanDirCached(aliasedOut, *pd, freshCache) {
		t.Fatalf("cached aliased path %q should still match", aliasedOut)
	}
	if got := evalSymlinksCalls.Load() - before; got != 0 {
		t.Fatalf("cached aliased path lookup invoked EvalSymlinks %d times, want 0", got)
	}

	// 4. Sibling symlink in same parent dir: matches via cached EvalSymlinks.
	siblingOut := filepath.Join(siblingLink, "out.log")
	before = evalSymlinksCalls.Load()
	if !pathWithinCleanDirCached(siblingOut, *pd, freshCache) {
		t.Fatalf("sibling symlink path %q should match %q", siblingOut, pd.raw)
	}
	if got := evalSymlinksCalls.Load() - before; got != 1 {
		t.Fatalf("first sibling symlink lookup invoked EvalSymlinks %d times, want 1", got)
	}

	// 5. PreparedDir created via symlink matches real path lexically with 0 EvalSymlinks calls.
	aliasPD := prepareDir(filepath.Join(aliasBase, "lanes", "lane-1", "scratch", "run-1"))
	before = evalSymlinksCalls.Load()
	if !pathWithinCleanDirCached(outFile, *aliasPD, freshCache) {
		t.Fatalf("real path %q should match symlink-prepared dir %+v", outFile, aliasPD)
	}
	if got := evalSymlinksCalls.Load() - before; got != 0 {
		t.Fatalf("real path vs symlink-prepared dir invoked EvalSymlinks %d times, want 0", got)
	}
}

func TestScanRunScratchProcessesAvoidsEvalSymlinksBurst(t *testing.T) {
	dir := t.TempDir()
	procRoot := filepath.Join(dir, "proc")
	laneRoot := filepath.Join(dir, "lanes")

	// 60 ended runs.
	endedRuns := make([]endedScratchRun, 0, 60)
	for i := 0; i < 60; i++ {
		runID := fmt.Sprintf("run-ended-%03d", i)
		scratch := filepath.Join(laneRoot, fmt.Sprintf("lane-%d", i%4), "scratch", runID)
		if err := os.MkdirAll(scratch, 0o755); err != nil {
			t.Fatal(err)
		}
		pd := prepareDir(scratch)
		endedRuns = append(endedRuns, endedScratchRun{
			runID:       runID,
			itemID:      fmt.Sprintf("item-%03d", i),
			laneID:      fmt.Sprintf("lane-%d", i%4),
			scratchDir:  scratch,
			scratchDirs: []preparedDir{*pd},
		})
	}

	// 40 unrelated processes with typical long path/flag cmdlines.
	for pid := 1000; pid < 1040; pid++ {
		writeFakeProcEntry(t, procRoot, pid, "S", uint64(pid), []string{
			"/usr/bin/node",
			"--max-old-space-size=4096",
			"--config=/etc/app/config.json",
			"/opt/app/dist/server.js",
			"-v",
			"--port=8080",
			"/var/lib/app/data.db",
		}, nil)
	}
	// First scan with only unrelated processes: 0 EvalSymlinks calls across 40 procs x 60 runs.
	before := evalSymlinksCalls.Load()
	matched := scanRunScratchProcesses(procRoot, 99999, uint32(os.Geteuid()), nil, nil, endedRuns)
	if calls := evalSymlinksCalls.Load() - before; calls != 0 {
		t.Fatalf("unrelated scan invoked EvalSymlinks %d times, want 0", calls)
	}
	if len(matched) != 0 {
		t.Fatalf("unrelated scan matched %+v, want empty", matched)
	}

	// Add 1 matching process for run-ended-042 (shares parent dir lane-2/scratch with 15 ended runs).
	targetScratch := endedRuns[42].scratchDir
	writeFakeProcEntry(t, procRoot, 2042, "S", 2042, []string{
		"/usr/bin/tail",
		"-f",
		"--pid=1",
		filepath.Join(targetScratch, "out.log"),
	}, nil)

	before = evalSymlinksCalls.Load()
	matched = scanRunScratchProcesses(procRoot, 99999, uint32(os.Geteuid()), nil, nil, endedRuns)
	calls := evalSymlinksCalls.Load() - before

	if len(matched) != 1 || len(matched["run-ended-042"]) != 1 || matched["run-ended-042"][0].PID != 2042 {
		t.Fatalf("unexpected match result: %+v", matched)
	}
	if calls > 1 {
		t.Fatalf("scanRunScratchProcesses invoked EvalSymlinks %d times, want <= 1 (cached per scan)", calls)
	}
}

func BenchmarkScanRunScratchProcesses(b *testing.B) {
	dir := b.TempDir()
	procRoot := filepath.Join(dir, "proc")
	laneRoot := filepath.Join(dir, "lanes")

	endedRuns := make([]endedScratchRun, 0, 100)
	for i := 0; i < 100; i++ {
		runID := fmt.Sprintf("run-ended-%03d", i)
		scratch := filepath.Join(laneRoot, fmt.Sprintf("lane-%d", i%4), "scratch", runID)
		if err := os.MkdirAll(scratch, 0o755); err != nil {
			b.Fatal(err)
		}
		pd := prepareDir(scratch)
		endedRuns = append(endedRuns, endedScratchRun{
			runID:       runID,
			itemID:      fmt.Sprintf("item-%03d", i),
			laneID:      fmt.Sprintf("lane-%d", i%4),
			scratchDir:  scratch,
			scratchDirs: []preparedDir{*pd},
		})
	}

	for pid := 1000; pid < 1050; pid++ {
		pdir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		if err := os.MkdirAll(pdir, 0o755); err != nil {
			b.Fatal(err)
		}
		stat := fmt.Sprintf("%d (node) S 1 0 0 0 0 0 0 0 0 0 10 5 0 0 0 0 0 0 %d\n", pid, pid)
		if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte(stat), 0o644); err != nil {
			b.Fatal(err)
		}
		cmd := "/usr/bin/node\x00--max-old-space-size=4096\x00--config=/etc/app/config.json\x00/opt/app/dist/server.js\x00-v\x00--port=8080\x00/var/lib/app/data.db\x00"
		if err := os.WriteFile(filepath.Join(pdir, "cmdline"), []byte(cmd), 0o644); err != nil {
			b.Fatal(err)
		}
	}

	uid := uint32(os.Geteuid())
	b.ResetTimer()
	before := evalSymlinksCalls.Load()
	for i := 0; i < b.N; i++ {
		_ = scanRunScratchProcesses(procRoot, 99999, uid, nil, nil, endedRuns)
	}
	b.StopTimer()
	b.ReportMetric(float64(evalSymlinksCalls.Load()-before)/float64(b.N), "evalsymlinks/op")
}
