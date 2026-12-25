package storelog

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordSlotIdleTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	base := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	fact := SlotIdleFact{FreeSlots: 1, ActiveSlots: 1, SlotLimit: 2, ReadyItems: []string{"item-a"}, Reasons: []string{"worktree-bound"}}

	// Not idle initially -> writes nothing.
	wrote, err := RecordSlotIdle(ctx, storePath, "sess-1", false, fact, base)
	if err != nil || wrote {
		t.Fatalf("initial not-idle = (%v, %v), want (false, nil)", wrote, err)
	}

	// Transition to idle -> writes drain.slot-idle.
	wrote, err = RecordSlotIdle(ctx, storePath, "sess-1", true, fact, base.Add(10*time.Second))
	if err != nil || !wrote {
		t.Fatalf("transition to idle = (%v, %v), want (true, nil)", wrote, err)
	}

	// Still idle -> writes nothing.
	wrote, err = RecordSlotIdle(ctx, storePath, "sess-1", true, fact, base.Add(20*time.Second))
	if err != nil || wrote {
		t.Fatalf("steady idle = (%v, %v), want (false, nil)", wrote, err)
	}

	// Transition to not-idle -> writes drain.slot-idle-cleared.
	wrote, err = RecordSlotIdle(ctx, storePath, "sess-1", false, SlotIdleFact{FreeSlots: 0, ActiveSlots: 2, SlotLimit: 2}, base.Add(30*time.Second))
	if err != nil || !wrote {
		t.Fatalf("transition to cleared = (%v, %v), want (true, nil)", wrote, err)
	}

	// Verify the sample sequence lives in telemetry.db.
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadWindow(ctx, 0, base.Add(time.Minute).UnixMilli(), SlotIdleKind, SlotIdleClearedKind)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 || samples[0].Kind != SlotIdleKind || samples[1].Kind != SlotIdleClearedKind {
		t.Fatalf("telemetry slot-idle samples = %+v, want [%s %s]", samples, SlotIdleKind, SlotIdleClearedKind)
	}

	// Negative: state.db received no slot-idle events.
	rd, err := store.OpenRead(ctx, storePath)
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
