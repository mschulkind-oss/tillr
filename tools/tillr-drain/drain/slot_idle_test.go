package drain

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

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

	rd, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var kind, raw string
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT kind, payload FROM events WHERE kind IN (?, ?) ORDER BY seq DESC LIMIT 1`, SlotIdleKind, SlotIdleClearedKind).Scan(&kind, &raw)
	}); err != nil {
		t.Fatal(err)
	}
	if kind != SlotIdleKind {
		t.Fatalf("latest event kind = %q, want %q", kind, SlotIdleKind)
	}
	var fact SlotIdleFact
	if err := json.Unmarshal([]byte(raw), &fact); err != nil {
		t.Fatal(err)
	}
	if fact.FreeSlots != 2 || fact.SlotLimit != 2 || fact.ActiveSlots != 0 || len(fact.ReadyItems) != 1 || fact.ReadyItems[0] != "item-ready" {
		t.Fatalf("SlotIdleFact = %+v, want free=2 limit=2 active=0 ready=[item-ready]", fact)
	}

	// Now clear when no ready item waits.
	if err := l.observeSlotIdle(ctx, nil, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT kind FROM events WHERE kind IN (?, ?) ORDER BY seq DESC LIMIT 1`, SlotIdleKind, SlotIdleClearedKind).Scan(&kind)
	}); err != nil {
		t.Fatal(err)
	}
	if kind != SlotIdleClearedKind {
		t.Fatalf("latest event kind after clear = %q, want %q", kind, SlotIdleClearedKind)
	}
}
