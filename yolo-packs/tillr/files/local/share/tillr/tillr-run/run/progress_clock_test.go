package run

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/forwardprogress"
)

func TestSettledMonitorPublishesOnlyNativeProgressEvents(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	write := func(text string) {
		t.Helper()
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(text + "\n"); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	m := settledMonitor{log: logPath}
	write(`{"type":"heartbeat","timestamp":1000}`)
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := forwardprogress.LoadSidecar(logPath); err != nil || ok {
		t.Fatalf("heartbeat produced snapshot: ok=%v err=%v", ok, err)
	}

	write(`{"type":"request_start","timestamp":2000}`)
	write(`{"type":"status_poll","timestamp":9000}`)
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	got, ok, err := forwardprogress.LoadSidecar(logPath)
	if err != nil || !ok {
		t.Fatalf("native snapshot: ok=%v err=%v", ok, err)
	}
	if got.LastProgressAt == nil || *got.LastProgressAt != "1970-01-01T00:00:02Z" {
		t.Fatalf("last progress advanced by poll: %v", got.LastProgressAt)
	}

	write(`{"type":"tool_execution_start","toolName":"read","args":{"path":"secret-command-argument"}}`)
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	got, _, _ = forwardprogress.LoadSidecar(logPath)
	if got.LastProgressAt == nil || *got.LastProgressAt == "1970-01-01T00:00:02Z" || got.Phase != "tool" {
		t.Fatalf("tool event did not update bounded snapshot: %+v", got)
	}
	raw, err := os.ReadFile(forwardprogress.SidecarPath(logPath))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" || containsAny(string(raw), "secret-command-argument", "read") {
		t.Fatalf("snapshot leaked event content: %s", raw)
	}
}

func containsAny(s string, values ...string) bool {
	for _, value := range values {
		if len(value) > 0 && strings.Contains(s, value) {
			return true
		}
	}
	return false
}

func TestSettledMonitorWritesProgressOncePerObservePass(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	var stream strings.Builder
	for i := 1; i <= 50; i++ {
		fmt.Fprintf(&stream, `{"type":"message_update","timestamp":%d,"message":{"role":"assistant"}}`+"\n", i*1000)
	}
	if err := os.WriteFile(logPath, []byte(stream.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var writes []forwardprogress.Snapshot
	failNext := true
	m := settledMonitor{log: logPath, writeProgress: func(_ string, s forwardprogress.Snapshot) error {
		writes = append(writes, s)
		if failNext {
			failNext = false
			return errors.New("disk full")
		}
		return nil
	}}
	// Pass 1 fails to publish, pass 2 retries it, and pass 3 has nothing left to write.
	for pass, want := range []int{1, 2, 2} {
		if err := m.observe(); err != nil {
			t.Fatal(err)
		}
		if len(writes) != want {
			t.Fatalf("writes after pass %d = %d, want %d", pass+1, len(writes), want)
		}
	}
	for _, s := range writes {
		if s.LastProgressAt == nil || *s.LastProgressAt != "1970-01-01T00:00:50Z" {
			t.Fatalf("published snapshot = %+v, want the pass's last event", s)
		}
	}
}
