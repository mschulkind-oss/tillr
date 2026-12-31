package procguard

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	_ = event.Register(DispatchStartedKind, drainmodel.Utility)
}

func seedWorkerStart(t *testing.T, tx *store.Tx, laneID, itemID, runID string, owner *LoopOwner) {
	t.Helper()
	payload := map[string]any{
		"decision": map[string]any{
			"item_id": itemID,
			"lane_id": laneID,
			"run_request": map[string]any{
				"run_id":  runID,
				"item_id": itemID,
				"lane_id": laneID,
				"backend": "fixture",
			},
		},
	}
	if owner != nil {
		payload["loop_owner"] = owner
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Append(event.Event{
		Kind:       DispatchStartedKind,
		ObjectType: "run",
		ObjectID:   &runID,
		Payload:    raw,
		At:         time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, 'leased', ?, NULL)`, laneID, runID); err != nil {
		t.Fatal(err)
	}
}

// waitForExec blocks until pid has exec'd program, so its environment marker is
// visible in /proc. Before exec the child still shows the parent's argv.
func waitForExec(t *testing.T, pid int, program string) {
	t.Helper()
	const hangGuard = 5 * time.Minute
	deadline := time.Now().Add(hangGuard)
	for {
		raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err == nil {
			argv0, _, _ := strings.Cut(string(raw), "\x00")
			if filepath.Base(argv0) == program {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d did not exec %s within %s", pid, program, hangGuard)
		}
		runtime.Gosched()
	}
}

func startMarkedProcess(t *testing.T, storePath, runID string) *exec.Cmd {
	t.Helper()
	identity, err := ProcessStoreIdentity(storePath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.Env = append(WithoutProcessEnv(os.Environ(), "TILLR_RUN_ID", "TILLR_LOOP_STORE"),
		"TILLR_RUN_ID="+runID,
		"TILLR_LOOP_STORE="+identity,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting marked process: %v", err)
	}
	waitForExec(t, cmd.Process.Pid, "sleep")
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	return cmd
}

func TestLiveRunWorkerPIDsMissingProcRootIsEmpty(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	if err := os.WriteFile(storePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := liveRunWorkerPIDsAt(storePath, filepath.Join(dir, "missing-proc"))
	if err != nil {
		t.Fatalf("missing proc root: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("missing proc root returned %#v, want empty map", got)
	}
}

func TestWorkersReportsDeadFixtureRunAndLiveProcessWithoutALoop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	loopDir := filepath.Join(dir, "loop")
	ctx := context.Background()

	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	here, err := CurrentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	deadOwner := *here
	deadOwner.PID = 999999999
	deadOwner.Start = "0"

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		seedWorkerStart(t, tx, "lane-1", "item-dead", "run-dead", &deadOwner)
		seedWorkerStart(t, tx, "lane-2", "item-live", "run-live", &deadOwner)
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-3', 'idle', NULL, NULL)`); err != nil {
			return err
		}
		// run-dead records a positive worker PID that is no longer live; run-live has no
		// recorded PID yet, as before tillr-run spawns its worker.
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
			('run-dead', 'item-dead', 'lane-1', 'fixture', 'running', 1, 0, 999999999, NULL),
			('run-live', 'item-live', 'lane-2', 'fixture', 'running', 1, 0, NULL, NULL)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	child := startMarkedProcess(t, storePath, "run-live")

	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	var got []Worker
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, loopDir)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 {
		t.Fatalf("Workers = %+v, want 2 rows", got)
	}
	if got[0] != (Worker{Lane: "lane-1", Item: "item-dead", Run: "run-dead", PID: 0, Alive: false, Staging: false}) {
		t.Errorf("got[0] = %+v, want lane-1 dead (recorded PID not live)", got[0])
	}
	if got[1] != (Worker{Lane: "lane-2", Item: "item-live", Run: "run-live", PID: child.Process.Pid, Alive: true}) {
		t.Errorf("got[1] = %+v, want lane-2 live with pid %d", got[1], child.Process.Pid)
	}

	// Once the process exits, Workers immediately reports it as gone without any loop.
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()

	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, loopDir)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	// With no recorded PID and no live process, run-live is still pre-spawn: staging, not dead.
	if len(got) != 2 || got[1].Alive || got[1].PID != 0 || !got[1].Staging {
		t.Fatalf("after process exit, Workers = %+v, want lane-2 unspawned (staging) with pid 0", got)
	}
}

