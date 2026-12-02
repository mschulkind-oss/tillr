package storelog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLoopPassTimerStepsAreSeparateFromPhases(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	pt := NewLoopPassTimer(func() time.Time { return now })
	if pt.Steps() != nil {
		t.Fatalf("Steps before any step = %v, want nil", pt.Steps())
	}
	endPhase := pt.StartPhase("drain_completions")
	endWait := pt.StartStep("collect_lock_wait")
	now = now.Add(3 * time.Second)
	endWait()
	endWalk := pt.StartStep("collect_walk")
	now = now.Add(2 * time.Second)
	endWalk()
	endPhase()

	steps := pt.Steps()
	if steps["collect_lock_wait"] != 3000 || steps["collect_walk"] != 2000 {
		t.Fatalf("steps = %v, want lock wait 3000 and walk 2000", steps)
	}
	_, wall, phases := pt.Finish()
	var sum int64
	for _, ms := range phases {
		sum += ms
	}
	if sum != wall || phases["drain_completions"] != 5000 {
		t.Fatalf("phases = %v wall = %d: steps must not disturb the phase invariant", phases, wall)
	}
	if _, ok := phases["collect_walk"]; ok {
		t.Fatalf("a step leaked into phases_ms: %v", phases)
	}
}

func TestLoopPassTimerNilStepIsNoop(t *testing.T) {
	t.Parallel()
	var pt *LoopPassTimer
	pt.StartStep("x")()
	if pt.Steps() != nil {
		t.Fatal("nil timer reported steps")
	}
}

func TestSlowestStepNamesTheStepInsideDrainCompletions(t *testing.T) {
	t.Parallel()
	phases := map[string]int64{"drain_completions": 627918, "plan": 3516, "apply_plans": 161}
	steps := map[string]int64{"finish_run_step": 627918, "take_completion": 236, "signal_gc_collect": 0}
	if name, ms := SlowestStep(phases, steps); name != "finish_run_step" || ms != 627918 {
		t.Fatalf("SlowestStep = %q, %d; want finish_run_step, 627918", name, ms)
	}
	if name, ms := SlowestStep(map[string]int64{"plan": 3455, "other": 8}, nil); name != "plan" || ms != 3455 {
		t.Fatalf("SlowestStep without steps = %q, %d; want plan, 3455", name, ms)
	}
	if name, ms := SlowestStep(map[string]int64{"plan": 0}, nil); name != "" || ms != 0 {
		t.Fatalf("SlowestStep of an idle pass = %q, %d; want none", name, ms)
	}
}

func TestLoopPassFactSerializesWriteBytesIncludingZero(t *testing.T) {
	t.Parallel()
	zeroBody, err := json.Marshal(LoopPassFact{
		SessionID: "sess",
		WallMS:    1,
		PhasesMS:  map[string]int64{LoopPassRemainderPhase: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(zeroBody), `"write_bytes":0`) {
		t.Fatalf("zero WriteBytes omitted from JSON: %s", zeroBody)
	}

	nonZeroBody, err := json.Marshal(LoopPassFact{
		SessionID:  "sess",
		WallMS:     1,
		PhasesMS:   map[string]int64{LoopPassRemainderPhase: 1},
		WriteBytes: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(nonZeroBody), `"write_bytes":4096`) {
		t.Fatalf("WriteBytes missing from JSON: %s", nonZeroBody)
	}
}

func TestLoopPassTimerWriteBytesDelta(t *testing.T) {
	t.Parallel()
	var nilTimer *LoopPassTimer
	if got := nilTimer.WriteBytesDelta(); got != 0 {
		t.Fatalf("nil timer WriteBytesDelta = %d, want 0", got)
	}

	reading := int64(1024)
	pt := newLoopPassTimer(nil, func() int64 { return reading })
	reading = 5120
	if got := pt.WriteBytesDelta(); got != 4096 {
		t.Fatalf("WriteBytesDelta = %d, want 4096", got)
	}
	reading = 512 // clamped to zero on negative delta
	if got := pt.WriteBytesDelta(); got != 0 {
		t.Fatalf("clamped WriteBytesDelta = %d, want 0", got)
	}
}

func TestRecordLoopPassRecordsWriteBytesAndZeroWithoutTimer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	if _, ok := RecordLoopPass(ctx, LoopPassParams{
		StorePath: storePath,
		SessionID: "sess-bytes",
		Now:       func() time.Time { return t0 },
	}); !ok {
		t.Fatal("first RecordLoopPass returned false")
	}

	reading := int64(1000)
	now := t0.Add(LoopPassInterval)
	pt := newLoopPassTimer(func() time.Time { return now }, func() int64 { return reading })
	reading = 9192
	if _, ok := RecordLoopPass(ctx, LoopPassParams{
		StorePath:      storePath,
		SessionID:      "sess-bytes",
		Initialized:    true,
		LastLoopPassAt: t0,
		Timer:          pt,
	}); !ok {
		t.Fatal("second RecordLoopPass returned false")
	}

	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var events []event.Event
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		events, err = r.EventsOfKind(0, LoopPassKind)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	if !strings.Contains(string(events[0].Payload), `"write_bytes":0`) {
		t.Fatalf("first event payload = %s, want write_bytes:0", events[0].Payload)
	}
	var second LoopPassFact
	if err := json.Unmarshal(events[1].Payload, &second); err != nil {
		t.Fatal(err)
	}
	if second.WriteBytes != 8192 {
		t.Fatalf("second event WriteBytes = %d, want 8192", second.WriteBytes)
	}
}
