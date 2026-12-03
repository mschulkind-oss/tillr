package statepartition

import "fmt"

// The buckets. Every item is in exactly one.
const (
	BucketTerminal = "terminal"
	BucketActive   = "active"
	BucketSettling = "settling"
	BucketHeld     = "held"
	BucketReady    = "ready"
	BucketNotReady = "not-ready"
	BucketInvalid  = "invalid-tuple"
)

// Buckets lists the buckets in precedence order.
var Buckets = []string{BucketInvalid, BucketTerminal, BucketActive, BucketSettling, BucketHeld, BucketReady, BucketNotReady}

// Placement is one item's bucket, the structured reason, and the rows that show it.
type Placement struct {
	ItemID   string   `json:"item_id"`
	Bucket   string   `json:"bucket"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

// Partition is the placements for every item in a snapshot, with the faults behind any
// invalid-tuple placement.
type Partition struct {
	Placements []Placement `json:"placements"`
	Faults     []Fault     `json:"faults"`
}

// Of answers the bucket for item id, or "" when the item is not in the snapshot.
func (p Partition) Of(id string) string {
	for _, pl := range p.Placements {
		if pl.ItemID == id {
			return pl.Bucket
		}
	}
	return ""
}

// PartitionOf places every item of s in exactly one bucket. Precedence: a flagged item is
// invalid-tuple; then terminal; a running attempt is active; a checkout or landing claim
// with nothing running is settling; a blocked or paused item or an active hold is held; an
// item with an unfinished blocker is not-ready; an in-queue item is ready; anything else is
// not-ready.
func PartitionOf(s Snapshot) Partition {
	faults := Reconcile(s)
	bad := map[string]Fault{}
	for _, f := range faults {
		if f.ItemID != "" {
			if _, ok := bad[f.ItemID]; !ok {
				bad[f.ItemID] = f
			}
		}
		for _, id := range f.ItemIDs {
			if id != "" {
				if _, ok := bad[id]; !ok {
					bad[id] = f
				}
			}
		}
	}
	state := map[string]string{}
	for id, st := range s.BlockerStates {
		state[id] = st
	}
	for _, it := range s.Items {
		state[it.ItemID] = it.State
	}
	running := map[string][]string{}
	for _, r := range s.Runs {
		running[r.ItemID] = append(running[r.ItemID], "runs:"+r.RunID)
	}
	for _, a := range s.Attempts {
		running[a.ItemID] = append(running[a.ItemID], fmt.Sprintf("node_runs:%s/%d", a.ItemID, a.Attempt))
	}
	checkout := map[string][]string{}
	for _, c := range s.Checkouts {
		checkout[c.ItemID] = append(checkout[c.ItemID], "lanes:"+c.LaneID)
	}
	holds := map[string]string{}
	for _, h := range s.Holds {
		holds[h.ItemID] = "holds:" + h.HoldID
	}
	out := Partition{Faults: faults}
	for _, it := range s.Items {
		place := func(bucket, reason string, evidence ...string) {
			out.Placements = append(out.Placements, Placement{ItemID: it.ItemID, Bucket: bucket, Reason: reason, Evidence: append([]string{"items:" + it.ItemID}, evidence...)})
		}
		switch f, flagged := bad[it.ItemID]; {
		case flagged:
			ev := f.Evidence
			if len(ev) > 0 && ev[0] == "items:"+it.ItemID {
				ev = ev[1:]
			}
			place(BucketInvalid, f.Kind, ev...)
		case terminalStates[it.State]:
			place(BucketTerminal, "item state "+it.State)
		case len(running[it.ItemID]) > 0:
			place(BucketActive, "attempt running", running[it.ItemID]...)
		case len(checkout[it.ItemID]) > 0:
			place(BucketSettling, "checkout leased with no attempt running", checkout[it.ItemID]...)
		case s.Claims[it.ItemID] != "":
			place(BucketSettling, "landing claim publishing", "landing_claims:"+s.Claims[it.ItemID])
		case heldState(it.State):
			place(BucketHeld, "item state "+it.State)
		case holds[it.ItemID] != "":
			place(BucketHeld, "active hold", holds[it.ItemID])
		default:
			var waiting []string
			for _, by := range s.Blockers[it.ItemID] {
				if !terminalStates[state[by]] {
					waiting = append(waiting, "items:"+by)
				}
			}
			switch {
			case len(waiting) > 0:
				place(BucketNotReady, "waiting on an unfinished blocker", waiting...)
			case it.State == "in-queue":
				place(BucketReady, "queued with no unfinished blocker")
			default:
				place(BucketNotReady, "item state "+it.State)
			}
		}
	}
	return out
}

// PartitionSnapshot reads one snapshot through r and places every item in it. It writes
// nothing; pass a reader from one read transaction for a consistent view.
func PartitionSnapshot(r Reader) (Partition, error) {
	s, err := ReadSnapshot(r)
	if err != nil {
		return Partition{}, err
	}
	return PartitionOf(s), nil
}

// PartitionSnapshotForItems reads a scoped snapshot for itemIDs without scanning finished
// history.
func PartitionSnapshotForItems(r Reader, itemIDs []string) (Partition, error) {
	s, err := ReadSnapshotForItems(r, itemIDs)
	if err != nil {
		return Partition{}, err
	}
	return PartitionOf(s), nil
}
