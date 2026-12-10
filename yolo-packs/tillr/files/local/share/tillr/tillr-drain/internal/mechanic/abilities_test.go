package mechanic

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T, dir string) string {
	t.Helper()
	storePath := filepath.Join(dir, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	return storePath
}

func readMechanicActionPayloads(t *testing.T, storePath string) []map[string]any {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []map[string]any
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq ASC`, ActionKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMechanicActionRecordAndCount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := openTestStore(t, dir)
	ctx := context.Background()

	if err := RecordAction(ctx, storePath, ActionPayload{
		MechanicRunID: "run-m1",
		ItemID:        "item-1",
		Ability:       AbilityRunSuite,
		Outcome:       OutcomeOK,
		UsageInRun:    -1,
		LimitInRun:    SuiteRunLimitPerRun,
	}); err != nil {
		t.Fatalf("RecordAction ok: %v", err)
	}
	if err := RecordAction(ctx, storePath, ActionPayload{
		MechanicRunID: "run-m1",
		ItemID:        "item-1",
		Ability:       AbilityRunSuite,
		Outcome:       OutcomeRefused,
		UsageInRun:    -1,
		LimitInRun:    SuiteRunLimitPerRun,
		Reason:        "cap reached",
	}); err != nil {
		t.Fatalf("RecordAction refused: %v", err)
	}

	got := readMechanicActionPayloads(t, storePath)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	for i, wantOutcome := range []string{OutcomeOK, OutcomeRefused} {
		if got[i]["outcome"] != wantOutcome {
			t.Fatalf("event %d outcome = %v, want %s", i, got[i]["outcome"], wantOutcome)
		}
		for _, k := range []string{"mechanic_run_id", "item_id", "ability", "usage_in_run", "limit_in_run"} {
			if _, ok := got[i][k]; !ok {
				t.Fatalf("event %d missing key %q: %+v", i, k, got[i])
			}
		}
	}
	if got[0]["usage_in_run"] != float64(1) || got[1]["usage_in_run"] != float64(1) {
		t.Fatalf("unexpected usage_in_run values: %v, %v", got[0]["usage_in_run"], got[1]["usage_in_run"])
	}
}

func TestInspectLogsPagedAndScoped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := openTestStore(t, dir)
	laneRoot := filepath.Join(dir, ".tillr", "lanes")

	files := map[string]string{
		filepath.Join(laneRoot, "item-a", "scratch", "run-123", "run.log"): "hello-world-log-content",
		filepath.Join(laneRoot, ".rolling", "logs", "roll.log"):            "rolling-proof-log",
		filepath.Join(dir, ".tillr", "loop", "run-123", "stdout.log"):      "loop-run-123-out",
		filepath.Join(dir, ".tillr", "heavy", "go-test-tillr-drain.log"):   "heavy-check-failure",
		filepath.Join(dir, "secret.txt"):                                   "outside-allowed-roots",
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()

	// Paged read via --proof --check
	res, err := InspectLogs(ctx, LogsOptions{
		StorePath:      storePath,
		RootDir:        dir,
		LaneRoot:       laneRoot,
		Proof:          true,
		CheckID:        "go-test-tillr-drain",
		AfterByte:      6,
		MaxBytes:       5,
		MaxBytesSet:    true,
		MechanicRunID:  "run-mech-1",
		MechanicItemID: "item-a",
	})
	if err != nil {
		t.Fatalf("InspectLogs proof+check: %v", err)
	}
	if res.Content != "check" || res.AfterByte != 6 || res.NextByte != 11 || res.BytesRead != 5 || res.EOF {
		t.Fatalf("unexpected paged result: %+v", res)
	}

	// Scoped by --run and --item lists matching files across lane-scratch and loop-run
	resRun, err := InspectLogs(ctx, LogsOptions{
		StorePath:      storePath,
		RootDir:        dir,
		LaneRoot:       laneRoot,
		RunID:          "run-123",
		ItemID:         "item-a",
		MechanicRunID:  "run-mech-1",
		MechanicItemID: "item-a",
	})
	if err != nil {
		t.Fatalf("InspectLogs run+item: %v", err)
	}
	if len(resRun.Files) != 2 {
		t.Fatalf("expected 2 matching files for run-123, got %+v", resRun.Files)
	}
	resFile, err := InspectLogs(ctx, LogsOptions{
		StorePath:      storePath,
		RootDir:        dir,
		LaneRoot:       laneRoot,
		File:           resRun.Files[0].Path,
		MechanicRunID:  "run-mech-1",
		MechanicItemID: "item-a",
	})
	if err != nil {
		t.Fatalf("InspectLogs explicit file: %v", err)
	}
	if resFile.Content != "hello-world-log-content" {
		t.Fatalf("unexpected file content: %+v", resFile)
	}

	// Refuse --max-bytes > 262144
	if _, err := InspectLogs(ctx, LogsOptions{
		StorePath:      storePath,
		RootDir:        dir,
		LaneRoot:       laneRoot,
		MaxBytes:       MaxLogReadBytes + 1,
		MaxBytesSet:    true,
		MechanicRunID:  "run-mech-1",
		MechanicItemID: "item-a",
	}); err == nil {
		t.Fatal("expected refusal for max-bytes > 262144")
	}

	// Refuse path outside allowed roots
	if _, err := InspectLogs(ctx, LogsOptions{
		StorePath:      storePath,
		RootDir:        dir,
		LaneRoot:       laneRoot,
		File:           filepath.Join(dir, "secret.txt"),
		MechanicRunID:  "run-mech-1",
		MechanicItemID: "item-a",
	}); err == nil {
		t.Fatal("expected refusal for file outside allowed roots")
	}

	actions := readMechanicActionPayloads(t, storePath)
	if len(actions) != 5 {
		t.Fatalf("expected 5 recorded actions (3 ok, 2 refused), got %d", len(actions))
	}
	if actions[3]["outcome"] != OutcomeRefused || actions[4]["outcome"] != OutcomeRefused {
		t.Fatalf("expected refused outcomes on actions 3 and 4, got %+v", actions)
	}
}

func initGitRepoForSuiteTest(t *testing.T, dir string) string {
	t.Helper()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	run("init")
	run("config", "user.name", "Test User")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
	return run("rev-parse", "HEAD")
}

func TestRunSuiteCapPriorityAndCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := openTestStore(t, dir)
	laneRoot := filepath.Join(dir, ".tillr", "lanes")
	initGitRepoForSuiteTest(t, dir)

	checkCleanNode := func(itemID string) {
		nodesDir := filepath.Join(laneRoot, itemID, "nodes")
		entries, err := os.ReadDir(nodesDir)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("readdir %s: %v", nodesDir, err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "suite-") {
				t.Fatalf("leftover suite dir %s in %s", e.Name(), nodesDir)
			}
		}
	}

	// 1. Pass on fixer-main-* -> ProcessClassRepair, GOMAXPROCS=1, worktree exists during run and cleaned up after
	var seenClass procguard.ProcessClass
	var seenGOMAXPROCS string
	var seenWorktreeExists bool
	res1, err := RunSuite(context.Background(), SuiteOptions{
		StorePath:     storePath,
		RootDir:       dir,
		LaneRoot:      laneRoot,
		ItemID:        "fixer-main-abc",
		MechanicRunID: "run-mech-suite",
		Module:        "tools/tillr-drain",
		Runner: func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error {
			seenClass = class
			for _, e := range cmd.Env {
				if strings.HasPrefix(e, "GOMAXPROCS=") {
					seenGOMAXPROCS = strings.TrimPrefix(e, "GOMAXPROCS=")
				}
			}
			_, statErr := os.Stat(cmd.Dir)
			seenWorktreeExists = statErr == nil
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunSuite 1: %v", err)
	}
	if seenClass != procguard.ProcessClassRepair {
		t.Fatalf("fixer-main class = %q, want repair", seenClass)
	}
	if seenGOMAXPROCS != "1" {
		t.Fatalf("GOMAXPROCS = %q, want 1", seenGOMAXPROCS)
	}
	if !seenWorktreeExists {
		t.Fatal("suite worktree did not exist during execution")
	}
	if res1.UsageInRun != 1 || res1.LimitInRun != 3 || res1.Result != "pass" {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	checkCleanNode("fixer-main-abc")

	// 2. Fail on ordinary item -> ProcessClassWorker, cleaned up after
	_, err = RunSuite(context.Background(), SuiteOptions{
		StorePath:     storePath,
		RootDir:       dir,
		LaneRoot:      laneRoot,
		ItemID:        "item-ordinary",
		MechanicRunID: "run-mech-suite",
		Module:        "tools/tillr-drain",
		Runner: func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error {
			seenClass = class
			return errors.New("test failed")
		},
	})
	if err == nil {
		t.Fatal("expected error on failing suite")
	}
	if seenClass != procguard.ProcessClassWorker {
		t.Fatalf("ordinary item class = %q, want worker", seenClass)
	}
	checkCleanNode("item-ordinary")

	// 3. Cancellation -> cleaned up after
	cctx, cancel := context.WithCancel(context.Background())
	_, err = RunSuite(cctx, SuiteOptions{
		StorePath:     storePath,
		RootDir:       dir,
		LaneRoot:      laneRoot,
		ItemID:        "fixer-main-abc",
		MechanicRunID: "run-mech-suite",
		Module:        "tools/tillr-drain",
		Runner: func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error {
			cancel()
			return context.Canceled
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	checkCleanNode("fixer-main-abc")

	// 4. Fourth invocation in same mechanic run -> refused by cap=3
	_, err = RunSuite(context.Background(), SuiteOptions{
		StorePath:     storePath,
		RootDir:       dir,
		LaneRoot:      laneRoot,
		ItemID:        "fixer-main-abc",
		MechanicRunID: "run-mech-suite",
		Module:        "tools/tillr-drain",
		Runner: func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error {
			t.Fatal("runner should not be called when cap is exceeded")
			return nil
		},
	})
	if err == nil {
		t.Fatal("expected 4th invocation to be refused")
	}

	actions := readMechanicActionPayloads(t, storePath)
	if len(actions) != 4 {
		t.Fatalf("got %d actions, want 4", len(actions))
	}
	if actions[3]["outcome"] != OutcomeRefused {
		t.Fatalf("4th action outcome = %v, want refused", actions[3]["outcome"])
	}
}

func TestRunSuiteStripsWorkerEnvAndSkipsDirGateBin(t *testing.T) {
	dir := t.TempDir()
	storePath := openTestStore(t, dir)
	laneRoot := filepath.Join(dir, ".tillr", "lanes")
	initGitRepoForSuiteTest(t, dir)

	// Create a directory at $TILLR_INSTALL_ROOT/tillr-gate (matching source checkout tools/tillr-gate)
	installRoot := filepath.Join(dir, "tools")
	if err := os.MkdirAll(filepath.Join(installRoot, "tillr-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Create a lane-shims bin dir and a real bin dir with an executable tillr-gate
	shimBin := filepath.Join(dir, "scratch", "shims", "bin")
	if err := os.MkdirAll(shimBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shimBin, "tillr-gate"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	realBin := filepath.Join(dir, "real-bin")
	if err := os.MkdirAll(realBin, 0o755); err != nil {
		t.Fatal(err)
	}
	realGate := filepath.Join(realBin, "tillr-gate")
	if err := os.WriteFile(realGate, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TILLR_RUN_ID", "run-mech-env")
	t.Setenv("TILLR_RUN_EXEC_ID", "exec-mech-env")
	t.Setenv("TILLR_INSTALL_ROOT", installRoot)
	t.Setenv("PATH", shimBin+string(os.PathListSeparator)+realBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var seenCmdPath string
	var seenEnv []string
	_, err := RunSuite(context.Background(), SuiteOptions{
		StorePath: storePath,
		RootDir:   dir,
		LaneRoot:  laneRoot,
		ItemID:    "item-env-test",
		Module:    "tools/tillr-item",
		Runner: func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error {
			seenCmdPath = cmd.Path
			seenEnv = append([]string(nil), cmd.Env...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}

	info, statErr := os.Stat(seenCmdPath)
	if statErr != nil || info.IsDir() {
		t.Fatalf("gateBin %q must be a non-directory executable (stat=%v, err=%v)", seenCmdPath, info, statErr)
	}
	if seenCmdPath == filepath.Join(shimBin, "tillr-gate") {
		t.Fatalf("gateBin resolved to shim %q instead of real binary", seenCmdPath)
	}

	for _, e := range seenEnv {
		if strings.HasPrefix(e, "TILLR_RUN_ID=") {
			t.Fatalf("TILLR_RUN_ID must be unset in suite subprocess env, got %q", e)
		}
		if strings.HasPrefix(e, "TILLR_RUN_EXEC_ID=") {
			t.Fatalf("TILLR_RUN_EXEC_ID must be unset in suite subprocess env, got %q", e)
		}
		if strings.HasPrefix(e, "PATH=") && strings.Contains(e, shimBin) {
			t.Fatalf("shim dir %q must be stripped from PATH, got %q", shimBin, e)
		}
	}
}

func TestRunSuiteWarmDetachedPoolReuse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := openTestStore(t, dir)
	laneRoot := filepath.Join(dir, ".tillr", "lanes")
	initGitRepoForSuiteTest(t, dir)

	tier1 := t.TempDir()
	pool := detachedpool.New(detachedpool.Config{
		RepoRoot: dir,
		LaneRoot: laneRoot,
		Getenv: func(key string) string {
			switch key {
			case detachedpool.EphemeralDirEnv:
				return tier1
			case detachedpool.Tier1MinFreeBytesEnv:
				return "1"
			case detachedpool.Tier1MinFreePctEnv:
				return "0"
			default:
				return ""
			}
		},
	})
	t.Cleanup(pool.Close)

	var seenDirs []string
	for i := 0; i < 2; i++ {
		_, err := RunSuite(context.Background(), SuiteOptions{
			StorePath:     storePath,
			RootDir:       dir,
			LaneRoot:      laneRoot,
			ItemID:        "item-pool-reuse",
			MechanicRunID: "run-mech-pool-reuse",
			Module:        "tools/tillr-drain",
			DetachedPool:  pool,
			Runner: func(ctx context.Context, cmd *exec.Cmd, class procguard.ProcessClass) error {
				seenDirs = append(seenDirs, cmd.Dir)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunSuite %d: %v", i+1, err)
		}
	}
	if len(seenDirs) != 2 || seenDirs[0] != seenDirs[1] {
		t.Fatalf("expected warm slot reuse across RunSuite calls, got dirs %v", seenDirs)
	}
	if pool.CreatedCount() != 1 {
		t.Fatalf("pool.CreatedCount() = %d, want 1", pool.CreatedCount())
	}
	if _, err := os.Stat(filepath.Join(laneRoot, "item-pool-reuse", "nodes")); !os.IsNotExist(err) {
		t.Fatalf("expected no btrfs nodes/ dir created under laneRoot, stat err=%v", err)
	}
}
