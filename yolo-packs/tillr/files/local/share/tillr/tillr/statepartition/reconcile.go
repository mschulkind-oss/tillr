package statepartition

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The scopes of a reconciliation fault (OQ-TSM3 Option B).
const (
	ScopeItem   = "item"
	ScopeShared = "shared"
)

// The kinds of contradictory tuple.
const (
	FaultBlockedRunning              = "blocked-with-running-attempt"
	FaultBlockedLeased               = "blocked-with-leased-checkout"
	FaultLandedNoReceipt             = "landed-without-final-receipt"
	FaultFinalReceiptOpen            = "final-receipt-on-open-item"
	FaultHoldViolatedByRun           = "hold-violated-by-newer-attempt"
	FaultCrossItemLeaseCollision     = "cross-item-lease-collision"
	FaultTrunkProofContradiction     = "trunk-proof-contradiction"
	FaultBackendClosureContradiction = "backend-closure-contradiction"
	itemLanded                       = "landed"
	receiptLanded                    = "landed"
	receiptFinal                     = "final"
	stateBlocked, statePaused        = "blocked", "paused"
)

// Fault is one contradictory tuple: what kind, its blast-radius scope, of which item(s),
// why, and the rows that show it.
type Fault struct {
	Kind     string   `json:"kind"`
	Scope    string   `json:"scope"`
	ItemID   string   `json:"item_id"`
	ItemIDs  []string `json:"item_ids,omitempty"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

var openStates = map[string]bool{"open": true, "running": true, "in-queue": true, "in-progress": true, "not-started": true}

// terminalStates are the item states that end an item.
var terminalStates = map[string]bool{"landed": true, "resolved-elsewhere": true, "closed": true, "completed": true}

func heldState(s string) bool { return s == stateBlocked || s == statePaused }

func isAwaitingConflictRun(s Snapshot, itemID, runID string) bool {
	return runID != "" && s.AwaitingConflictRuns[itemID] == runID
}

// isLiveSplitClosingRun reports whether runID is a split-closing-check run (closing-<parent>-<seq>
// or closing-extend-<parent>-<seq>) on a blocked split parent. A split parent stays blocked while
// its closing check runs, so that run is not a blocked-with-running-attempt contradiction.
func isLiveSplitClosingRun(s Snapshot, itemID string, itemState map[string]string, runID string) bool {
	if runID == "" || itemState[itemID] != stateBlocked || len(s.SplitRequiredParts[itemID]) == 0 {
		return false
	}
	return strings.HasPrefix(runID, "closing-"+itemID+"-") || strings.HasPrefix(runID, "closing-extend-"+itemID+"-")
}

// Reconcile answers the contradictory tuples in s, ordered by item and kind. It passes the
// legitimate in-flight shapes: a worker running on an open item, a candidate awaiting verify
// (a retained checkout), an early landing on an open item, a restart examination (a
// retained checkout on a held item), and an active conflict-resolution run (conflict-answer
// or conflict-design, recorded by item.conflict with status="awaiting" and matching
// design_run_id) on a blocked item. Any other live lease or running attempt on a blocked or
// paused item contradicts it.
func Reconcile(s Snapshot) []Fault {
	var out []Fault
	itemState := map[string]string{}
	for id, st := range s.SplitPartStates {
		itemState[id] = st
	}
	for _, it := range s.Items {
		itemState[it.ItemID] = it.State
	}
	runs := map[string][]string{}
	for _, r := range s.Runs {
		if itemState[r.ItemID] == stateBlocked && (isAwaitingConflictRun(s, r.ItemID, r.RunID) || isAwaitingConflictRun(s, r.ItemID, r.ReadOnlyGroup)) {
			continue
		}
		if isLiveSplitClosingRun(s, r.ItemID, itemState, r.RunID) {
			continue
		}
		runs[r.ItemID] = append(runs[r.ItemID], fmt.Sprintf("runs:%s", r.RunID))
	}
	newest := map[string]int{}
	for _, a := range s.Attempts {
		if a.Attempt > newest[a.ItemID] {
			newest[a.ItemID] = a.Attempt
		}
		if itemState[a.ItemID] == stateBlocked && isAwaitingConflictRun(s, a.ItemID, a.RunID) {
			continue
		}
		if isLiveSplitClosingRun(s, a.ItemID, itemState, a.RunID) {
			continue
		}
		runs[a.ItemID] = append(runs[a.ItemID], fmt.Sprintf("node_runs:%s/%d", a.ItemID, a.Attempt))
	}
	leases := map[string][]string{}
	for _, c := range s.Checkouts {
		if c.ItemID == "" {
			continue
		}
		rules := leaseRulesForCheckout(c, false)
		if rules.contradictsHeldItem {
			if itemState[c.ItemID] == stateBlocked && isAwaitingConflictRun(s, c.ItemID, c.RunID) {
				continue
			}
			leases[c.ItemID] = append(leases[c.ItemID], fmt.Sprintf("lanes:%s", c.LaneID))
		}
	}
	final := map[string][]string{}
	for _, c := range s.Receipts {
		if c.Result == receiptLanded && c.Kind == receiptFinal {
			final[c.ItemID] = append(final[c.ItemID], "landings:"+c.ItemID)
		}
	}
	landedCache := map[string]bool{}
	visiting := map[string]bool{}
	var isLegitimatelyLanded func(string) bool
	isLegitimatelyLanded = func(id string) bool {
		if ok, cached := landedCache[id]; cached {
			return ok
		}
		if visiting[id] {
			return false
		}
		visiting[id] = true
		defer delete(visiting, id)

		if len(final[id]) > 0 {
			landedCache[id] = true
			return true
		}
		reqParts := s.SplitRequiredParts[id]
		if len(reqParts) == 0 {
			landedCache[id] = false
			return false
		}
		for _, partID := range reqParts {
			if itemState[partID] != itemLanded || !isLegitimatelyLanded(partID) {
				landedCache[id] = false
				return false
			}
		}
		landedCache[id] = true
		return true
	}
	for _, it := range s.Items {
		if heldState(it.State) {
			if ev := runs[it.ItemID]; len(ev) > 0 {
				out = append(out, Fault{Kind: FaultBlockedRunning, Scope: ScopeItem, ItemID: it.ItemID, Reason: fmt.Sprintf("item is %s while an attempt is running", it.State), Evidence: withItem(it.ItemID, ev)})
			}
			if ev := leases[it.ItemID]; len(ev) > 0 {
				out = append(out, Fault{Kind: FaultBlockedLeased, Scope: ScopeItem, ItemID: it.ItemID, Reason: fmt.Sprintf("item is %s while its checkout holds a live lease", it.State), Evidence: withItem(it.ItemID, ev)})
			}
		}
		if it.State == itemLanded && !isLegitimatelyLanded(it.ItemID) {
			out = append(out, Fault{Kind: FaultLandedNoReceipt, Scope: ScopeItem, ItemID: it.ItemID, Reason: "item is landed with no final landed receipt", Evidence: []string{"items:" + it.ItemID}})
		}
		if openStates[it.State] && len(final[it.ItemID]) > 0 && len(runs[it.ItemID]) == 0 && len(leases[it.ItemID]) == 0 {
			out = append(out, Fault{Kind: FaultFinalReceiptOpen, Scope: ScopeItem, ItemID: it.ItemID, Reason: fmt.Sprintf("item is %s but a final landed receipt exists", it.State), Evidence: withItem(it.ItemID, final[it.ItemID])})
		}
	}
	for _, h := range s.Holds {
		if newest[h.ItemID] > h.AfterAttempt {
			out = append(out, Fault{Kind: FaultHoldViolatedByRun, Scope: ScopeItem, ItemID: h.ItemID, Reason: fmt.Sprintf("hold releases after attempt %d but attempt %d is running", h.AfterAttempt, newest[h.ItemID]),
				Evidence: []string{"holds:" + h.HoldID, fmt.Sprintf("node_runs:%s/%d", h.ItemID, newest[h.ItemID])}})
		}
	}

	// Shared-state checks: cross-item lease collisions, Trunk proof, and Backend closure.
	runningByLane := map[string][]Run{}
	for _, r := range s.Runs {
		if r.LaneID != "" {
			runningByLane[r.LaneID] = append(runningByLane[r.LaneID], r)
		}
	}
	checkoutByLane := map[string]Checkout{}
	for _, c := range s.Checkouts {
		if c.LaneID != "" {
			checkoutByLane[c.LaneID] = c
		}
	}
	for laneID, laneRuns := range runningByLane {
		if len(laneRuns) > 1 {
			c, hasCheckout := checkoutByLane[laneID]
			if sameLeasedReadOnlyGroup(laneRuns, c, hasCheckout) {
				continue
			}
			ev := []string{"lanes:" + laneID}
			var items []string
			for _, r := range laneRuns {
				ev = append(ev, "runs:"+r.RunID)
				if r.ItemID != "" {
					items = append(items, r.ItemID)
				}
			}
			out = append(out, Fault{
				Kind:     FaultCrossItemLeaseCollision,
				Scope:    ScopeShared,
				ItemIDs:  sortedUnique(items...),
				Reason:   fmt.Sprintf("lane %s has %d running runs concurrently", laneID, len(laneRuns)),
				Evidence: ev,
			})
		}
	}
	lanesByRun := map[string][]string{}
	for _, c := range s.Checkouts {
		if c.RunID != "" {
			lanesByRun[c.RunID] = append(lanesByRun[c.RunID], c.LaneID)
		}
		if c.LaneID != "" && c.RunID != "" {
			for _, r := range runningByLane[c.LaneID] {
				if !runMatchesCheckout(r, c) {
					out = append(out, Fault{
						Kind:     FaultCrossItemLeaseCollision,
						Scope:    ScopeShared,
						ItemIDs:  sortedUnique(c.ItemID, r.ItemID),
						Reason:   fmt.Sprintf("lane %s is leased to run %s while run %s is running on it", c.LaneID, c.RunID, r.RunID),
						Evidence: []string{"lanes:" + c.LaneID, "runs:" + c.RunID, "runs:" + r.RunID},
					})
				}
			}
		}
	}
	runItems := map[string]string{}
	for _, r := range s.Runs {
		if r.ItemID != "" {
			runItems[r.RunID] = r.ItemID
		}
	}
	for _, c := range s.Checkouts {
		if c.ItemID != "" {
			runItems[c.RunID] = c.ItemID
		}
	}
	for runID, laneIDs := range lanesByRun {
		if len(laneIDs) > 1 {
			ev := []string{"runs:" + runID}
			for _, lid := range laneIDs {
				ev = append(ev, "lanes:"+lid)
			}
			out = append(out, Fault{
				Kind:     FaultCrossItemLeaseCollision,
				Scope:    ScopeShared,
				ItemIDs:  sortedUnique(runItems[runID]),
				Reason:   fmt.Sprintf("run %s holds %d leased lanes concurrently", runID, len(laneIDs)),
				Evidence: ev,
			})
		}
	}

	validTrunkProofStates := map[string]bool{"unproved": true, "proving": true, "proved": true, "failed": true}
	for _, tp := range s.TrunkProofs {
		if tp.TrunkSHA == "" || !validTrunkProofStates[tp.State] || tp.ProofEpoch < 1 {
			out = append(out, Fault{
				Kind:     FaultTrunkProofContradiction,
				Scope:    ScopeShared,
				Reason:   fmt.Sprintf("trunk_proofs row %q has invalid state %q or proof_epoch %d", tp.TrunkSHA, tp.State, tp.ProofEpoch),
				Evidence: []string{"trunk_proofs:" + tp.TrunkSHA},
			})
		}
	}

	validBackendClosureStates := map[string]bool{"open": true, "closed": true}
	for _, bw := range s.BackendWindows {
		if bw.Backend == "" || !validBackendClosureStates[bw.ClosureState] || bw.WindowGen < 1 || (bw.ClosureState == "closed" && bw.ResetAt <= 0) {
			out = append(out, Fault{
				Kind:     FaultBackendClosureContradiction,
				Scope:    ScopeShared,
				Reason:   fmt.Sprintf("backend_windows row %q has invalid closure_state %q, window_gen %d, or reset_at %d", bw.Backend, bw.ClosureState, bw.WindowGen, bw.ResetAt),
				Evidence: []string{"backend_windows:" + bw.Backend},
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return out[i].Scope < out[j].Scope
		}
		if out[i].ItemID != out[j].ItemID {
			return out[i].ItemID < out[j].ItemID
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

type checkoutLeaseRules struct {
	contradictsHeldItem     bool
	allowsConcurrentROGroup bool
}

// reconcileLeasePolicy implements LeaseStateVisitor so adding a new lane
// lease state forces compile-time handling in statepartition.
type reconcileLeasePolicy struct{}

func (reconcileLeasePolicy) OnFree() checkoutLeaseRules {
	return checkoutLeaseRules{}
}

func (reconcileLeasePolicy) OnLeased() checkoutLeaseRules {
	return checkoutLeaseRules{contradictsHeldItem: true}
}

func (reconcileLeasePolicy) OnRetainingCandidate() checkoutLeaseRules {
	return checkoutLeaseRules{}
}

func (reconcileLeasePolicy) OnExamining() checkoutLeaseRules {
	return checkoutLeaseRules{}
}

func (reconcileLeasePolicy) OnReadOnlyGroup() checkoutLeaseRules {
	return checkoutLeaseRules{allowsConcurrentROGroup: true}
}

func (reconcileLeasePolicy) OnPreserved() checkoutLeaseRules {
	return checkoutLeaseRules{}
}

func (reconcileLeasePolicy) OnReclaiming() checkoutLeaseRules {
	return checkoutLeaseRules{}
}

func (reconcileLeasePolicy) OnReclaimed() checkoutLeaseRules {
	return checkoutLeaseRules{}
}

func checkoutLeaseState(c Checkout, isROGroup bool) LeaseState {
	if c.LeaseState.Valid() {
		if isROGroup && (c.LeaseState == LeaseStateLeased || c.LeaseState == LeaseStateExamining) {
			return LeaseStateReadOnlyGroup
		}
		return c.LeaseState
	}
	return LeaseStateFromLaneRow("", "leased", !c.Retained, isROGroup)
}

func leaseRulesForCheckout(c Checkout, isROGroup bool) checkoutLeaseRules {
	rules, err := VisitLeaseState(checkoutLeaseState(c, isROGroup), reconcileLeasePolicy{})
	if err != nil {
		return checkoutLeaseRules{}
	}
	return rules
}

func isReadOnlyJudgeSeat(seat string) bool {
	return seat == "review" || seat == "compliance"
}

func sameLeasedReadOnlyGroup(laneRuns []Run, checkout Checkout, hasCheckout bool) bool {
	if len(laneRuns) == 0 {
		return false
	}
	itemID := laneRuns[0].ItemID
	if itemID == "" {
		return false
	}
	if !hasCheckout {
		// Paired post-gate review/compliance or read-only group runs on the same
		// lane for the same item are not a cross-item lease collision when no
		// checkout lease is recorded (e.g. after a crash/relaunch).
		groupID := laneRuns[0].ReadOnlyGroup
		sameGroup := groupID != ""
		allJudgeSeats := true
		for _, r := range laneRuns {
			if r.ItemID != itemID {
				return false
			}
			if r.ReadOnlyGroup != groupID {
				sameGroup = false
			}
			if !isReadOnlyJudgeSeat(r.Seat) {
				allJudgeSeats = false
			}
		}
		return sameGroup || allJudgeSeats
	}
	if checkout.RunID == "" || (checkout.ItemID != "" && checkout.ItemID != itemID) {
		return false
	}
	groupID := checkout.RunID
	for _, r := range laneRuns {
		if r.ReadOnlyGroup != groupID || r.ItemID != itemID {
			return false
		}
	}
	return leaseRulesForCheckout(checkout, true).allowsConcurrentROGroup
}

func runMatchesCheckout(r Run, c Checkout) bool {
	if r.RunID == c.RunID {
		return true
	}
	if r.ReadOnlyGroup != "" && r.ReadOnlyGroup == c.RunID && r.ItemID != "" {
		if c.ItemID != "" && c.ItemID != r.ItemID {
			return false
		}
		return leaseRulesForCheckout(c, true).allowsConcurrentROGroup
	}
	return false
}

func sortedUnique(ids ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// BlastRadius is the OQ-TSM3 Option B fault isolation classification of a snapshot:
// shared-state faults halt all admission and publication globally, while per-item faults
// quarantine only the faulty item and its dependent subgraph.
type BlastRadius struct {
	Faults      []Fault         `json:"faults"`
	GlobalHalt  bool            `json:"global_halt"`
	Quarantined map[string]bool `json:"quarantined"`

	quarantineRoots map[string][]string
}

// HasFaults reports whether any reconciliation faults were detected.
func (b BlastRadius) HasFaults() bool { return len(b.Faults) > 0 }

// AllowsItem reports whether new admission or publication for itemID is allowed.
func (b BlastRadius) AllowsItem(itemID string) bool {
	if b.GlobalHalt {
		return false
	}
	return !b.Quarantined[itemID]
}

// QuarantinedItems returns the sorted list of quarantined item IDs.
func (b BlastRadius) QuarantinedItems() []string {
	out := make([]string, 0, len(b.Quarantined))
	for id, ok := range b.Quarantined {
		if ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// QuarantineRoots returns the active faulty root items that make itemID unavailable.
func (b BlastRadius) QuarantineRoots(itemID string) []string {
	roots := append([]string(nil), b.quarantineRoots[itemID]...)
	sort.Strings(roots)
	return roots
}

// RefusalReason returns a human-readable refusal explanation when itemID is disallowed, or "".
func (b BlastRadius) RefusalReason(itemID string) string {
	if b.AllowsItem(itemID) {
		return ""
	}
	var kinds []string
	for _, f := range b.Faults {
		if b.GlobalHalt && f.Scope == ScopeShared {
			kinds = append(kinds, fmt.Sprintf("%s (%s)", f.Kind, f.Reason))
		} else if f.ItemID == itemID {
			kinds = append(kinds, fmt.Sprintf("%s (%s)", f.Kind, f.Reason))
		}
	}
	if len(kinds) == 0 && b.Quarantined[itemID] {
		if roots := b.QuarantineRoots(itemID); len(roots) > 0 {
			return fmt.Sprintf("item %s is quarantined as part of a faulty dependency subgraph rooted at %s", itemID, strings.Join(roots, ", "))
		}
		return fmt.Sprintf("item %s is quarantined as part of a faulty dependency subgraph", itemID)
	}
	if b.GlobalHalt {
		return "global reconciliation halt: " + strings.Join(kinds, "; ")
	}
	return fmt.Sprintf("reconciliation quarantine rooted at %s: %s", itemID, strings.Join(kinds, "; "))
}

// Digest identifies the faults of b, so an unchanged fault set is recorded once.
func (b BlastRadius) Digest() string {
	raw, _ := json.Marshal(b.Faults)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// AssessBlastRadius evaluates Reconcile(s) and computes the OQ-TSM3 Option B blast radius.
func AssessBlastRadius(s Snapshot) BlastRadius {
	faults := Reconcile(s)
	b := BlastRadius{
		Faults:          faults,
		Quarantined:     map[string]bool{},
		quarantineRoots: map[string][]string{},
	}
	states := map[string]string{}
	for id, state := range s.BlockerStates {
		states[id] = state
	}
	for id, state := range s.SplitPartStates {
		states[id] = state
	}
	for _, it := range s.Items {
		states[it.ItemID] = it.State
	}
	seed := func(id string) {
		if id == "" || terminalStates[states[id]] {
			return
		}
		b.Quarantined[id] = true
		b.quarantineRoots[id] = sortedUnique(append(b.quarantineRoots[id], id)...)
	}
	for _, f := range faults {
		if f.Scope == ScopeShared {
			b.GlobalHalt = true
		}
		if f.Kind == FaultFinalReceiptOpen {
			// An item reopened/continued after an earlier landing, or continuing after a
			// design/plan landing, carries FaultFinalReceiptOpen; allow admission and
			// publication while refusing genuine cross-table contradictions.
			continue
		}
		seed(f.ItemID)
		for _, id := range f.ItemIDs {
			seed(id)
		}
	}
	dependencies := map[string][]string{}
	for itemID, blockers := range s.Blockers {
		dependencies[itemID] = append(dependencies[itemID], blockers...)
	}
	for itemID, parts := range s.SplitRequiredParts {
		dependencies[itemID] = append(dependencies[itemID], parts...)
	}
	if len(b.Quarantined) > 0 && len(dependencies) > 0 {
		for changed := true; changed; {
			changed = false
			for itemID, blockers := range dependencies {
				if terminalStates[states[itemID]] {
					continue
				}
				var roots []string
				for _, by := range blockers {
					if b.Quarantined[by] {
						roots = append(roots, b.quarantineRoots[by]...)
					}
				}
				roots = sortedUnique(roots...)
				if len(roots) == 0 {
					continue
				}
				combined := sortedUnique(append(b.quarantineRoots[itemID], roots...)...)
				if !b.Quarantined[itemID] || strings.Join(combined, "\x00") != strings.Join(b.quarantineRoots[itemID], "\x00") {
					b.Quarantined[itemID] = true
					b.quarantineRoots[itemID] = combined
					changed = true
				}
			}
		}
	}
	return b
}

// AssessSnapshot reads one snapshot through r and computes its BlastRadius without mutating rows.
func AssessSnapshot(r Reader) (BlastRadius, error) {
	s, err := ReadSnapshot(r)
	if err != nil {
		return BlastRadius{}, err
	}
	return AssessBlastRadius(s), nil
}

// AssessSnapshotForItems computes the BlastRadius of itemIDs without scanning finished
// history. Quarantine flows from a faulty blocker to the items it blocks, so the read also
// covers every transitive blocker of itemIDs: a blocker's faults are otherwise out of scope.
func AssessSnapshotForItems(r Reader, itemIDs []string) (BlastRadius, error) {
	scope, err := blockerClosure(r, itemIDs)
	if err != nil {
		return BlastRadius{}, err
	}
	s, err := ReadSnapshotForItems(r, scope)
	if err != nil {
		return BlastRadius{}, err
	}
	return AssessBlastRadius(s), nil
}

// blockerClosure returns itemIDs plus every item they transitively depend on through blocked_by
// edges.
func blockerClosure(r Reader, itemIDs []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	queue := append([]string(nil), itemIDs...)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id = ? AND kind = 'blocked_by'`, id)
		if err != nil {
			return nil, fmt.Errorf("statepartition: %w", err)
		}
		for rows.Next() {
			var by string
			if err := rows.Scan(&by); err != nil {
				rows.Close()
				return nil, fmt.Errorf("statepartition: %w", err)
			}
			queue = append(queue, by)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("statepartition: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

func withItem(id string, evidence []string) []string {
	return append([]string{"items:" + id}, evidence...)
}

// ReconcileSnapshot reads one snapshot through r and answers its contradictory tuples. It
// writes nothing; pass a reader from one read transaction for a consistent view.
func ReconcileSnapshot(r Reader) ([]Fault, error) {
	s, err := ReadSnapshot(r)
	if err != nil {
		return nil, err
	}
	return Reconcile(s), nil
}
