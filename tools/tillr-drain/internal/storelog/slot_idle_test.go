package storelog

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordSlotIdleTransitions(t *testing.T) {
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
	wrote, err := RecordSlotIdle(ctx, storePath, "sess-1", true, nil, false, fact, base)
	if err != nil || wrote {
		t.Fatalf("initial not-idle = (%v, %v), want (false, nil)", wrote, err)
	}

	// Transition to idle -> writes drain.slot-idle.
	wrote, err = RecordSlotIdle(ctx, storePath, "sess-1", true, nil, true, fact, base.Add(10*time.Second))
	if err != nil || !wrote {
		t.Fatalf("transition to idle = (%v, %v), want (true, nil)", wrote, err)
	}

	// Still idle -> writes nothing.
	wrote, err = RecordSlotIdle(ctx, storePath, "sess-1", true, nil, true, fact, base.Add(20*time.Second))
	if err != nil || wrote {
		t.Fatalf("steady idle = (%v, %v), want (false, nil)", wrote, err)
	}

	// Transition to not-idle -> writes drain.slot-idle-cleared.
	wrote, err = RecordSlotIdle(ctx, storePath, "sess-1", true, nil, false, SlotIdleFact{FreeSlots: 0, ActiveSlots: 2, SlotLimit: 2}, base.Add(30*time.Second))
	if err != nil || !wrote {
		t.Fatalf("transition to cleared = (%v, %v), want (true, nil)", wrote, err)
	}

	// Verify event sequence.
	rd, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var kinds []string
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind FROM events WHERE kind IN (?, ?) ORDER BY seq`, SlotIdleKind, SlotIdleClearedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			kinds = append(kinds, k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 2 || kinds[0] != SlotIdleKind || kinds[1] != SlotIdleClearedKind {
		t.Fatalf("slot-idle events = %v, want [%s %s]", kinds, SlotIdleKind, SlotIdleClearedKind)
	}
}