func TestWorkersForeignDomainSessionRelaunch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	loopDir := filepath.Join(dir, "loop")
	ctx := context.Background()

	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	here, err := CurrentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	boot, _, _ := strings.Cut(here.Domain, ":")
	otherNS := *here
	otherNS.Domain = boot + ":pid:[999999999]"
	otherNS.PID = 4242

	rebooted := *here
	rebooted.Domain = "other-boot:pid:[1]"
	rebooted.PID = 4243

	// Dead foreign run: stream file exists with no writer (as after a session relaunch).
	deadStream := filepath.Join(loopDir, "run-relaunch-dead", "run.stderr")
	if err := os.MkdirAll(filepath.Dir(deadStream), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deadStream, []byte("interrupted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Live foreign run: stream file is held open for writing.
	liveStream := filepath.Join(loopDir, "run-relaunch-live", "run.stderr")
	if err := os.MkdirAll(filepath.Dir(liveStream), 0o755); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(liveStream, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		seedWorkerStart(t, tx, "lane-1", "item-relaunch-dead", "run-relaunch-dead", &otherNS)
		seedWorkerStart(t, tx, "lane-2", "item-relaunch-live", "run-relaunch-live", &otherNS)
		seedWorkerStart(t, tx, "lane-3", "item-rebooted", "run-rebooted", &rebooted)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	var got []Worker
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, loopDir)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("Workers = %+v, want 3 rows", got)
	}
	// No runner PID is recorded for these fixture runs, so they are unspawned (staging), not dead.
	if got[0] != (Worker{Lane: "lane-1", Item: "item-relaunch-dead", Run: "run-relaunch-dead", PID: 0, Alive: false, Staging: true}) {
		t.Errorf("got[0] = %+v, want dead relaunched run", got[0])
	}
	if got[1] != (Worker{Lane: "lane-2", Item: "item-relaunch-live", Run: "run-relaunch-live", PID: 0, Alive: true}) {
		t.Errorf("got[1] = %+v, want live foreign run", got[1])
	}
	if got[2] != (Worker{Lane: "lane-3", Item: "item-rebooted", Run: "run-rebooted", PID: 0, Alive: false, Staging: true}) {
		t.Errorf("got[2] = %+v, want dead rebooted run", got[2])
	}
}

