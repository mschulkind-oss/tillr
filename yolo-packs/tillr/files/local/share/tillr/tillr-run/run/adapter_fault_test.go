package run_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAnAdapterFaultRecordEndsTheRunAsAnAdapterFaultWithOneEvent(t *testing.T) {
	s, root := leaseFixture(t)
	script := `printf '{"kind":"not-parked","call_id":"toolu_1","session_id":"sess-1","run_id":"run-fault"}' > "$YOLO_DURABLE_DIR/adapter-fault.json"; sleep 60`
	_, err := run.Exec(context.Background(), s, run.Request{RunID: "run-fault", LaneID: "lane-fault", Backend: "fixture", Command: []string{"/bin/sh", "-c", script}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	got := statusRun(t, s, "run-fault")
	if got.EndCause != run.EndAdapterFault || got.State != run.StateExited || got.ExitCode == nil || *got.ExitCode == 0 {
		t.Fatalf("cause %q state %q exit %v, want adapter-fault, exited non-zero", got.EndCause, got.State, got.ExitCode)
	}
	var count int
	var call string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_id='run-fault'`, run.AdapterFaultKind).Scan(&count); err != nil {
			return err
		}
		return r.QueryRow(`SELECT json_extract(payload,'$.call_id') FROM events WHERE kind=? AND object_id='run-fault'`, run.AdapterFaultKind).Scan(&call)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 || call != "toolu_1" {
		t.Fatalf("fault events = %d, call %q, want 1 and toolu_1", count, call)
	}
}

func TestAnAdapterFaultRecordCarriesDetailOnRecord(t *testing.T) {
	s, root := leaseFixture(t)
	script := `printf '{"kind":"owed-wakes-unanswered","call_id":"toolu_2","detail":"cannot open journal /tmp/j.sqlite: file is not a database"}' > "$YOLO_DURABLE_DIR/adapter-fault.json"; sleep 60`
	_, err := run.Exec(context.Background(), s, run.Request{RunID: "run-fault-detail", LaneID: "lane-fault-detail", Backend: "fixture", Command: []string{"/bin/sh", "-c", script}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	got := statusRun(t, s, "run-fault-detail")
	if got.EndCause != run.EndAdapterFault || !strings.Contains(got.AdapterFault, "/tmp/j.sqlite") {
		t.Fatalf("cause=%q adapter_fault=%q, want adapter-fault naming /tmp/j.sqlite", got.EndCause, got.AdapterFault)
	}
}

func TestExecRefusesUnresolvedAdapterAsFailedToStart(t *testing.T) {
	s, root := leaseFixture(t)
	backendsDir := filepath.Join(t.TempDir(), "backends")
	if err := os.MkdirAll(filepath.Join(backendsDir, "pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backendsDir, "pi", "pause-kind"), []byte("stops-where-it-stands\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(backendsDir, "pi", "run-missing")
	_, err := run.Exec(context.Background(), s, run.Request{
		RunID:      "run-unresolved",
		LaneID:     "lane-unresolved",
		Backend:    "pi",
		Command:    []string{"tools/tillr-run/backends/pi/run-missing"},
		WorkingDir: ".",
	}, run.ExecOptions{
		LaneRoot:    filepath.Join(root, "lanes"),
		BackendsDir: backendsDir,
		Now:         time.Now().UTC(),
	})
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("expected error naming %q, got %v", missing, err)
	}
	got := statusRun(t, s, "run-unresolved")
	if got.State != run.StateFailedToStart || got.EndCause != run.EndFailedToStart {
		t.Fatalf("state=%q cause=%q, want failed-to-start/failed-to-start", got.State, got.EndCause)
	}
}

func TestExecRecordsEndingObservationError(t *testing.T) {
	s, root := leaseFixture(t)
	laneRoot := filepath.Join(root, "lanes")
	logPath := filepath.Join(laneRoot, "lane-obs", "run-obs.log")
	script := "rm -f " + logPath
	_, err := run.Exec(context.Background(), s, run.Request{
		RunID:      "run-obs",
		LaneID:     "lane-obs",
		Backend:    "fixture",
		Command:    []string{"/bin/sh", "-c", script},
		WorkingDir: ".",
	}, run.ExecOptions{
		LaneRoot: laneRoot,
		Now:      time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var count int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.observation-error' AND json_extract(payload,'$.run_id')='run-obs'`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("expected run.observation-error event for final failed monitor.observe()")
	}
}

func TestAnAdapterFaultEndsTheRunWhenTheWorkerGroupIsAlreadyGone(t *testing.T) {
	var sent []int
	restore := procgroup.SwapKillForTest(func(pid int, sig syscall.Signal) error {
		sent = append(sent, pid)
		return syscall.ESRCH // the group vanished before the signal
	})
	defer restore()
	s, root := leaseFixture(t)
	script := `printf '{"kind":"not-parked","call_id":"toolu_1","session_id":"sess-1","run_id":"run-gone"}' > "$YOLO_DURABLE_DIR/adapter-fault.json"; sleep 2`
	_, err := run.Exec(context.Background(), s, run.Request{RunID: "run-gone", LaneID: "lane-gone", Backend: "fixture", Command: []string{"/bin/sh", "-c", script}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if got := statusRun(t, s, "run-gone"); got.EndCause != run.EndAdapterFault || got.State != run.StateExited {
		t.Fatalf("cause %q state %q, want adapter-fault, exited", got.EndCause, got.State)
	}
	if len(sent) == 0 || sent[0] >= 0 {
		t.Fatalf("signals %v, want the group signaled through the helper", sent)
	}
}
