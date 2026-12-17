package procguard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
)

type syntheticProcSpec struct {
	PID     int
	PPID    int
	State   string
	Start   string
	Env     map[string]string
	Cwd     string
	Exe     string
	Cmdline []string
	Comm    string
}

func writeSyntheticProc(t *testing.T, procRoot string, p syntheticProcSpec) {
	t.Helper()
	dir := filepath.Join(procRoot, strconv.Itoa(p.PID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := p.State
	if state == "" {
		state = "S"
	}
	start := p.Start
	if start == "" {
		start = "12345"
	}
	comm := p.Comm
	if comm == "" {
		comm = "worker"
	}
	// Fields after ") ": 0=state 1=ppid 2..18=zeros 19=starttime
	fields := make([]string, 20)
	fields[0] = state
	fields[1] = strconv.Itoa(p.PPID)
	for i := 2; i < 19; i++ {
		fields[i] = "0"
	}
	fields[19] = start
	statLine := fmt.Sprintf("%d (%s) %s\n", p.PID, comm, strings.Join(fields, " "))
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(statLine), 0o644); err != nil {
		t.Fatal(err)
	}
	var envBytes []byte
	for k, v := range p.Env {
		envBytes = append(envBytes, []byte(k+"="+v)...)
		envBytes = append(envBytes, 0)
	}
	if err := os.WriteFile(filepath.Join(dir, "environ"), envBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := p.Cwd
	if cwd == "" {
		cwd = "/tmp"
	}
	if err := os.Symlink(cwd, filepath.Join(dir, "cwd")); err != nil {
		t.Fatal(err)
	}
	exe := p.Exe
	if exe == "" {
		exe = "/usr/bin/sleep"
	}
	if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
		t.Fatal(err)
	}
	var cmdBytes []byte
	for _, arg := range p.Cmdline {
		cmdBytes = append(cmdBytes, []byte(arg)...)
		cmdBytes = append(cmdBytes, 0)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), cmdBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openTestProcStore(t *testing.T, path string) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS read_only_runs (run_id TEXT PRIMARY KEY, lane_id TEXT NOT NULL, settled INTEGER NOT NULL DEFAULT 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSurvivingRunProcessesPPID1RootLineageAndOwnedMatches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	laneRoot := filepath.Join(dir, "lanes")
	procRoot := filepath.Join(dir, "proc")
	if err := os.MkdirAll(procRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	s := openTestProcStore(t, storePath)
	resolvedStore, err := ProcessStoreIdentity(storePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	runTmp := filepath.Join(dir, "tmp", "tr-run-1")
	run10Tmp := filepath.Join(dir, "tmp", "tr-run-10")
	scratch1 := filepath.Join(laneRoot, "lane-1", "scratch", "run-1")
	scratch10 := filepath.Join(laneRoot, "lane-1", "scratch", "run-10")
	for _, d := range []string{runTmp, run10Tmp, scratch1, scratch10} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
			VALUES ('run-1', 'item-1', 'lane-1', 'fixture', 'exited', '2026-12-02T00:00:00Z', '2026-12-02T00:01:00Z', ?, 1)`,
			fmt.Sprintf(`[{"kind":"scratch","ref":%q}]`, scratch1)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id) VALUES ('lane-1', 'leased', 'run-1'), ('lane-2', 'leased', 'run-10')`); err != nil {
			return err
		}
		id := "run-1"
		_, err := tx.Append(event.Event{
			Kind:       run.AllocateKind,
			ObjectType: "run",
			ObjectID:   &id,
			At:         now,
			Payload:    []byte(fmt.Sprintf(`{"run_id":"run-1","lane_id":"lane-1","exec_id":"exec-1","run_tmpdir":%q}`, runTmp)),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. PPID 1 survivor with TILLR_LOOP_STORE & TILLR_RUN_ID overwritten, matching TILLR_ROOT_*.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2001, PPID: 1, Cwd: "/tmp", Cmdline: []string{"drain.test", "-test.run=X"},
		Env: map[string]string{
			"TILLR_RUN_ID":          "inner-run",
			"TILLR_LOOP_STORE":      "/nonexistent/override.db",
			"TILLR_ROOT_RUN_ID":     "run-1",
			"TILLR_ROOT_LOOP_STORE": resolvedStore,
		},
	})
	// 2. Exec-id marker without a matching store: not owned proof, must NOT match.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2002, PPID: 1, Cwd: "/tmp", Cmdline: []string{"helper", "--exec"},
		Env: map[string]string{
			"TILLR_ROOT_RUN_EXEC_ID": "exec-1",
		},
	})
	// 3. Env-scrubbed PPID 1 survivor with cwd in /tmp/tr-run-1 (deleted).
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2003, PPID: 1, Cwd: runTmp + " (deleted)", Cmdline: []string{"sleep", "60"},
	})
	// 4. Env-scrubbed PPID 1 survivor with exe in scratch1 (deleted) and cwd=/tmp: exe alone, must NOT match.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2004, PPID: 1, Cwd: "/tmp", Exe: filepath.Join(scratch1, "bin.test") + " (deleted)", Cmdline: []string{"bin.test"},
	})
	// 5. Env-scrubbed PPID 1 survivor with cmdline naming runTmp: argv alone, must NOT match.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2005, PPID: 1, Cwd: "/tmp", Cmdline: []string{"sh", "-c", "cd " + runTmp + " && sleep 60"},
	})
	// 6. Non-collision: run-10 env-scrubbed process must NOT match run-1.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2006, PPID: 1, Cwd: run10Tmp, Cmdline: []string{"sleep", "60"},
	})
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2007, PPID: 1, Cwd: scratch10, Cmdline: []string{filepath.Join(scratch10, "bin.test")},
	})
	// 7. Live run exclusion: process carrying live TILLR_RUN_ID=run-10 even if cwd=runTmp.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2008, PPID: 1, Cwd: runTmp, Cmdline: []string{"live-worker"},
		Env: map[string]string{"TILLR_RUN_ID": "run-10", "TILLR_LOOP_STORE": resolvedStore},
	})
	// 8. Zombie (state Z) must be ignored.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 2009, PPID: 1, State: "Z", Cwd: runTmp, Cmdline: []string{"zombie"},
	})

	procs, err := SurvivingRunProcessesWithOptions(storePath, "run-1", SurvivingOptions{
		LaneRoot: laneRoot,
		ProcRoot: procRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 2 {
		t.Fatalf("got %d surviving procs, want 2 (2001, 2003): %+v", len(procs), procs)
	}
	for i, wantPID := range []int{2001, 2003} {
		p := procs[i]
		if p.PID != wantPID || p.PPID != 1 {
			t.Fatalf("procs[%d] = %+v, want PID=%d PPID=1", i, p, wantPID)
		}
		if !strings.Contains(p.String(), "ppid=1") {
			t.Fatalf("procs[%d].String() = %q, want ppid=1", i, p.String())
		}
	}

	res := RetainSurvivingProcesses("item-1", "lane-1", "run-1", procs, nil, func(detail string) error {
		for _, want := range []string{"ppid=1", "kill 2001 2003"} {
			if !strings.Contains(detail, want) {
				t.Fatalf("detail %q missing %q", detail, want)
			}
		}
		return nil
	}, func(error) bool { return false })
	if res.Fault {
		t.Fatal("unexpected Fault=true")
	}
}

func TestSurvivingRunProcessesRealSubprocessOutsideLane(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	if err := os.WriteFile(storePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	resolvedStore, err := ProcessStoreIdentity(storePath)
	if err != nil {
		t.Fatal(err)
	}

	// Double-fork an orphan process whose immediate parent exits immediately.
	cmd := exec.Command("sh", "-c", "sleep 60 </dev/null >/dev/null 2>&1 & echo $!")
	cmd.Dir = "/tmp"
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"TILLR_RUN_ID=inner-override",
		"TILLR_LOOP_STORE=/nonexistent/override.db",
		"TILLR_ROOT_RUN_ID=run-real-ppid1",
		"TILLR_ROOT_LOOP_STORE=" + resolvedStore,
	}
	// The launcher leads its own group; the orphan inherits it and the launcher's env is rebuilt,
	// so proctest cannot prove it is the test's. The group is what the test owns.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pidOut, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidOut)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", string(pidOut), err)
	}
	t.Cleanup(func() { _ = procgroup.Kill(cmd.Process.Pid) })

	procs, err := SurvivingRunProcesses(storePath, "run-real-ppid1")
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 1 || procs[0].PID != pid {
		t.Fatalf("got %+v, want single PID %d", procs, pid)
	}
}

