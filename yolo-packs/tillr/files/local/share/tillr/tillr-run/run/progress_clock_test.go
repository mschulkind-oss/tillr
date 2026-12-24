package run

import (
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
