package procguard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestProcessHasRunAncestorRequiresMatchingRunAndStore(t *testing.T) {
	procRoot := filepath.Join(t.TempDir(), "proc")
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 7001, PPID: 1,
		Env: map[string]string{"TILLR_RUN_ID": "run-1", "TILLR_LOOP_STORE": "/repo/.tillr/state.db"},
	})
	writeSyntheticProc(t, procRoot, syntheticProcSpec{PID: 7002, PPID: 7001})
	writeSyntheticProc(t, procRoot, syntheticProcSpec{PID: 7003, PPID: 1})
	if !processHasRunAncestor(procRoot, 7002, "run-1", "/repo/.tillr/state.db") {
		t.Fatal("descendant of the matching run process was not recognized")
	}
	if processHasRunAncestor(procRoot, 7002, "run-1", "/other/state.db") {
		t.Fatal("ancestor with a different store was recognized")
	}
	if processHasRunAncestor(procRoot, 7003, "run-1", "/repo/.tillr/state.db") {
		t.Fatal("unrelated process was recognized as a descendant")
	}
}

func TestRecheckLaneChildrenPPID1TmpAndRestore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	laneRoot := filepath.Join(dir, "lanes")
	procRoot := filepath.Join(dir, "proc")
	for _, d := range []string{
		procRoot,
		filepath.Join(laneRoot, "lane-1", "scratch", "run-1"),
		filepath.Join(laneRoot, "lane-10", "scratch", "run-10"),
		filepath.Join(dir, "tmp", "tr-run-1"),
		filepath.Join(dir, "tmp", "tr-run-10"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := openTestProcStore(t, storePath)
	resolvedStore, err := ProcessStoreIdentity(storePath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	runTmp := filepath.Join(dir, "tmp", "tr-run-1")
	scratch1 := filepath.Join(laneRoot, "lane-1", "scratch", "run-1")

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
			VALUES ('run-1', 'item-1', 'lane-1', 'fixture', 'exited', '2026-12-02T00:00:00Z', '2026-12-02T00:01:00Z', '[]', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id) VALUES ('lane-1', 'idle', NULL), ('lane-10', 'leased', 'run-10')`); err != nil {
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

	// PPID 1 with cwd=/tmp outside laneRoot, TILLR_LOOP_STORE overwritten, matching TILLR_ROOT_*.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 3001, PPID: 1, Cwd: "/tmp", Cmdline: []string{"drain.test", "-test.v"},
		Env: map[string]string{
			"TILLR_RUN_ID":          "inner-run",
			"TILLR_LOOP_STORE":      "/nonexistent/override.db",
			"TILLR_ROOT_RUN_ID":     "run-1",
			"TILLR_ROOT_LOOP_STORE": resolvedStore,
		},
	})
	// A cwd inside the ended run's owned scratch is positive evidence even without env markers.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 3002, PPID: 1, Cwd: scratch1, Cmdline: []string{"worker"},
	})
	// A path in exe alone is not ownership evidence.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 3003, PPID: 1, Cwd: "/tmp", Exe: filepath.Join(scratch1, "orphan.test"), Cmdline: []string{"orphan.test"},
	})
	// An unrelated process mentioning the worktree in argv must not create a hold.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 3005, PPID: 1, Cwd: "/tmp", Cmdline: []string{"sh", "-c", "echo " + scratch1},
	})
	// Non-collision & live run exclusion: run-10 on leased lane-10 must NOT hold lane-1.
	writeSyntheticProc(t, procRoot, syntheticProcSpec{
		PID: 3004, PPID: 1, Cwd: filepath.Join(laneRoot, "lane-10", "scratch", "run-10"),
		Cmdline: []string{filepath.Join(dir, "tmp", "tr-run-10", "bin")},
		Env:     map[string]string{"TILLR_RUN_ID": "run-10", "TILLR_LOOP_STORE": resolvedStore},
	})

	held := map[string][]SurvivingProcess{}
	restored := map[string]bool{}
	hooks := LaneChildrenHooks{
		LoadLaneConditions: func(context.Context) error { return nil },
		Lanes:              func() []string { return []string{"lane-1", "lane-10"} },
		HeldChildrenLanes: func() []string {
			var out []string
			for lane := range held {
				out = append(out, lane)
			}
			return out
		},
		ResolveRunLeftBy: func(context.Context, string, string) string { return "run-1 (item-1)" },
		HoldLaneChildrenProcs: func(_ context.Context, lane string, procs []SurvivingProcess, _, _ string) error {
			held[lane] = procs
			return nil
		},
		HasLaneCondition: func(lane string) bool { return len(held[lane]) > 0 },
		RestoreLane: func(_ context.Context, lane string) error {
			delete(held, lane)
			restored[lane] = true
			return nil
		},
	}

	if err := RecheckLaneChildrenWithProcRoot(ctx, storePath, laneRoot, procRoot, hooks); err != nil {
		t.Fatal(err)
	}
	if len(held["lane-1"]) != 2 {
		t.Fatalf("lane-1 held procs = %+v, want 2 (marked process 3001 and owned-cwd process 3002)", held["lane-1"])
	}
	if len(held["lane-10"]) != 0 {
		t.Fatalf("lane-10 unexpectedly held: %+v", held["lane-10"])
	}
	remedy, msg := FormatLaneChildrenRefusalProcs("lane-1", held["lane-1"])
	for _, want := range []string{"ppid=1", "3001", "3002"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q missing %q", msg, want)
		}
	}
	if !strings.Contains(remedy, "kill 3001 3002") {
		t.Fatalf("remedy %q missing exact kill command", remedy)
	}

	// Simulate all lane-1 survivors exiting; next pass must restore lane-1.
	for _, pid := range []int{3001, 3002} {
		if err := os.RemoveAll(filepath.Join(procRoot, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecheckLaneChildrenWithProcRoot(ctx, storePath, laneRoot, procRoot, hooks); err != nil {
		t.Fatal(err)
	}
	if !restored["lane-1"] {
		t.Fatal("lane-1 was not restored after survivors exited")
	}
}
