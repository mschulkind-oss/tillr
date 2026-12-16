package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	runpkg "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStatusReportsInterruptedAfterStandaloneSIGKILL(t *testing.T) {
	dir := scratch(t, "status-interrupted")
	db := filepath.Join(dir, "store.db")
	laneRoot := filepath.Join(dir, "lanes")
	if err := os.MkdirAll(laneRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	const runID = "run-sigkill-status"
	req := map[string]any{
		"record_version": 1,
		"kind":           "run.request",
		"id":             "req-" + runID,
		"producer":       map[string]any{"system": "tillr", "utility": "test", "version": "0.1.0"},
		"created_at":     time.Now().UTC().Format(time.RFC3339),
		"payload": map[string]any{
			"run_id":  runID,
			"lane_id": "lane-1",
			"backend": "command",
			"command": []string{"sh", "-c", `printf '%s\n' "$TILLR_LOOP_STORE" > loop_store.env; echo $$ > child.pid; exec sleep 60`},
		},
	}
	rawReq, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	reqPath := filepath.Join(dir, "request.json")
	if err := os.WriteFile(reqPath, rawReq, 0o600); err != nil {
		t.Fatal(err)
	}

	binPath := ensureTillrRunBin(t)
	// Scrub TILLR_LOOP_STORE so standalone tillr-run exec stamps it from --store.
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TILLR_LOOP_STORE=") {
			env = append(env, entry)
		}
	}
	cmd := exec.Command(binPath, "exec", "--store", db, "--lane-root", laneRoot, "--backends-dir", "backends", "--input", reqPath)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start tillr-run exec: %v", err)
	}
	t.Cleanup(func() {
		_ = procgroup.Kill(cmd.Process.Pid)
		_ = cmd.Wait()
	})

	const hangGuard = 5 * time.Minute
	childPIDPath := filepath.Join(laneRoot, "lane-1", "child.pid")
	deadline := time.Now().Add(hangGuard)
	childTicker := time.NewTicker(25 * time.Millisecond)
	defer childTicker.Stop()
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(childPIDPath); err == nil && strings.TrimSpace(string(data)) != "" {
			break
		}
		<-childTicker.C
	}
	if _, err := os.Stat(childPIDPath); err != nil {
		t.Fatalf("child did not start before deadline: %v (stderr: %s)", err, stderr.String())
	}

	gotStore, err := os.ReadFile(filepath.Join(laneRoot, "lane-1", "loop_store.env"))
	if err != nil {
		t.Fatalf("read loop_store.env: %v", err)
	}
	wantStore, err := runpkg.ProcessStoreIdentity(db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(gotStore)) != wantStore {
		t.Fatalf("child TILLR_LOOP_STORE = %q, want %q", strings.TrimSpace(string(gotStore)), wantStore)
	}

	// While runner and child are alive, status must report "running".
	code, out := run(t, "status", "--store", db, "--run", runID)
	if code != 0 {
		t.Fatalf("status while running exited %d: %s", code, out)
	}
	var liveStatus struct {
		Payload struct {
			Found bool          `json:"found"`
			Run   runpkg.Record `json:"run"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &liveStatus); err != nil {
		t.Fatalf("decode live status: %v\n%s", err, out)
	}
	if !liveStatus.Payload.Found || liveStatus.Payload.Run.State != runpkg.StateRunning {
		t.Fatalf("live status = %+v, want found=true state=%q", liveStatus.Payload, runpkg.StateRunning)
	}

	// Kill both runner and any confined child processes for this test's (store, runID) with SIGKILL
	// so no run.finish is written. (The child runs inside a PID namespace, so its host PID differs from $$.)
	if err := procgroup.Kill(cmd.Process.Pid); err != nil {
		t.Fatalf("SIGKILL runner process group: %v", err)
	}
	_ = cmd.Wait()
	for _, pid := range findRunPIDs(t, wantStore, runID) {
		if err := proctest.SignalOwned(pid, syscall.SIGKILL); err != nil {
			t.Fatalf("SIGKILL child %d: %v", pid, err)
		}
	}
	// Wait until all marked processes for this run have left /proc (or turned zombie).
	procDeadline := time.Now().Add(hangGuard)
	procTicker := time.NewTicker(10 * time.Millisecond)
	defer procTicker.Stop()
	for time.Now().Before(procDeadline) {
		live, err := runpkg.LiveRunIDs(db)
		if err == nil && !live[runID] {
			break
		}
		<-procTicker.C
	}

	// Confirm no run.finish event was written.
	rs, err := store.OpenRead(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	var finishCount int
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, runpkg.FinishKind, runID).Scan(&finishCount)
	}); err != nil {
		rs.Close()
		t.Fatal(err)
	}
	rs.Close()
	if finishCount != 0 {
		t.Fatalf("expected 0 run.finish events after SIGKILL, got %d", finishCount)
	}

	beforeBytes, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}

	code, out = run(t, "status", "--store", db, "--run", runID)
	if code != 0 {
		t.Fatalf("status after SIGKILL exited %d: %s", code, out)
	}
	var deadStatus struct {
		Payload struct {
			Found bool          `json:"found"`
			Run   runpkg.Record `json:"run"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &deadStatus); err != nil {
		t.Fatalf("decode dead status: %v\n%s", err, out)
	}
	if !deadStatus.Payload.Found {
		t.Fatalf("dead status found=false, want true")
	}
	if deadStatus.Payload.Run.State != runpkg.StateInterrupted || deadStatus.Payload.Run.EndCause != runpkg.EndInterrupted {
		t.Fatalf("dead status = (state=%q, end_cause=%q), want (%q, %q)",
			deadStatus.Payload.Run.State, deadStatus.Payload.Run.EndCause, runpkg.StateInterrupted, runpkg.EndInterrupted)
	}

	afterBytes, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf("status modified SQLite bytes")
	}
}

func findRunPIDs(t *testing.T, storeIdentity, runID string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Geteuid())
	self := os.Getpid()
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		env, err := runpkg.RunProcessEnvironment(filepath.Join("/proc", entry.Name()), uid)
		if err != nil || len(env) == 0 {
			continue
		}
		var hasRun, hasStore bool
		for _, v := range bytes.Split(env, []byte{0}) {
			s := string(v)
			if s == "TILLR_RUN_ID="+runID {
				hasRun = true
			}
			if s == "TILLR_LOOP_STORE="+storeIdentity {
				hasStore = true
			}
		}
		if hasRun && hasStore {
			pids = append(pids, pid)
		}
	}
	return pids
}
