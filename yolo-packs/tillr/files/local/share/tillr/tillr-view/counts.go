package main

import (
	"sort"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
)

// boardCountsOf is the header's four figures, computed from the store's rows alone.
//
// The snapshot and `tillr view status --store` both call it, so the two read faces cannot
// disagree about a number the board leads with (design §5.6). A caller that recomputed any
// of the four itself would be a second arithmetic, which is the defect the shared function
// exists to prevent.
//
// runs is the runs the caller will show, including the live run a leased lane projects
// (liveRuns): a run the store has no row for is still a run that is live. waiting is the
// blocked_by edges, by item. holds is the loop's latest question-hold reason per item (see
// questionHolds), so an item the planner holds for a ruling is counted as blocked here
// rather than as an in-queue row the header would offer as dispatchable. history is the
// planner's read of each item's attempt history, so Dispatchable is the planner's own
// predicate rather than a second arithmetic (see readiness.History.Dispatchable).
func boardCountsOf(items []storeItem, runs []storeRun, candidates []storeCandidate, attempts []storeAttempt, edges map[string][]storeEdge, holds map[string]string, history *readiness.History) boardCounts {
	return boardCountsOfWithPartition(shadowpartition.Partition{}, items, runs, candidates, attempts, edges, holds, history)
}

func boardCountsOfWithPartition(part shadowpartition.Partition, items []storeItem, runs []storeRun, candidates []storeCandidate, attempts []storeAttempt, edges map[string][]storeEdge, holds map[string]string, history *readiness.History) boardCounts {
	return boardCountsOfWithPartitionStates(part, items, runs, candidates, attempts, edges, holds, history, itemStates(items), itemFindings(items))
}

func boardCountsOfWithPartitionStates(part shadowpartition.Partition, items []storeItem, runs []storeRun, candidates []storeCandidate, attempts []storeAttempt, edges map[string][]storeEdge, holds map[string]string, history *readiness.History, stateOf map[string]string, findingOf map[string]bool) boardCounts {
	counts := boardCounts{ByState: map[string]int{}}
	runsByItem := map[string][]storeRun{}
	for _, run := range runs {
		runsByItem[run.ItemID] = append(runsByItem[run.ItemID], run)
		if isLiveRunState(run.State) {
			counts.RunsLive++
		}
	}
	enqueued := enqueuedCandidates(candidates, attempts)
	for _, it := range items {
		var enqueuedCandidate *storeCandidate
		if c, ok := enqueued[it.ItemID]; ok {
			enqueuedCandidate = &c
		}
		hold := holds[it.ItemID]
		projected := ProjectItemStateFromPartition(part.Of(it.ItemID), it, enqueuedCandidate, activeRun(runsByItem[it.ItemID]), waitingOnTargets(edges[it.ItemID], stateOf), hold)
		// The projection keeps a terminal item terminal, so a stale hold on a landed row is
		// not a question the header still owes. Count the holds the projection applied.
		if projected.Hold != "" {
			counts.QuestionHolds++
		}
		// Dispatchable is the drain planner's own rule, not the projection's: an in-queue
		// item whose every blocker has reached a terminal state is one the planner would
		// dispatch, while the projection renders any blocked_by edge as blocked. The two
		// are allowed to differ, and the header should say what the queue will actually do.
		// A question hold and a retry hold are the planner's own reasons not to dispatch, so
		// both are excluded -- the second through the planner's mayBeARetry rule.
		if history != nil && history.Dispatchable(readinessItem(it), stateOf, readinessEdges(edges), hold, findingOf) {
			counts.Dispatchable++
		}
		counts.ByState[projected.State]++
		if projected.State == "blocked" {
			counts.Blocked++
		}
	}
	return counts
}

// enqueuedCandidates answers the first enqueued candidate per item whose attempt has not
// reached a terminal row: the candidate the projection reads as the item's queue entry.
func enqueuedCandidates(candidates []storeCandidate, attempts []storeAttempt) map[string]storeCandidate {
	terminal := map[string]bool{}
	for _, a := range attempts {
		terminal[a.CandidateID] = true
	}
	enqueued := map[string]storeCandidate{}
	for _, c := range candidates {
		if c.State == "enqueued" && !terminal[c.CandidateID] {
			if _, seen := enqueued[c.ItemID]; !seen {
				enqueued[c.ItemID] = c
			}
		}
	}
	return enqueued
}

// activeRun is the run among an item's runs that is still running, or nil. The last one
// wins, because the store's runs are ordered by start and the newest is the one working.
func activeRun(runs []storeRun) *storeRun {
	var active *storeRun
	for i := range runs {
		if isLiveRunState(runs[i].State) {
			active = &runs[i]
		}
	}
	return active
}

