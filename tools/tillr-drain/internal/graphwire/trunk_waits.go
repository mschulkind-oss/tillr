package graphwire

import (
	"context"
	"sort"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// TrunkWaits is the trunk state the waiting rule reads from graphstore for one candidate.
type TrunkWaits struct {
	// Reds are the active red trunk checks: the latest trunk-red fact per check is still red,
	// the check is not disabled, and no trunk-green proof for the trunk ref was proved after
	// the red opened. Sorted by check id.
	Reds []graphstore.TrunkRedFact
	// Disabled names checks a trunk-check-disabled fact disables.
	Disabled map[string]bool
	// Released names checks the owner released for this item (owner-release, matched on item and check).
	Released map[string]bool
	// Cleared names checks with a trunk-red record that is no longer active (cleared, or
	// superseded by a later green proof). The waiting rule never holds on these.
	Cleared map[string]bool
}

// Excluded reports the checks the waiting rule must drop from every source: disabled,
// released for this item, or cleared by a later proof.
func (w TrunkWaits) Excluded() map[string]bool {
	out := map[string]bool{}
	for c := range w.Disabled {
		out[c] = true
	}
	for c := range w.Released {
		out[c] = true
	}
	for c := range w.Cleared {
		out[c] = true
	}
	return out
}

// RemedyItems maps each active red check to the mechanic item linked to it ("" when none).
func (w TrunkWaits) RemedyItems() map[string]string {
	out := make(map[string]string, len(w.Reds))
	for _, r := range w.Reds {
		out[r.CheckID] = r.RemedyItemID
	}
	return out
}

// ReadTrunkWaits reads the trunk facts for itemID and trunkRef from the drain's store.
func (w Writer) ReadTrunkWaits(ctx context.Context, itemID, trunkRef string) (TrunkWaits, error) {
	q, err := w.ReadQueue(ctx)
	if err != nil {
		return TrunkWaits{}, err
	}
	return TrunkWaitsFrom(q.Facts, itemID, trunkRef)
}

// TrunkWaitsFrom derives TrunkWaits from fact records. It is pure so the rule can be tested
// without a store.
func TrunkWaitsFrom(facts []graphstore.Fact, itemID, trunkRef string) (TrunkWaits, error) {
	reds, err := graphstore.TrunkRedFacts(facts)
	if err != nil {
		return TrunkWaits{}, err
	}
	greens, err := graphstore.TrunkGreenFacts(facts)
	if err != nil {
		return TrunkWaits{}, err
	}
	disabledFacts, err := graphstore.TrunkCheckDisabledFacts(facts)
	if err != nil {
		return TrunkWaits{}, err
	}
	releases, err := graphstore.OwnerReleaseFacts(facts)
	if err != nil {
		return TrunkWaits{}, err
	}
	out := TrunkWaits{Disabled: map[string]bool{}, Released: map[string]bool{}, Cleared: map[string]bool{}}
	for c, d := range disabledFacts {
		if d.Disabled {
			out.Disabled[c] = true
		}
	}
	for _, r := range releases {
		if r.ItemID == itemID {
			out.Released[r.CheckID] = true
		}
	}
	// The latest trunk-red record per check is the one that counts: a clear is a later record.
	latest := map[string]graphstore.TrunkRedFact{}
	for _, r := range reds {
		cur, ok := latest[r.CheckID]
		if !ok || redSeq(r) >= redSeq(cur) {
			latest[r.CheckID] = r
		}
	}
	green, hasGreen := greens[trunkRef]
	for check, r := range latest {
		superseded := hasGreen && green.ProvedSeq > r.OpenedSeq
		if r.Status != graphstore.TrunkRedStatusRed || superseded {
			out.Cleared[check] = true
			continue
		}
		if out.Disabled[check] {
			continue
		}
		out.Reds = append(out.Reds, r)
	}
	sort.Slice(out.Reds, func(i, j int) bool { return out.Reds[i].CheckID < out.Reds[j].CheckID })
	return out, nil
}

func redSeq(r graphstore.TrunkRedFact) int64 {
	if r.ClearedSeq > r.OpenedSeq {
		return r.ClearedSeq
	}
	return r.OpenedSeq
}

// RedChecksForCandidate returns the Facts.RedChecks map for a candidate whose changed paths
// are paths: each active red check the candidate changes an input of, mapped to its mechanic
// (or the default mover when no mechanic is linked). Released, disabled, cleared, and
// unaffected checks are left out.
func (w Writer) RedChecksForCandidate(ctx context.Context, itemID, trunkRef string, paths []string) (map[string]string, error) {
	waits, err := w.ReadTrunkWaits(ctx, itemID, trunkRef)
	if err != nil {
		return nil, err
	}
	return graphpolicy.RedChecksFor(waits.Reds, waits.Disabled, waits.Released, paths), nil
}