func TestWorkersKeepsJudgeWorkersAndHidesReadOnlyGroupCoordinator(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	ctx := context.Background()
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES
			('lane-coordinator', 'leased', 'group-judge', NULL),
			('lane-live-judge', 'leased', 'real-live-judge', NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES
			('member-a', 'group-judge', 'item-a', 'lane-a', 0),
			('member-b', 'group-judge', 'item-b', 'lane-b', 0)`); err != nil {
			return err
		}
		seedWorkerStart(t, tx, "lane-dead-judge", "item-dead", "real-dead-judge", nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	live := startMarkedProcess(t, storePath, "real-live-judge")
	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var got []Worker
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, filepath.Join(dir, "loop"))
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	byRun := map[string]Worker{}
	for _, w := range got {
		byRun[w.Run] = w
	}
	if _, ok := byRun["group-judge"]; ok {
		t.Fatalf("read-only group coordinator leaked into Workers: %+v", got)
	}
	if _, ok := byRun["member-a"]; !ok {
		t.Fatalf("unsettled read-only member missing: %+v", got)
	}
	if dead, ok := byRun["real-dead-judge"]; !ok || dead.Alive {
		t.Fatalf("real dead -judge worker hidden or alive: %+v", got)
	}
	if worker, ok := byRun["real-live-judge"]; !ok || !worker.Alive || worker.PID != live.Process.Pid {
		t.Fatalf("real live -judge worker hidden or dead: %+v", got)
	}
}

func TestWorkersIncludesUnsettledReadOnlyRunsAndEmptyStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	ctx := context.Background()

	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	var got []Worker
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, filepath.Join(dir, "loop"))
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("empty store Workers = %#v, want empty non-nil slice", got)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'leased', 'run-ro-1', NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES
			('run-ro-1', 'grp-1', 'item-a', 'lane-1', 0),
			('run-ro-2', 'grp-1', 'item-b', 'lane-1', 0),
			('run-ro-done', 'grp-1', 'item-c', 'lane-1', 1)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, filepath.Join(dir, "loop"))
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("Workers = %+v, want 2 unsettled read-only runs", got)
	}
	if got[0] != (Worker{Lane: "lane-1", Item: "item-a", Run: "run-ro-1", PID: 0, Alive: false, Staging: true}) {
		t.Errorf("got[0] = %+v, want run-ro-1", got[0])
	}
	if got[1] != (Worker{Lane: "lane-1", Item: "item-b", Run: "run-ro-2", PID: 0, Alive: false, Staging: true}) {
		t.Errorf("got[1] = %+v, want run-ro-2", got[1])
	}
}

// A run whose runs row records a positive worker PID that is no longer live is dead, even
// with no open pipeline step; a run with no recorded PID is unspawned whatever its step.
func TestWorkersStagingIsNoRecordedPIDNotOpenStage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	loopDir := filepath.Join(dir, "loop")
	ctx := context.Background()

	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		seedWorkerStart(t, tx, "lane-1", "item-pre", "run-pre", nil)
		seedWorkerStart(t, tx, "lane-2", "item-dead", "run-dead", nil)
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
			('run-pre', 'item-pre', 'lane-1', 'fixture', 'running', 1, 0, NULL, NULL),
			('run-dead', 'item-dead', 'lane-2', 'fixture', 'running', 1, 0, 999999999, NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Open a stage observation for neither run: no pipeline.jsonl exists under loopDir.
	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var got []Worker
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, loopDir)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("Workers = %+v, want 2 rows", got)
	}
	byRun := map[string]Worker{}
	for _, w := range got {
		byRun[w.Run] = w
	}
	if w := byRun["run-dead"]; w.Alive || w.Staging {
		t.Errorf("recorded dead PID = %+v, want dead (not staging)", w)
	}
	if w := byRun["run-pre"]; w.Alive || !w.Staging {
		t.Errorf("pre-spawn run without open stage = %+v, want unspawned (staging)", w)
	}
}

func TestWorkersClearsReleasedExaminationOwner(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	loopDir := filepath.Join(dir, "loop")
	ctx := context.Background()

	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	here, err := CurrentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	boot, _, _ := strings.Cut(here.Domain, ":")
	otherNS := *here
	otherNS.Domain = boot + ":pid:[999999999]"
	otherNS.PID = 4242

	liveStream := filepath.Join(loopDir, "run-released", "run.stderr")
	if err := os.MkdirAll(filepath.Dir(liveStream), 0o755); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(liveStream, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	_ = event.Register(ExaminationClaimedKind, drainmodel.Utility)
	_ = event.Register(ExaminationReleasedKind, drainmodel.Utility)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		seedWorkerStart(t, tx, "lane-1", "item-released", "run-released", &otherNS)
		ownerRaw, err := json.Marshal(&otherNS)
		if err != nil {
			return err
		}
		runID := "run-released"
		if _, err := tx.Append(event.Event{
			Kind:       ExaminationClaimedKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    ownerRaw,
			At:         time.Now().UTC(),
		}); err != nil {
			return err
		}
		if _, err := tx.Append(event.Event{
			Kind:       ExaminationReleasedKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    []byte(`{}`),
			At:         time.Now().UTC(),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var got []Worker
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		var rerr error
		got, rerr = Workers(r, storePath, loopDir)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Alive {
		t.Fatalf("Workers after ExaminationReleasedKind = %+v, want Alive=false", got)
	}
}
