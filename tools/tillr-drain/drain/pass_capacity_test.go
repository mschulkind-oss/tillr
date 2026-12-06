package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr/store"
)

func readCapacityEvents(t *testing.T, storePath string) []capacity.Summary {
	t.Helper()
	rs, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer rs.Close()
	var out []capacity.Summary
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq ASC`, capacity.EventKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var s capacity.Summary
			if err := json.Unmarshal([]byte(raw), &s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("readCapacityEvents: %v", err)
	}
	return out
}

func TestPassEmitsDrainCapacityOnlyOnChange(t *testing.T) {
	f, l := passFixture(t)
	l.cfg.Lanes = []string{"lane-1", "lane-2"}

	var result LoopResult
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != StopQueueDrained {
		t.Fatalf("first idle pass = (%q, %v), want (%q, nil)", stop, err, StopQueueDrained)
	}
	events := readCapacityEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("after first pass: got %d drain.capacity events, want 1", len(events))
	}
	if events[0].LaneCap != 2 || events[0].ActiveOrdinary != 0 || events[0].IdleReasons[capacity.ReasonNoEligibleWork] != 2 {
		t.Fatalf("first capacity summary = %+v, want lane_cap=2 active_ordinary=0 no_eligible_work=2", events[0])
	}

	// Second identical idle pass must suppress duplicate drain.capacity event.
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != StopQueueDrained {
		t.Fatalf("second idle pass = (%q, %v), want (%q, nil)", stop, err, StopQueueDrained)
	}
	events = readCapacityEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("after repeat idle pass: got %d drain.capacity events, want 1", len(events))
	}

	// Adding a blocked item changes idle_reasons, so the next pass emits a new event.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-blocked','Blocked item','in-queue',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-blocked'`)
		return err
	})
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != StopQueueDrained {
		t.Fatalf("blocked-item pass = (%q, %v), want (%q, nil)", stop, err, StopQueueDrained)
	}
	events = readCapacityEvents(t, f.storePath)
	if len(events) != 2 {
		t.Fatalf("after blocked-item pass: got %d drain.capacity events, want 2", len(events))
	}
	if events[1].IdleReasons[capacity.ReasonDependencyWait] != 1 || events[1].IdleReasons[capacity.ReasonNoEligibleWork] != 1 {
		t.Fatalf("second capacity summary = %+v, want dependency_wait=1 no_eligible_work=1", events[1])
	}
}