func TestScanRunSurvivorsExcludesSelfChildSubprocessesWithoutRunMarkers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	procRoot := filepath.Join(dir, "proc")
	laneDir := filepath.Join(dir, "lanes", "item-restart-mid")
	worktreeDir := filepath.Join(laneDir, "worktree")
	runTmp := filepath.Join(dir, "tmp", "tr-run-1")
	for _, d := range []string{procRoot, worktreeDir, runTmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	storePath := filepath.Join(dir, "state.db")

	const selfPID = 5000
	// Self and parent shell.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{PID: 100, PPID: 1, Cwd: "/tmp", Cmdline: []string{"bash"}})
	writeSyntheticProc(t, procRoot, syntheticProcSpec{PID: selfPID, PPID: 100, Cwd: "/tmp", Cmdline: []string{"tillr-drain"}})

	// 1. Direct child of selfPID without run env markers (e.g. observeRunCommitted git shim).
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 5001, PPID: selfPID, Cwd: "/tmp",
		Cmdline: []string{"/bin/sh", "/tmp/shims/bin/git", "-C", worktreeDir, "show", "-s", "--format=%ct", "HEAD"},
	})
	// 2. Grandchild of selfPID without run env markers (sh shim -> git).
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 5002, PPID: 5001, Cwd: "/tmp",
		Cmdline: []string{"git", "-C", worktreeDir, "show", "-s", "--format=%ct", "HEAD"},
	})
	// 3. Direct child of selfPID carrying outer-store markers (!= storePath), including exec IDs.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 5003, PPID: selfPID, Cwd: "/tmp",
		Cmdline: []string{"git", "-C", worktreeDir, "rev-parse", "--verify", "HEAD"},
		Env: map[string]string{
			"TILLR_RUN_ID":           "outer-run",
			"TILLR_RUN_EXEC_ID":      "outer-exec",
			"TILLR_LOOP_STORE":       filepath.Join(dir, "outer"),
			"TILLR_ROOT_RUN_ID":      "outer-run",
			"TILLR_ROOT_RUN_EXEC_ID": "outer-exec",
			"TILLR_ROOT_LOOP_STORE":  filepath.Join(dir, "outer.db"),
		},
	})
	// 4. Grandchild of selfPID whose parent IS a marked run process for storePath,
	// with env scrubbed on the grandchild: MUST still be detected.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 5004, PPID: selfPID, Cwd: "/tmp", Cmdline: []string{"tillr-run"},
		Env: map[string]string{
			"TILLR_RUN_ID":     "run-1",
			"TILLR_LOOP_STORE": storePath,
		},
	})
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 5005, PPID: 5004, Cwd: "/tmp",
		Cmdline: []string{"sleep", "60", runTmp},
	})
	// 5. Orphaned env-scrubbed process (ppid == 1) matching worktreeDir: MUST still be detected.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 5006, PPID: 1, Cwd: "/tmp",
		Cmdline: []string{"worker", worktreeDir},
	})

	matches, err := ScanRunSurvivors(SurvivorMatchInput{
		ProcRoot:  procRoot,
		SelfPID:   selfPID,
		UID:       uint32(os.Geteuid()),
		StorePath: storePath,
		Runs: []RunSurvivorSpec{{
			RunID:      "run-1",
			LaneID:     "item-restart-mid",
			RunTmpDirs: []string{runTmp},
			LaneDir:    laneDir,
		}},
		UnleasedLanes: map[string]string{"item-restart-mid": laneDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 3 {
		t.Fatalf("got %d matches, want 3 (5004, 5005, 5006): %+v", len(matches), matches)
	}
	for i, wantPID := range []int{5004, 5005, 5006} {
		if matches[i].Process.PID != wantPID {
			t.Fatalf("matches[%d].Process.PID = %d, want %d (all=%+v)", i, matches[i].Process.PID, wantPID, matches)
		}
	}
}

func TestSurvivingRunProcessesRealSelfChildGitSubprocessExcluded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	laneRoot := filepath.Join(dir, "lanes")
	worktreeDir := filepath.Join(laneRoot, "item-restart-mid", "worktree")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := openTestProcStore(t, storePath)
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
			VALUES ('run-1', 'item-restart-mid', 'item-restart-mid', 'pi', 'exited', '2026-12-02T00:00:00Z', '2026-12-02T00:01:00Z', '[]', 1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id) VALUES ('item-restart-mid', 'idle', NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate tillr-drain's own child sh/git subprocess referencing worktreeDir without run markers.
	cmd := exec.Command("sh", "-c", "sleep 60", "_", worktreeDir)
	cmd.Dir = "/tmp"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	procs, err := SurvivingRunProcessesWithOptions(storePath, "run-1", SurvivingOptions{
		LaneRoot: laneRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 0 {
		t.Fatalf("got %+v, want 0 (own child subprocess without run markers must be excluded)", procs)
	}
}

func TestProcEnvMarkersHasRunMarkerScopesExecIDsToStorePath(t *testing.T) {
	t.Parallel()
	const storePath = "/tmp/test-store/state.db"
	const otherStore = "/tmp/outer-store/state.db"

	cases := []struct {
		name      string
		markers   procEnvMarkers
		storePath string
		want      bool
	}{
		{
			name:      "empty markers",
			markers:   procEnvMarkers{},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "execID without store when storePath set",
			markers:   procEnvMarkers{execID: "exec-1"},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "execID with outer store",
			markers:   procEnvMarkers{execID: "exec-1", store: otherStore},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "execID with matching rootStore only",
			markers:   procEnvMarkers{execID: "exec-1", rootStore: storePath},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "execID with matching store",
			markers:   procEnvMarkers{execID: "exec-1", store: storePath},
			storePath: storePath,
			want:      true,
		},
		{
			name:      "rootExecID without rootStore when storePath set",
			markers:   procEnvMarkers{rootExecID: "exec-1"},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "rootExecID with outer rootStore",
			markers:   procEnvMarkers{rootExecID: "exec-1", rootStore: otherStore},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "rootExecID with matching store only",
			markers:   procEnvMarkers{rootExecID: "exec-1", store: storePath},
			storePath: storePath,
			want:      false,
		},
		{
			name:      "rootExecID with matching rootStore",
			markers:   procEnvMarkers{rootExecID: "exec-1", rootStore: storePath},
			storePath: storePath,
			want:      true,
		},
		{
			name:      "execID when storePath empty",
			markers:   procEnvMarkers{execID: "exec-1", store: otherStore},
			storePath: "",
			want:      true,
		},
		{
			name:      "rootExecID when storePath empty",
			markers:   procEnvMarkers{rootExecID: "exec-1", rootStore: otherStore},
			storePath: "",
			want:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.markers.hasRunMarker(tc.storePath); got != tc.want {
				t.Fatalf("hasRunMarker(%q) = %v, want %v (markers=%+v)", tc.storePath, got, tc.want, tc.markers)
			}
		})
	}
}

func TestSurvivingRunProcessesIgnoresOperatorCmdlineMentionsOfRunID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	const runID = "run-cmdline-only-1"
	scratch := filepath.Join(dir, "lanes", "lane-1", "scratch", runID)
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	s := openTestProcStore(t, storePath)
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
			VALUES (?, 'item-1', 'lane-1', 'fixture', 'exited', '2026-12-02T00:00:00Z', '2026-12-02T00:01:00Z', ?, 1)`,
			runID, fmt.Sprintf(`[{"kind":"scratch","ref":%q}]`, scratch))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resolvedStore, err := ProcessStoreIdentity(storePath)
	if err != nil {
		t.Fatal(err)
	}
	procRoot := filepath.Join(dir, "proc")
	if err := os.MkdirAll(procRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// Unrelated operator inspection (rg/bash/ps) whose argv names the run ID, with no
	// TILLR_RUN_ID marker in its environment: must NOT be reported as a live run process.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 7001, PPID: 1, Cwd: "/tmp", Comm: "rg",
		Cmdline: []string{"rg", runID, scratch},
	})
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 7002, PPID: 1, Cwd: "/tmp", Comm: "bash",
		Cmdline: []string{"bash", "-c", "ls " + scratch},
	})
	// A real run child carrying TILLR_RUN_ID and the store marker: must be detected.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 7003, PPID: 1, Cwd: "/tmp", Comm: "worker",
		Cmdline: []string{"worker"},
		Env: map[string]string{
			"TILLR_RUN_ID":     runID,
			"TILLR_LOOP_STORE": resolvedStore,
		},
	})

	procs, err := SurvivingRunProcessesWithOptions(storePath, runID, SurvivingOptions{LaneRoot: filepath.Join(dir, "lanes"), ProcRoot: procRoot})
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 1 || procs[0].PID != 7003 {
		t.Fatalf("got %+v, want only PID 7003 (cmdline-only mentions 7001/7002 must be ignored)", procs)
	}
}
