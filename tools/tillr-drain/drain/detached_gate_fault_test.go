package drain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

const faultHelperEnv = "TILLR_TEST_FAULT_GATE_SPEC"

type faultGateHelperSpec struct {
	Root                 string `json:"root"`
	LaneRoot             string `json:"lane_root"`
	StorePath            string `json:"store_path"`
	GateProg             string `json:"gate_prog"`
	LandProg             string `json:"land_prog"`
	VerdictProg          string `json:"verdict_prog"`
	ItemBin              string `json:"item_bin"`
	ProctestOwner        string `json:"proctest_owner"`
	FaultTriggerFile     string `json:"fault_trigger_file"`
	KeepStoreUnavailable bool   `json:"keep_store_unavailable"`
	ResultFile           string `json:"result_file"`
}

type faultGateHelperResult struct {
	Stop   string `json:"stop"`
	Err    string `json:"err"`
	Report string `json:"report"`
}

func TestHelperFaultingDetachedGateLoop(t *testing.T) {
	specPath := os.Getenv(faultHelperEnv)
	if specPath == "" {
		return
	}
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read helper spec: %v", err)
	}
	var spec faultGateHelperSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse helper spec: %v", err)
	}
	if spec.ProctestOwner != "" {
		_ = os.Setenv(proctest.OwnerEnv, spec.ProctestOwner)
	}

	steps := &ProcessSteps{
		Root:           spec.Root,
		LaneRoot:       spec.LaneRoot,
		Store:          spec.StorePath,
		GateProgram:    spec.GateProg,
		LandProgram:    spec.LandProg,
		VerdictProgram: spec.VerdictProg,
		ItemBin:        spec.ItemBin,
		Now:            time.Now,
	}
	f := refusalLoopFixture{
		root:      spec.Root,
		storePath: spec.StorePath,
		laneRoot:  spec.LaneRoot,
		items:     []string{"item-a"},
	}
	l := configureDetachedGateLoop(t, f, steps)

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	var movedStore string
	restoreStore := func() {
		if movedStore == "" {
			return
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Rename(movedStore+suffix, spec.StorePath+suffix)
		}
		movedStore = ""
	}
	defer restoreStore()

	beatCh := make(chan time.Time, 1)
	stopWatcher := make(chan struct{})
	defer close(stopWatcher)
	l.heartbeatClock = func() heartbeatTicker {
		return heartbeatTicker{C: beatCh, Stop: func() {}}
	}

	go func() {
		for {
			select {
			case <-stopWatcher:
				return
			default:
			}
			if _, err := os.Stat(spec.FaultTriggerFile); err == nil {
				aside := spec.StorePath + ".fault-aside"
				for _, suffix := range []string{"", "-wal", "-shm"} {
					if err := os.Rename(spec.StorePath+suffix, aside+suffix); err == nil && suffix == "" {
						movedStore = aside
					}
				}
				beatCh <- time.Now()
				if !spec.KeepStoreUnavailable {
					if l.loopCtx != nil {
						<-l.loopCtx.Done()
					}
					restoreStore()
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()

	var reportBuf bytes.Buffer
	l.cfg.Report = &reportBuf
	res, runErr := l.Run(ctx)
	restoreStore()

	out := faultGateHelperResult{
		Stop:   res.Stop,
		Report: reportBuf.String(),
	}
	if runErr != nil {
		out.Err = runErr.Error()
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal helper result: %v", err)
	}
	if err := os.WriteFile(spec.ResultFile, encoded, 0o644); err != nil {
		t.Fatalf("write helper result: %v", err)
	}
}

func TestDetachedGateSurvivesLoopFaultExitAndSettlesWithoutRerunning(t *testing.T) {
	t.Run("finishes_while_no_loop_is_running", func(t *testing.T) {
		testDetachedGateSurvivesLoopFaultExit(t, true, false)
	})
	t.Run("finishes_after_next_loop_reattaches", func(t *testing.T) {
		testDetachedGateSurvivesLoopFaultExit(t, false, false)
	})
	t.Run("dead_examiner_unreleased_claim", func(t *testing.T) {
		testDetachedGateSurvivesLoopFaultExit(t, true, true)
	})
}

func testDetachedGateSurvivesLoopFaultExit(t *testing.T, finishBeforeNextLoop bool, keepStoreUnavailable bool) {
	t.Helper()
	t.Setenv("TILLR_LOOP_STORE", "")

	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
		return err
	})
	work := scratchUnderDurable(t)
	counterFile := filepath.Join(work, "gate-count")
	enteredFile := filepath.Join(work, "gate-entered")
	releaseFile := filepath.Join(work, "gate-release")
	faultTriggerFile := filepath.Join(work, "fault-trigger")
	helperSpecFile := filepath.Join(work, "helper-spec.json")
	helperResultFile := filepath.Join(work, "helper-result.json")

	gateProg := blockingCounterGateProgram(t, work, counterFile, enteredFile, releaseFile)
	stepsPrep := detachedGateTestSteps(t, f, time.Now, gateProg)
	lPrep := configureDetachedGateLoop(t, f, stepsPrep)
	c := prepareReadyCandidate(t, f, lPrep, "item-a")

	specBytes, err := json.Marshal(faultGateHelperSpec{
		Root:                 f.root,
		LaneRoot:             f.laneRoot,
		StorePath:            f.storePath,
		GateProg:             gateProg,
		LandProg:             stepsPrep.LandProgram,
		VerdictProg:          stepsPrep.VerdictProgram,
		ItemBin:              stepsPrep.ItemBin,
		ProctestOwner:        os.Getenv(proctest.OwnerEnv),
		FaultTriggerFile:     faultTriggerFile,
		KeepStoreUnavailable: keepStoreUnavailable,
		ResultFile:           helperResultFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperSpecFile, specBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(selfExe, "-test.run=^TestHelperFaultingDetachedGateLoop$")
	child.Env = append(os.Environ(), faultHelperEnv+"="+helperSpecFile)
	var childOut bytes.Buffer
	child.Stdout = &childOut
	child.Stderr = &childOut
	if err := child.Start(); err != nil {
		t.Fatalf("start child loop: %v", err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()

	for {
		if _, err := os.Stat(enteredFile); err == nil {
			break
		}
		select {
		case waitErr := <-childDone:
			t.Fatalf("child loop exited before gate entered: %v\noutput:\n%s", waitErr, childOut.String())
		default:
			time.Sleep(15 * time.Millisecond)
		}
	}

	runDir := RunDir(f.root, c.RunID)
	face, ok := readDetachedGateFace(runDir)
	if !ok {
		t.Fatalf("missing %s in %s while gate blocked", GateFaceFile, runDir)
	}
	if face.OwnerPID != child.Process.Pid {
		t.Fatalf("gate face owner_pid = %d, want child loop pid %d", face.OwnerPID, child.Process.Pid)
	}
	if !processAlive(face.PID) {
		t.Fatalf("detached gate supervisor pid %d not alive", face.PID)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("cleanup\n"), 0o644)
		proctest.Kill(t, face.PID)
	})

	if err := os.WriteFile(faultTriggerFile, []byte("fault\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case waitErr := <-childDone:
		if waitErr != nil {
			t.Fatalf("child loop test process failed: %v\noutput:\n%s", waitErr, childOut.String())
		}
	case <-time.After(hangGuard):
		_ = child.Process.Kill()
		t.Fatalf("child loop did not exit on fault\noutput:\n%s", childOut.String())
	}

	resRaw, err := os.ReadFile(helperResultFile)
	if err != nil {
		t.Fatalf("read child result: %v\noutput:\n%s", err, childOut.String())
	}
	var childRes faultGateHelperResult
	if err := json.Unmarshal(resRaw, &childRes); err != nil {
		t.Fatal(err)
	}
	if childRes.Stop != StopFault || childRes.Err == "" {
		t.Fatalf("child loop result = %+v, want stop=%q with non-empty error", childRes, StopFault)
	}

	// Wait across multiple 50ms owner-poll intervals after the child loop PID is gone
	// to prove the supervisor stays alive via gate.detached.json instead of reaping the gate.
	time.Sleep(180 * time.Millisecond)
	if !processAlive(face.PID) {
		entries, _ := os.ReadDir(runDir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		doneAfter, doneOK := readDetachedGateDone(runDir)
		relAfter, relOK := readDetachedGateReleaseFile(filepath.Join(runDir, GateDetachedFile))
		t.Fatalf("detached gate supervisor pid %d died after faulted owner pid %d exited; childRes=%+v files=%v done=(%+v,%v) rel=(%+v,%v)",
			face.PID, child.Process.Pid, childRes, names, doneAfter, doneOK, relAfter, relOK)
	}
	rel, ok := readDetachedGateReleaseFile(filepath.Join(runDir, GateDetachedFile))
	if !ok || rel.RunID != c.RunID || rel.OwnerPID != child.Process.Pid {
		t.Fatalf("gate.detached.json = (%+v, %v), want run_id=%q owner_pid=%d", rel, ok, c.RunID, child.Process.Pid)
	}
	assertLaneLeasedTo(t, f.storePath, c.LaneID, c.RunID)

	if finishBeforeNextLoop {
		if err := os.WriteFile(releaseFile, []byte("go\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		waitForPath(t, filepath.Join(runDir, GateDoneFile), make(chan struct{}))
		done, ok := readDetachedGateDone(runDir)
		if !ok || done.Interrupted || done.ExitCode != 0 {
			t.Fatalf("headless gate.done.json = (%+v, %v), want uninterrupted exit 0", done, ok)
		}
	}

	holdWALKeeper(t, f.storePath)
	steps2 := detachedGateTestSteps(t, f, time.Now, gateProg)
	l2 := configureDetachedGateLoop(t, f, steps2)
	var reportBuf2 bytes.Buffer
	l2.cfg.Report = &reportBuf2
	ctx2, cancel2 := context.WithTimeout(context.Background(), hangGuard)
	defer cancel2()
	done2 := make(chan struct{})
	var res2 LoopResult
	var err2 error
	go func() {
		defer close(done2)
		res2, err2 = l2.Run(ctx2)
	}()

	if !finishBeforeNextLoop {
		deadline := time.Now().Add(hangGuard)
		for {
			reboundFace, faceOK := readDetachedGateFace(runDir)
			_, detachedErr := os.Stat(filepath.Join(runDir, GateDetachedFile))
			if faceOK && reboundFace.OwnerPID == os.Getpid() && os.IsNotExist(detachedErr) {
				break
			}
			select {
			case <-done2:
				t.Fatalf("l2 exited before rebinding live gate: res=%+v err=%v\nreport:\n%s", res2, err2, reportBuf2.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("l2 did not rebind gate.face.json to pid %d", os.Getpid())
			}
			time.Sleep(15 * time.Millisecond)
		}
		if err := os.WriteFile(releaseFile, []byte("go\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case <-done2:
	case <-time.After(hangGuard):
		t.Fatalf("l2 did not finish settling item-a\nreport:\n%s", reportBuf2.String())
	}
	if err2 != nil {
		t.Fatalf("l2 Run error: %v (step=%s detail=%s)\nreport:\n%s", err2, res2.StopStep, res2.Detail, reportBuf2.String())
	}
	if res2.Landed != 1 {
		t.Fatalf("l2 Landed = %d, want 1 (result=%+v)", res2.Landed, res2)
	}
	if got := readCounterFile(t, counterFile); got != 1 {
		t.Fatalf("gate invocation count = %d, want 1", got)
	}
	if got := itemStateOf(t, f.storePath, "item-a"); got != StateLanded {
		t.Fatalf("item-a state = %q, want %q", got, StateLanded)
	}

	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var verdicts int
		var stopped int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, GateVerdictKind, c.RunID).Scan(&verdicts); err != nil {
			return err
		}
		if verdicts != 1 {
			return fmt.Errorf("gate.verdict count for %s = %d, want 1", c.RunID, verdicts)
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, GateStoppedKind, c.RunID).Scan(&stopped); err != nil {
			return err
		}
		if stopped != 0 {
			return fmt.Errorf("gate.stopped count for %s = %d, want 0", c.RunID, stopped)
		}
		var state string
		var leasedRun sql.NullString
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id=?`, c.LaneID).Scan(&state, &leasedRun); err != nil {
			return err
		}
		if state != "idle" || leasedRun.Valid {
			return fmt.Errorf("lane %s after landing = (%q, %v), want idle", c.LaneID, state, leasedRun)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, mustGone := range []string{GateFaceFile, GateDoneFile, GateDetachedFile} {
		if _, err := os.Stat(filepath.Join(runDir, mustGone)); !os.IsNotExist(err) {
			t.Fatalf("transient %s still present in %s (err=%v)", mustGone, runDir, err)
		}
	}
}

func TestStopTerminatesHeadlessFaultDetachedGate(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")

	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	work := scratchUnderDurable(t)
	enteredFile := filepath.Join(work, "gate-entered")
	descendantPIDFile := filepath.Join(work, "descendant-pid")
	faultTriggerFile := filepath.Join(work, "fault-trigger")
	helperSpecFile := filepath.Join(work, "helper-spec.json")
	helperResultFile := filepath.Join(work, "helper-result.json")

	gateProg := executable(t, fmt.Sprintf(`exec python3 - "$@" <<'PY'
import os, pathlib, subprocess, time
proc = subprocess.Popen(["sleep", "300"], start_new_session=True)
pathlib.Path(%q).write_text(f"{proc.pid}\n")
pathlib.Path(%q).write_text("entered\n")
time.sleep(300)
PY`, descendantPIDFile, enteredFile))

	stepsPrep := detachedGateTestSteps(t, f, time.Now, gateProg)
	lPrep := configureDetachedGateLoop(t, f, stepsPrep)
	c := prepareReadyCandidate(t, f, lPrep, "item-a")

	specBytes, err := json.Marshal(faultGateHelperSpec{
		Root:             f.root,
		LaneRoot:         f.laneRoot,
		StorePath:        f.storePath,
		GateProg:         gateProg,
		LandProg:         stepsPrep.LandProgram,
		VerdictProg:      stepsPrep.VerdictProgram,
		ItemBin:          stepsPrep.ItemBin,
		ProctestOwner:    os.Getenv(proctest.OwnerEnv),
		FaultTriggerFile: faultTriggerFile,
		ResultFile:       helperResultFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperSpecFile, specBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(selfExe, "-test.run=^TestHelperFaultingDetachedGateLoop$")
	child.Env = append(os.Environ(), faultHelperEnv+"="+helperSpecFile)
	var childOut bytes.Buffer
	child.Stdout = &childOut
	child.Stderr = &childOut
	if err := child.Start(); err != nil {
		t.Fatalf("start child loop: %v", err)
	}
	childDone := make(chan error, 1)
	go func() { childDone <- child.Wait() }()

	waitForPath(t, enteredFile, make(chan struct{}))
	runDir := RunDir(f.root, c.RunID)
	face, ok := readDetachedGateFace(runDir)
	if !ok {
		t.Fatalf("missing %s in %s", GateFaceFile, runDir)
	}
	descRaw, err := os.ReadFile(descendantPIDFile)
	if err != nil {
		t.Fatal(err)
	}
	descPID, err := strconv.Atoi(strings.TrimSpace(string(descRaw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		proctest.Kill(t, face.PID)
		proctest.Kill(t, descPID)
	})

	if err := os.WriteFile(faultTriggerFile, []byte("fault\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case waitErr := <-childDone:
		if waitErr != nil {
			t.Fatalf("child loop failed: %v\noutput:\n%s", waitErr, childOut.String())
		}
	case <-time.After(hangGuard):
		_ = child.Process.Kill()
		t.Fatalf("child loop did not exit on fault\noutput:\n%s", childOut.String())
	}

	time.Sleep(150 * time.Millisecond)
	if !processAlive(face.PID) || !processAlive(descPID) {
		t.Fatalf("headless gate supervisor (%d) or descendant (%d) died before Stop", face.PID, descPID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	if _, err := Stop(ctx, StopConfig{Store: f.storePath}); err != nil {
		t.Fatalf("Stop failed on headless detached gate: %v", err)
	}

	deadline := time.Now().Add(hangGuard)
	for processAlive(face.PID) || processAlive(descPID) {
		if time.Now().After(deadline) {
			t.Fatalf("Stop left supervisor (%d alive=%v) or descendant (%d alive=%v) running",
				face.PID, processAlive(face.PID), descPID, processAlive(descPID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, mustGone := range []string{GateFaceFile, GateDoneFile, GateDetachedFile} {
		if _, err := os.Stat(filepath.Join(runDir, mustGone)); !os.IsNotExist(err) {
			t.Fatalf("transient %s still present in %s after Stop (err=%v)", mustGone, runDir, err)
		}
	}

	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var reason sql.NullString
		if err := r.QueryRow(`SELECT json_extract(payload, '$.reason') FROM events WHERE kind=? AND object_id=?`, GateStoppedKind, c.RunID).Scan(&reason); err != nil {
			return fmt.Errorf("reading gate.stopped event: %w", err)
		}
		if reason.String != "loop-stopped" {
			return fmt.Errorf("gate.stopped reason = %q, want %q", reason.String, "loop-stopped")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
