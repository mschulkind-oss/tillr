package drain

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

// latestSlotIdleSample reads the newest slot-idle sample from telemetry.db beside storePath.
func latestSlotIdleSample(t *testing.T, ctx context.Context, storePath string) telemetrydb.Sample {
	t.Helper()
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadWindow(ctx, 0, math.MaxInt64, SlotIdleKind, SlotIdleClearedKind)
	if err != nil || len(samples) == 0 {
		t.Fatalf("slot-idle samples = (%d, %v), want at least one", len(samples), err)
	}
	return samples[len(samples)-1]
}

func TestObserveSlotIdleUsesWorkerSlotAccounting(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ready")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	// 0 active ordinary agents (limit 2 -> 2 free slots), 1 ready item waiting in queued position.
	waitingPlan := plannedApplication{
		decision: Decision{
			ItemID:   "item-ready",
			Action:   ActionHold,
			Reason:   ReasonWorktreeBound,
			Position: "queued",
		},
	}
	if err := l.observeSlotIdle(ctx, []plannedApplication{waitingPlan}, at); err != nil {
		t.Fatal(err)
	}

	sample := latestSlotIdleSample(t, ctx, f.storePath)
	if sample.Kind != SlotIdleKind {
		t.Fatalf("latest sample kind = %q, want %q", sample.Kind, SlotIdleKind)
	}
	var fact SlotIdleFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.FreeSlots != 2 || fact.SlotLimit != 2 || fact.ActiveSlots != 0 || len(fact.ReadyItems) != 1 || fact.ReadyItems[0] != "item-ready" {
		t.Fatalf("SlotIdleFact = %+v, want free=2 limit=2 active=0 ready=[item-ready]", fact)
	}

	// Now clear when no ready item waits.
	if err := l.observeSlotIdle(ctx, nil, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if kind := latestSlotIdleSample(t, ctx, f.storePath).Kind; kind != SlotIdleClearedKind {
		t.Fatalf("latest sample kind after clear = %q, want %q", kind, SlotIdleClearedKind)
	}

	// Negative: no slot-idle event reached state.db.
	rd, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var n int
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind IN (?, ?)`, SlotIdleKind, SlotIdleClearedKind).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("state.db slot-idle events = %d, want 0", n)
	}
}

func TestObserveSlotIdleRespectsAIMDEffectiveLimit(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ready")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	ctrl := aimd.NewController(aimd.DefaultConfig())
	ctrl.UpdateWithFloor(at, 1, 1, aimd.Signals{})
	l.scale.mu.Lock()
	l.scale.aimd = ctrl
	l.scale.mu.Unlock()

	waitingPlan := plannedApplication{
		decision: Decision{
			ItemID:   "item-ready",
			Action:   ActionHold,
			Reason:   ReasonAgentLimit,
			Position: "queued",
		},
	}
	if err := l.observeSlotIdle(ctx, []plannedApplication{waitingPlan}, at); err != nil {
		t.Fatal(err)
	}
	sample := latestSlotIdleSample(t, ctx, f.storePath)
	if sample.Kind != SlotIdleKind {
		t.Fatalf("latest sample kind = %q, want %q", sample.Kind, SlotIdleKind)
	}
	var fact SlotIdleFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.SlotLimit != 1 || fact.FreeSlots != 1 {
		t.Fatalf("SlotIdleFact under AIMD target=1 = %+v, want SlotLimit=1 FreeSlots=1 (not ceiling 4)", fact)
	}

	// When AIMD backs off to 0 (matching 0 active slots), observeSlotIdle must clear instead of alerting.
	zeroFloor := 0
	l.scale.minLanes.Store(&zeroFloor)
	ctrl.UpdateWithFloor(at.Add(time.Minute), 0, 0, aimd.Signals{})
	if err := l.observeSlotIdle(ctx, []plannedApplication{waitingPlan}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	cleared := latestSlotIdleSample(t, ctx, f.storePath)
	if cleared.Kind != SlotIdleClearedKind {
		t.Fatalf("latest sample kind when AIMD=0 = %q, want %q", cleared.Kind, SlotIdleClearedKind)
	}
	var clearedFact SlotIdleFact
	if err := json.Unmarshal(cleared.Payload, &clearedFact); err != nil {
		t.Fatal(err)
	}
	if clearedFact.SlotLimit != 0 || clearedFact.FreeSlots != 0 {
		t.Fatalf("cleared SlotIdleFact = %+v, want SlotLimit=0 FreeSlots=0", clearedFact)
	}
}
