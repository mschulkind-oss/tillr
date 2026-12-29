package drain

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Exercise the planning pass itself: expiry release and child discovery must finish
// before it offers lanes, even for a legacy allocation with no terminal record.
func TestPassHoldsChildrenAfterExpiryRelease(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(strconv.FormatBool(legacy), func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			lane, id := l.cfg.Lanes[0], "expired-child-run"
			start := l.cfg.Now().Add(-time.Hour)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if legacy {
					_, err := tx.Exec(`INSERT INTO lanes(lane_id,state, retention_state,run_id,leased_until) VALUES(?,?,'leased',?,?) ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state,retention_state=excluded.retention_state,run_id=excluded.run_id,leased_until=excluded.leased_until`, lane, run.LaneStateLeased, id, start.UnixMilli())
					return err
				}
				_, err := run.ClaimLease(context.Background(), tx, run.Request{RunID: id, Backend: "fixture", TimeoutMS: 1}, lane, start)
				return err
			})
			child := startLaneChild(t, l, lane, id)
			// This is the old pass ordering: its first scan sees no terminal run row.
			if err := l.recheckLanes(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertChildLaneNotPlanned(t, l, lane)
			if state, id, _ := laneRow(t, f, lane); state != run.LaneStateIdle || id != "" {
				t.Fatalf("lease not released: %s/%s", state, id)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var count int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id=?`, id).Scan(&count); err != nil {
					return err
				}
				if (count == 0) != legacy {
					t.Fatalf("terminal rows=%d with legacy=%v", count, legacy)
				}
				return nil
			})
			l.laneConditions, l.laneConditionsLoaded = nil, false
			assertChildLaneNotPlanned(t, l, lane)
			_ = child.Process.Kill()
			_ = child.Wait()
			mustPlan(t, l)
			if c := l.laneConditions[lane]; c != nil && c.out {
				t.Fatalf("exited child still holds lane: %+v", c)
			}
		})
	}
}

func TestHookDefinitionPassHoldsEndedRunChildren(t *testing.T) {
	f, l := passFixture(t, "item-a")
	lane, id := l.cfg.Lanes[0], "hook-child-run"
	at := l.cfg.Now().Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: id, LaneID: lane, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit})
	})
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Name, d.Completes, d.Prerequisites = "child-hold-hook", "hook", nil
	d.Hooks = &definition.Hooks{Argv: []string{"hook"}, Names: []string{"complete-item"}}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	l.nonLanding = true
	child := startLaneChild(t, l, lane, id)
	assertChildLaneNotPlanned(t, l, lane)
	if !holdEnabled(d, ReasonLaneChildren) {
		t.Fatal("hook definition does not classify process holds")
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	mustPlan(t, l)
	if laneEvents(t, f, laneRestoredKind, lane) != 1 {
		t.Fatal("hook pass did not restore the exited child's lane")
	}
}

func startLaneChild(t *testing.T, l *Loop, lane, id string) *exec.Cmd {
	t.Helper()
	dir := filepath.Join(l.cfg.LaneRoot, lane, "durable")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "300")
	child.Dir = dir
	// Replace inherited parent-run identities so this fixture has exactly its own.
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "TILLR_RUN_ID=") && !strings.HasPrefix(value, "TILLR_LOOP_STORE=") {
			child.Env = append(child.Env, value)
		}
	}
	child.Env = append(child.Env, "TILLR_RUN_ID="+id, "TILLR_LOOP_STORE="+l.cfg.Store)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	return child
}

func assertChildLaneNotPlanned(t *testing.T, l *Loop, lane string) {
	t.Helper()
	for _, plan := range mustPlan(t, l) {
		if plan.decision.LaneID == lane && (plan.decision.Action == ActionDispatch || plan.decision.Action == ActionRetry) {
			t.Fatalf("pass offered child-occupied lane: %+v", plan.decision)
		}
	}
	c := l.laneConditions[lane]
	if c == nil || !c.out || c.reason != ReasonLaneChildren {
		t.Fatalf("pass left child-occupied lane in rotation: %+v", c)
	}
	for _, other := range l.rotationLanes() {
		if other != lane {
			return
		}
	}
	t.Fatal("a child holding one lane also removed the other lane from rotation")
}

func TestEndedRunChildrenHoldOnlyTheirLaneDirectory(t *testing.T) {
	for _, inside := range []bool{true, false} {
		t.Run(strconv.FormatBool(inside), func(t *testing.T) {
			f, l := passFixture(t, "item-a", "item-b")
			d, _ := examinedSettle(t, f, l)
			dir := filepath.Join(l.cfg.LaneRoot, d.LaneID, "durable")
			if !inside {
				dir = filepath.Join(l.cfg.LaneRoot, d.LaneID+"-other")
			}
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			child := exec.Command("sleep", "300")
			child.Dir = dir
			if inside {
				child.Env = append(os.Environ(), "TILLR_RUN_ID="+d.RunRequest.RunID, "TILLR_LOOP_STORE="+l.cfg.Store)
			} else {
				// An env-scrubbed process in lane-X-other must not match lane-X on path prefix.
				child.Env = []string{}
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
			if err := l.releaseExamination(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			if state, id, _ := laneRow(t, f, d.LaneID); state != "idle" || id != "" {
				t.Fatalf("lease not released: %s/%s", state, id)
			}
			if err := l.recheckLanes(context.Background()); err != nil {
				t.Fatal(err)
			}
			offered := func() bool {
				for _, lane := range l.rotationLanes() {
					if lane == d.LaneID {
						return true
					}
				}
				return false
			}
			if offered() == inside {
				t.Fatalf("lane offered=%v with child inside=%v", offered(), inside)
			}
			if inside {
				c := l.laneConditions[d.LaneID]
				pid := strconv.Itoa(child.Process.Pid)
				if c == nil || !strings.Contains(c.detail, pid) || !strings.Contains(c.remedy, "kill "+pid) {
					t.Fatalf("missing PID/remedy: %+v", c)
				}
				if laneEvents(t, f, laneRefusedKind, d.LaneID) != 1 {
					t.Fatal("hold did not record one refusal")
				}
				// Even the slow retry interval, a changed worktree, or a fresh supervisor must
				// never offer a lane while this process still owns a directory in it.
				now := l.cfg.Now().Add(laneRecheckInterval * 2)
				l.cfg.Now = func() time.Time { return now }
				if err := l.recheckLanes(context.Background()); err != nil {
					t.Fatal(err)
				}
				if offered() {
					t.Fatal("slow retry offered a live child's lane")
				}
				l.laneConditions = nil
				l.laneConditionsLoaded = false
				if err := l.recheckLanes(context.Background()); err != nil {
					t.Fatal(err)
				}
				if offered() {
					t.Fatal("restart offered a live child's lane")
				}
			}
			_ = child.Process.Kill()
			_ = child.Wait()
			if err := l.recheckLanes(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !offered() {
				t.Fatal("lane not offered after child exited")
			}
			if inside && laneEvents(t, f, laneRestoredKind, d.LaneID) != 1 {
				t.Fatal("exit did not record restoration")
			}
		})
	}
}

// A paused run continued as the same attempt keeps its paused runs row until the
// continuation finishes, and its run.resume event is the record that the run is live
// again. The continuation's own processes are that live run's, not an ended run's
// leftovers, so they must not take the lane out of rotation; once the continuation's
// terminal record lands, a process it left behind holds the lane again.
func TestContinuedPausedRunChildrenDoNotHoldTheirLane(t *testing.T) {
	f, l := passFixture(t, "item-a")
	lane, id := l.cfg.Lanes[0], "continued-paused-run"
	at := l.cfg.Now().Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: id, ItemID: "item-a", LaneID: lane, Backend: "fixture", State: run.StatePaused, StartedAt: at, FinishedAt: at})
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := run.Request{RunID: id, ItemID: "item-a", Backend: "fixture", Resume: true}
		if _, err := run.ClaimLease(context.Background(), tx, req, lane, l.cfg.Now()); err != nil {
			return err
		}
		body, err := json.Marshal(map[string]string{"run_id": id, "item_id": "item-a", "lane_id": lane, "backend": "fixture", "resumed_at": at})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: run.ResumeKind, ObjectType: "run", ObjectID: &id, Payload: body, At: l.cfg.Now()})
		return err
	})
	child := startLaneChild(t, l, lane, id)
	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[lane]; c != nil && c.out {
		t.Fatalf("a continued run's own process took its lane out of rotation: %+v", c)
	}
	if laneEvents(t, f, laneRefusedKind, lane) != 0 {
		t.Fatal("a continued run's own process recorded a lane refusal")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: id, ItemID: "item-a", LaneID: lane, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit, Resumed: true})
	})
	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[lane]; c == nil || !c.out || c.reason != ReasonLaneChildren {
		t.Fatalf("a process left by the finished continuation did not hold the lane: %+v", c)
	}
	_ = child.Process.Kill()
	_ = child.Wait()
}

// A re-judgment running under a run ID that already has an ended record in the store
// holds an active lane lease (without a run.resume event). Its live processes are the
// loop's own active work, so they must not take the lane out of rotation or emit
// drain.lane-refused; once that re-judgment ends and releases the lease, any process
// that still outlives it must be reported as lane-run-children-live.
func TestActiveRejudgmentUnderEndedRunIDDoesNotHoldLane(t *testing.T) {
	f, l := passFixture(t, "item-a")
	lane, id := l.cfg.Lanes[0], "run-item-a-a1-n3-fresh"
	at := l.cfg.Now().Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: id, ItemID: "item-a", LaneID: lane, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit})
	})
	// Re-judgment claims the lane without Resume=true, so no run.resume event exists.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := run.Request{RunID: id, ItemID: "item-a", Backend: "fixture", Seat: "review"}
		_, err := run.ClaimLease(context.Background(), tx, req, lane, l.cfg.Now())
		return err
	})
	child := startLaneChild(t, l, lane, id)
	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[lane]; c != nil && c.out {
		t.Fatalf("active re-judgment took its lane out of rotation: %+v", c)
	}
	if laneEvents(t, f, laneRefusedKind, lane) != 0 {
		t.Fatal("active re-judgment recorded a lane refusal")
	}
	// A real leftover from a different ended run in the same lane is still reported.
	otherID := "run-item-a-a1-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: otherID, ItemID: "item-a", LaneID: lane, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit})
	})
	stray := startLaneChild(t, l, lane, otherID)
	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[lane]; c == nil || !c.out || c.reason != ReasonLaneChildren {
		t.Fatalf("stray process from another ended run did not hold the lane: %+v", c)
	}
	if !strings.Contains(l.laneConditions[lane].detail, strconv.Itoa(stray.Process.Pid)) || strings.Contains(l.laneConditions[lane].detail, strconv.Itoa(child.Process.Pid)) {
		t.Fatalf("expected only stray PID %d (not active re-judgment PID %d), got detail: %s", stray.Process.Pid, child.Process.Pid, l.laneConditions[lane].detail)
	}
	_ = stray.Process.Kill()
	_ = stray.Wait()
	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[lane]; c != nil && c.out {
		t.Fatalf("lane stayed out of rotation after stray exited while re-judgment is active: %+v", c)
	}
	// Once the re-judgment itself finishes, a child that outlives it must hold the lane.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: id, ItemID: "item-a", LaneID: lane, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit})
	})
	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[lane]; c == nil || !c.out || c.reason != ReasonLaneChildren {
		t.Fatalf("process outliving finished re-judgment did not hold the lane: %+v", c)
	}
	_ = child.Process.Kill()
	_ = child.Wait()
}

func TestLaneChildrenRootLineageTmpAndAutoRestore(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	d, _ := examinedSettle(t, f, l)
	if err := l.releaseExamination(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	resolvedStore, err := processStoreIdentity(l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	runTmp := filepath.Join(t.TempDir(), "tr-run-1")
	if err := os.MkdirAll(runTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	var otherLane string
	for _, lane := range l.cfg.Lanes {
		if lane != d.LaneID {
			otherLane = lane
			break
		}
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := d.RunRequest.RunID
		if _, err := tx.Append(event.Event{
			Kind:       run.AllocateKind,
			ObjectType: "run",
			ObjectID:   &id,
			At:         l.cfg.Now(),
			Payload:    []byte(fmt.Sprintf(`{"run_id":%q,"lane_id":%q,"exec_id":"exec-lc-1","run_tmpdir":%q}`, d.RunRequest.RunID, d.LaneID, runTmp)),
		}); err != nil {
			return err
		}
		_, err := run.ClaimLease(context.Background(), tx, run.Request{RunID: "run-10", ItemID: "item-b", Backend: "fixture"}, otherLane, l.cfg.Now())
		return err
	})

	pRoot := exec.Command("sleep", "60")
	pRoot.Dir = "/tmp"
	pRoot.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"TILLR_RUN_ID=inner-override",
		"TILLR_LOOP_STORE=/nonexistent/override.db",
		"TILLR_ROOT_RUN_ID=" + d.RunRequest.RunID,
		"TILLR_ROOT_LOOP_STORE=" + resolvedStore,
	}
	if err := pRoot.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pRoot.Process.Kill(); _ = pRoot.Wait() })

	shBin, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	pScrubbedCmd := exec.Command(shBin, "-c", `"`+shBin+`" -c 'trap "kill \$c 2>/dev/null; exit 0" TERM; "`+sleepBin+`" 60 & c=$!; wait $c' _ "$1" </dev/null >/dev/null 2>&1 & echo $!`, "_", runTmp)
	// Owned matching attributes a process by its cwd or markers, not argv, so the
	// scrubbed child starts inside the run's tmpdir.
	pScrubbedCmd.Dir = runTmp
	pScrubbedCmd.Env = []string{}
	// The backgrounded child is reparented to init with a rebuilt env, so proctest cannot prove it
	// is the test's; it shares the launcher's group, which the test signals instead.
	pScrubbedCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pScrubbedOut, err := pScrubbedCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	pScrubbedPID, err := strconv.Atoi(strings.TrimSpace(string(pScrubbedOut)))
	if err != nil {
		t.Fatalf("parse scrubbed pid %q: %v", string(pScrubbedOut), err)
	}
	pScrubbedStart, err := processStart(pScrubbedPID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = procgroup.Signal(pScrubbedCmd.Process.Pid, syscall.SIGTERM) })
	waitForProcCmdlineContains(t, pScrubbedPID, runTmp)

	pLive := exec.Command("sleep", "60")
	pLive.Dir = "/tmp"
	pLive.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"TILLR_RUN_ID=run-10",
		"TILLR_LOOP_STORE=" + resolvedStore,
	}
	if err := pLive.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pLive.Process.Kill(); _ = pLive.Wait() })

	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := l.laneConditions[d.LaneID]
	if c == nil || !c.out || c.reason != ReasonLaneChildren {
		t.Fatalf("expected %s to hold %s, got %+v", ReasonLaneChildren, d.LaneID, c)
	}
	pid1, pid2 := pRoot.Process.Pid, pScrubbedPID
	if pid1 > pid2 {
		pid1, pid2 = pid2, pid1
	}
	wantKill := fmt.Sprintf("kill %d %d", pid1, pid2)
	for _, want := range []string{"ppid=", strconv.Itoa(pid1), strconv.Itoa(pid2)} {
		if !strings.Contains(c.detail, want) {
			t.Fatalf("lane refusal detail %q missing %q", c.detail, want)
		}
	}
	if strings.Contains(c.detail, strconv.Itoa(pLive.Process.Pid)) {
		t.Fatalf("lane refusal detail %q unexpectedly included live run PID %d", c.detail, pLive.Process.Pid)
	}
	if !strings.Contains(c.remedy, wantKill) {
		t.Fatalf("lane refusal remedy %q missing %q", c.remedy, wantKill)
	}
	if other := l.laneConditions[otherLane]; other != nil && other.out {
		t.Fatalf("live run lane %s unexpectedly held: %+v", otherLane, other)
	}

	_ = pRoot.Process.Kill()
	_ = pRoot.Wait()
	_ = procgroup.Signal(pScrubbedCmd.Process.Pid, syscall.SIGTERM)
	if err := waitProcessExit(context.Background(), pScrubbedPID, pScrubbedStart); err != nil {
		t.Fatal(err)
	}

	if err := l.recheckLanes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := l.laneConditions[d.LaneID]; c != nil && c.out {
		t.Fatalf("lane %s remained held after survivors exited: %+v", d.LaneID, c)
	}
	if laneEvents(t, f, laneRestoredKind, d.LaneID) != 1 {
		t.Fatal("expected drain.lane-restored after survivors exited")
	}
}

func TestRecheckLaneChildrenWaitsForExitingRunFaceWithoutRefusing(t *testing.T) {
	f, l := passFixture(t, "item-a")
	d, _ := examinedSettle(t, f, l)
	if err := l.releaseExamination(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	faceCmd, releaseFace := startExitingRunFace(t, l.cfg.Store, l.cfg.LaneRoot, d.RunRequest.RunID)

	done := make(chan error, 1)
	go func() {
		done <- l.recheckLanes(context.Background())
	}()

	select {
	case err := <-done:
		t.Fatalf("recheckLanes returned while run face (pid %d) was still exiting: err=%v, condition=%+v", faceCmd.Process.Pid, err, l.laneConditions[d.LaneID])
	case <-time.After(100 * time.Millisecond):
	}

	if err := releaseFace.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("recheckLanes after run face exited: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for recheckLanes after run face exited")
	}

	if l.hasLaneCondition(d.LaneID, ReasonLaneChildren) {
		t.Fatalf("lane %s unexpectedly held after run face exited: %+v", d.LaneID, l.laneConditions[d.LaneID])
	}
	if n := laneEvents(t, f, laneRefusedKind, d.LaneID); n != 0 {
		t.Fatalf("lane %s recorded %d drain.lane-refused events for exiting run face, want 0", d.LaneID, n)
	}
}

func TestRecheckLaneChildrenExitingRunFaceWithSurvivingChildStillHoldsOnChild(t *testing.T) {
	f, l := passFixture(t, "item-a")
	d, _ := examinedSettle(t, f, l)
	if err := l.releaseExamination(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	faceCmd, releaseFace := startExitingRunFace(t, l.cfg.Store, l.cfg.LaneRoot, d.RunRequest.RunID)

	child := exec.Command("sleep", "60")
	child.Dir = "/tmp"
	child.Env = append(os.Environ(), "TILLR_RUN_ID="+d.RunRequest.RunID, "TILLR_LOOP_STORE="+l.cfg.Store)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.Process != nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})

	done := make(chan error, 1)
	go func() {
		done <- l.recheckLanes(context.Background())
	}()

	select {
	case err := <-done:
		t.Fatalf("recheckLanes returned while run face (pid %d) was still exiting: err=%v", faceCmd.Process.Pid, err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := releaseFace.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("recheckLanes with surviving child: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for recheckLanes with surviving child")
	}

	c := l.laneConditions[d.LaneID]
	if c == nil || !c.out || c.reason != ReasonLaneChildren {
		t.Fatalf("expected %s to hold %s, got %+v", ReasonLaneChildren, d.LaneID, c)
	}
	childPID := strconv.Itoa(child.Process.Pid)
	facePID := strconv.Itoa(faceCmd.Process.Pid)
	if !strings.Contains(c.detail, childPID) {
		t.Fatalf("lane refusal detail %q missing surviving child PID %s", c.detail, childPID)
	}
	if strings.Contains(c.detail, facePID) {
		t.Fatalf("lane refusal detail %q unexpectedly included exited run face PID %s", c.detail, facePID)
	}
}

func TestRecheckLanesSkipsIdleChildrenHistory(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	if err := l.recheckLanes(ctx); err != nil {
		t.Fatal(err)
	}
	// Tripwire for the full historical reconciliation; the event frontier
	// remains readable and unchanged.
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`ALTER TABLE runs RENAME TO runs_tripwire`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.recheckLanes(ctx); err != nil {
		t.Fatalf("unchanged idle recheck read run history: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := "item-a"
		_, err := tx.Append(event.Event{Kind: "item.update", ObjectType: "item", ObjectID: &id, At: l.cfg.Now(), Payload: []byte(`{}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.recheckLanes(ctx); err == nil || !strings.Contains(err.Error(), "no such table: runs") {
		t.Fatalf("changed event head did not reconcile run history: %v", err)
	}
}
