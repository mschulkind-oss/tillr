package forwardprogress

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func event(kind string, atMS int64) []byte {
	return []byte(fmt.Sprintf(`{"type":%q,"timestamp":%d,"message":{"role":"assistant"}}`, kind, atMS))
}

func TestHeartbeatAndPollDoNotAdvanceLastProgress(t *testing.T) {
	clock := NewClock()
	clock.Observe(event("request_start", 1_000))
	before := clock.Snapshot()
	for _, line := range [][]byte{
		[]byte(`{"type":"heartbeat","timestamp":9000}`),
		[]byte(`{"type":"message_end","timestamp":9500,"message":{"role":"user"}}`),
		[]byte(`{"type":"message_end","timestamp":9600,"message":{"role":"toolResult"}}`),
		[]byte(`{"type":"status_poll","timestamp":10000}`),
		[]byte(`{"type":"proc","timestamp":11000}`),
		[]byte("heartbeat"),
	} {
		if clock.Observe(line) {
			t.Fatalf("operational line advanced clock: %s", line)
		}
	}
	after := clock.Snapshot()
	if !sameSnapshot(before, after) {
		t.Fatalf("heartbeat/poll changed snapshot: before=%+v after=%+v", before, after)
	}
}

func TestMessageStartChangesPhaseWithoutInventingProgress(t *testing.T) {
	clock := NewClock()
	clock.Observe(event("request_start", 1_000))
	before := clock.Snapshot()
	clock.Observe([]byte(`{"type":"message_start","timestamp":2000,"message":{"role":"assistant"}}`))
	after := clock.Snapshot()
	if after.Phase != "streaming" {
		t.Fatalf("message start phase = %q, want streaming", after.Phase)
	}
	if stringValue(after.LastProgressAt) != stringValue(before.LastProgressAt) {
		t.Fatalf("message start advanced last progress: before %v after %v", before.LastProgressAt, after.LastProgressAt)
	}
}

func TestNativeRequestAndToolEventsAdvanceLastProgress(t *testing.T) {
	clock := NewClock()
	steps := []struct {
		kind  string
		ms    int64
		phase string
	}{
		{kind: "request_start", ms: 1_000, phase: "waiting"},
		{kind: "message_update", ms: 2_000, phase: "streaming"},
		{kind: "tool_execution_start", ms: 3_000, phase: "tool"},
		{kind: "tool_execution_update", ms: 4_000, phase: "tool"},
		{kind: "tool_execution_end", ms: 5_000, phase: "waiting"},
	}
	for _, step := range steps {
		if !clock.Observe(event(step.kind, step.ms)) {
			t.Fatalf("%s did not advance clock", step.kind)
		}
		got := clock.Snapshot()
		want := time.UnixMilli(step.ms).UTC().Format(time.RFC3339Nano)
		if got.LastProgressAt == nil || *got.LastProgressAt != want {
			t.Errorf("%s last progress = %v, want %s", step.kind, got.LastProgressAt, want)
		}
		if got.Phase != step.phase {
			t.Errorf("%s phase = %q, want %q", step.kind, got.Phase, step.phase)
		}
	}
	got := clock.Snapshot()
	request := time.UnixMilli(1_000).UTC().Format(time.RFC3339Nano)
	if got.CurrentRequestAt == nil || *got.CurrentRequestAt != request || got.LastRequestAt == nil || *got.LastRequestAt != request {
		t.Fatalf("request clocks = current %v last %v, want %s", got.CurrentRequestAt, got.LastRequestAt, request)
	}
}

func TestMissingEvidenceReportsNoAge(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(logPath, []byte("heartbeat\n{\"type\":\"status_poll\",\"timestamp\":99}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, ok := ReadLog(logPath)
	if ok || snapshot.HasEvidence() {
		t.Fatalf("operational-only log produced evidence: %+v, %v", snapshot, ok)
	}
	if cell := FormatCell(snapshot, time.UnixMilli(100_000)); cell != "" {
		t.Fatalf("missing evidence cell = %q, want empty", cell)
	}

	clock := NewClock()
	clock.Observe([]byte(`{"type":"request_start"}`))
	cell := FormatCell(clock.Snapshot(), time.UnixMilli(100_000))
	if cell[:5] != "     " {
		t.Fatalf("timestamp-less native event invented age: %q", cell)
	}
}

func TestSidecarIsTheBoundedProjectionSource(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	at := "2026-12-24T12:00:03Z"
	want := Snapshot{LastProgressAt: &at, Phase: "streaming"}
	if err := WriteSidecar(logPath, want); err != nil {
		t.Fatal(err)
	}
	got, ok := ReadLog(logPath)
	if !ok || !sameSnapshot(got, want) {
		t.Fatalf("ReadLog = %+v, %v, want %+v", got, ok, want)
	}
	cell := FormatCell(got, time.Date(2026, 12, 24, 12, 0, 6, 0, time.UTC))
	if cell != "   3s streaming" {
		t.Fatalf("cell = %q", cell)
	}
}