// reconcileDeadRuns rewrites any dead live-state run row to "interrupted" in memory so
// counts.runs_live, counts.by_state.working, snapshot, status, and item views agree with
// live runs and never inflate working/runs_live from a dead prior-domain run row.
func reconcileDeadRuns(runs []storeRun, dead map[string]bool) []storeRun {
	if len(dead) == 0 {
		return runs
	}
	var out []storeRun
	for i := range runs {
		if isLiveRunState(runs[i].State) && dead[runs[i].RunID] {
			if out == nil {
				out = append([]storeRun(nil), runs...)
			}
			out[i].State = "interrupted"
		}
	}
	if out == nil {
		return runs
	}
	return out
}

// itemStates indexes the store's raw state by item id, which is what a blocker edge
// resolves against.
func itemStates(items []storeItem) map[string]string {
	stateOf := make(map[string]string, len(items))
	for _, it := range items {
		stateOf[it.ItemID] = it.State
	}
	return stateOf
}

func itemFindings(items []storeItem) map[string]bool {
	findingOf := make(map[string]bool)
	for _, it := range items {
		if it.HasFinding {
			findingOf[it.ItemID] = true
		}
	}
	return findingOf
}

// transitiveUpstreamBlockers returns all direct and transitive upstream item IDs
// reached via blocked_by or after edges from itemID, deterministically ordered.
func transitiveUpstreamBlockers(edges map[string][]storeEdge, itemID string) []string {
	visited := map[string]bool{itemID: true}
	queue := []string{itemID}
	var out []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, edge := range edges[cur] {
			if edge.BlockedBy == "" || visited[edge.BlockedBy] {
				continue
			}
			visited[edge.BlockedBy] = true
			out = append(out, edge.BlockedBy)
			queue = append(queue, edge.BlockedBy)
		}
	}
	sort.Strings(out)
	return out
}

// dependentCountsByBlocker counts distinct non-closed/non-resolved-elsewhere items
// that directly or transitively depend on each blocker item.
func dependentCountsByBlocker(items []storeItem, edges map[string][]storeEdge) map[string]int {
	counts := map[string]int{}
	for _, it := range items {
		if it.State == "closed" || it.State == "resolved-elsewhere" {
			continue
		}
		for _, blocker := range transitiveUpstreamBlockers(edges, it.ItemID) {
			counts[blocker]++
		}
	}
	return counts
}

// transitiveLiveProofFlags computes the live_proof_flags slice for itemID across all
// direct and transitive upstream blockers (both blocked_by and after edges).
func transitiveLiveProofFlags(edges map[string][]storeEdge, itemID string, live liveProofSnapshot) []liveProofFlag {
	if len(live.OwedByItem) == 0 && len(live.FailedByItem) == 0 {
		return nil
	}
	type key struct {
		blockerID   string
		criterionID string
		status      string
	}
	seen := map[key]bool{}
	var flags []liveProofFlag
	for _, blocker := range transitiveUpstreamBlockers(edges, itemID) {
		for _, owed := range live.OwedByItem[blocker] {
			k := key{blocker, owed.CriterionID, "owed"}
			if !seen[k] {
				seen[k] = true
				flags = append(flags, liveProofFlag{
					BlockerID:   blocker,
					CriterionID: owed.CriterionID,
					LiveCheck:   owed.LiveCheck,
					LandedSHA:   owed.LandedSHA,
					Status:      "owed",
				})
			}
		}
		for _, failed := range live.FailedByItem[blocker] {
			k := key{blocker, failed.CriterionID, failed.Status}
			if !seen[k] {
				seen[k] = true
				flags = append(flags, failed)
			}
		}
	}
	sort.Slice(flags, func(i, j int) bool {
		if flags[i].BlockerID != flags[j].BlockerID {
			return flags[i].BlockerID < flags[j].BlockerID
		}
		if c := itemmeta.CompareCriterionID(flags[i].CriterionID, flags[j].CriterionID); c != 0 {
			return c < 0
		}
		return flags[i].Status < flags[j].Status
	})
	return flags
}

// readinessItem is the part of a store item the drain's readiness rule reads.
func readinessItem(it storeItem) readiness.Item {
	return readiness.Item{ItemID: it.ItemID, State: it.State, OwnerOwed: it.OwnerOwed != nil, HasFinding: it.HasFinding}
}

// readinessEdges is the store's dependency edges in the drain's readiness rule's shape.
func readinessEdges(edges map[string][]storeEdge) map[string][]readiness.Edge {
	out := make(map[string][]readiness.Edge, len(edges))
	for id, list := range edges {
		for _, e := range list {
			out[id] = append(out[id], readiness.Edge{ItemID: e.ItemID, BlockedBy: e.BlockedBy, Kind: e.Kind})
		}
	}
	return out
}

// readinessRuns is the store's runs in the drain's readiness rule's shape.
func readinessRuns(runs []storeRun) []readiness.Run {
	out := make([]readiness.Run, len(runs))
	for i, r := range runs {
		out[i] = readiness.Run{RunID: r.RunID, ItemID: r.ItemID, State: r.State, ExitCode: r.ExitCode}
	}
	return out
}
