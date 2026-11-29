package run_test

import (
	"context"
	"path/filepath"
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
