package main

import (
	"database/sql"
	"encoding/json"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// readRunningDomain loads ONLY the narrow subset of store rows required by
// `tillr-view running` (active/orphaned lanes, live runs, top-5 + trailing-2h
// finished runs, their allocations, seats, open/referenced items, and bounded
// gate verdicts / landed attempts / candidates). It avoids full-table scans of
// historical events, items, runs, dispatches, candidates, and landing calls.
func readRunningDomain(r *store.Reader, loopDir string, now time.Time) (*storeDomain, map[string]gateVerdict, error) {
	d := &storeDomain{
		deadRuns: deadRunsReader(r, loopDir),
		attempts: map[string][]storeAttempt{},
		loopDir:  loopDir,
	}
	var err error
	if d.lanes, err = readLanesWith(r, d.deadRuns); err != nil && !isMissingTable(err) {
		return nil, nil, err
	}
	cutoffMS := now.Add(-runningThroughputWindow).UnixMilli()
	if d.runs, err = readRunningRuns(r, d.lanes, cutoffMS); err != nil && !isMissingTable(err) {
		return nil, nil, err
	}

	// Load run.allocate ONLY for active + orphaned run IDs via events_run_allocate_run.
	allocRunIDs := runningAllocationRunIDs(d.lanes, d.runs)
	if d.allocations, err = readAllocationsFor(r, allocRunIDs); err != nil && !isMissingTable(err) {
		return nil, nil, err
	}
	if d.allocations == nil {
		d.allocations = map[string]allocation{}
	}

	// Load dispatch seats ONLY for runs/allocations missing a seat.
	seatNeedSet := map[string]bool{}
	for _, run := range d.runs {
		if run.Seat == "" && run.RunID != "" {
			seatNeedSet[run.RunID] = true
		}
	}
	for id, alloc := range d.allocations {
		if alloc.Seat == "" && id != "" {
			seatNeedSet[id] = true
		}
	}
	if len(seatNeedSet) > 0 {
		needIDs := sortedMapKeys(seatNeedSet)
		dispatched, err := dispatchSeatsFor(r, needIDs)
		if err != nil {
			return nil, nil, err
		}
		for i := range d.runs {
			if d.runs[i].Seat == "" {
				d.runs[i].Seat = dispatched[d.runs[i].RunID]
			}
		}
		for id, alloc := range d.allocations {
			if alloc.Seat == "" {
				if seat := dispatched[id]; seat != "" {
					alloc.Seat = seat
					d.allocations[id] = alloc
				}
			}
		}
	}

	// Load open/in-order items (for queue place numbering) plus any items referenced
	// by active, orphaned, or finished runs.
	extraItems := map[string]bool{}
	for _, run := range d.runs {
		if run.ItemID != "" {
			extraItems[run.ItemID] = true
		}
	}
	for _, alloc := range d.allocations {
		if alloc.ItemID != "" {
			extraItems[alloc.ItemID] = true
		}
	}
	if d.items, err = readRunningItems(r, sortedMapKeys(extraItems)); err != nil && !isMissingTable(err) {
		return nil, nil, err
	}

	// Load gate verdicts ONLY for finished runs in our narrow set (top-5 + trailing-2h).
	finishedRunSet := map[string]bool{}
	for _, run := range d.runs {
		if !isLiveRunState(run.State) && run.FinishedAtMS > 0 && run.RunID != "" {
			finishedRunSet[run.RunID] = true
		}
	}
	verdicts, err := readGateVerdictsFor(r, sortedMapKeys(finishedRunSet))
	if err != nil {
		return nil, nil, err
	}

	// Load landed attempts + fallback candidates ONLY for passing verdicts of those runs.
	verdictIDSet := map[string]bool{}
	for _, v := range verdicts {
		if v.Result == "pass" && v.VerdictID != "" {
			verdictIDSet[v.VerdictID] = true
		}
	}
	if len(verdictIDSet) > 0 {
		attempts, err := readLandedAttemptsForVerdicts(r, sortedMapKeys(verdictIDSet))
		if err != nil && !isMissingTable(err) {
			return nil, nil, err
		}
		needCandSet := map[string]bool{}
		for _, a := range attempts {
			d.attempts[a.CandidateID] = append(d.attempts[a.CandidateID], a)
			if a.TrunkAfter == "" && a.CandidateID != "" {
				needCandSet[a.CandidateID] = true
			}
		}
		if len(needCandSet) > 0 {
			cands, err := readCandidatesByIDs(r, sortedMapKeys(needCandSet))
			if err != nil && !isMissingTable(err) {
				return nil, nil, err
			}
			d.candidates = cands
		}
	}

	return d, verdicts, nil
}

func runningAllocationRunIDs(lanes []storeLane, runs []storeRun) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, id := range activeAllocationRunIDs(lanes, runs) {
		add(id)
	}
	for _, lane := range lanes {
		add(lane.DeadRunID)
	}
	sort.Strings(ids)
	return ids
}

func readRunningRuns(r *store.Reader, lanes []storeLane, cutoffMS int64) ([]storeRun, error) {
	byID := map[string]storeRun{}
	scanInto := func(rows *sql.Rows) error {
		defer rows.Close()
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				return err
			}
			byID[run.RunID] = run
		}
		return rows.Err()
	}

	// 1. Live runs + trailing-2h finished runs.
	rows, err := queryRuns(r,
		`SELECT `+runsSelectColumns+` FROM runs WHERE state IN ('staged', 'running', 'stopping') OR finished_at >= ?`,
		cutoffMS,
	)
	if err != nil {
		return nil, err
	}
	if err := scanInto(rows); err != nil {
		return nil, err
	}

	// 2. Top-N finished runs (in case fewer than runningFinishedLimit finished in the trailing 2h).
	topRows, err := queryRuns(r,
		`SELECT `+runsSelectColumns+` FROM runs WHERE state NOT IN ('staged', 'running', 'stopping') AND finished_at > 0 ORDER BY finished_at DESC, run_id DESC LIMIT ?`,
		runningFinishedLimit,
	)
	if err != nil {
		return nil, err
	}
	if err := scanInto(topRows); err != nil {
		return nil, err
	}

	// 3. Any leased/dead lane runs not yet loaded.
	missingSet := map[string]bool{}
	for _, lane := range lanes {
		if lane.RunID != "" {
			if _, ok := byID[lane.RunID]; !ok {
				missingSet[lane.RunID] = true
			}
		}
		if lane.DeadRunID != "" {
			if _, ok := byID[lane.DeadRunID]; !ok {
				missingSet[lane.DeadRunID] = true
			}
		}
		for _, nid := range lane.ActiveNodes {
			if nid != "" {
				if _, ok := byID[nid]; !ok {
					missingSet[nid] = true
				}
			}
		}
	}
	if len(missingSet) > 0 {
		extra, err := readRunsByIDs(r, sortedMapKeys(missingSet))
		if err != nil {
			return nil, err
		}
		for id, run := range extra {
			byID[id] = run
		}
	}

	out := make([]storeRun, 0, len(byID))
	for _, run := range byID {
		out = append(out, run)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAtMS != out[j].StartedAtMS {
			return out[i].StartedAtMS < out[j].StartedAtMS
		}
		return out[i].RunID < out[j].RunID
	})
	return out, nil
}

func readRunningItems(r *store.Reader, extraIDs []string) ([]storeItem, error) {
	byID := map[string]storeItem{}
	scanItems := func(query string, args ...any) error {
		rows, err := r.Query(query, args...)
		legacy := isMissingColumn(err)
		if legacy {
			// Legacy store without rank column.
			rows, err = r.Query(
				replaceRankSelect(query), args...,
			)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it storeItem
			if legacy {
				if err := rows.Scan(&it.ItemID, &it.Title, &it.State); err != nil {
					return err
				}
			} else {
				if err := rows.Scan(&it.ItemID, &it.Title, &it.State, &it.Rank); err != nil {
					return err
				}
			}
			byID[it.ItemID] = it
		}
		return rows.Err()
	}

	// Open/in-order items needed for itemPlaces numbering.
	if err := scanItems(
		`SELECT item_id, title, state, COALESCE(rank, '') FROM items WHERE state NOT IN (?, ?, ?, ?)`,
		itemmeta.StateNotStarted, itemmeta.StateLanded, itemmeta.StateResolvedElsewhere, itemmeta.StateClosed,
	); err != nil {
		return nil, err
	}

	// Any referenced items not in the in-order set (e.g. recently landed/closed finished runs).
	var missing []string
	for _, id := range extraIDs {
		if id != "" {
			if _, ok := byID[id]; !ok {
				missing = append(missing, id)
			}
		}
	}
	const chunk = 400
	for start := 0; start < len(missing); start += chunk {
		end := start + chunk
		if end > len(missing) {
			end = len(missing)
		}
		batch := missing[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		if err := scanItems(
			`SELECT item_id, title, state, COALESCE(rank, '') FROM items WHERE item_id IN (`+sqlPlaceholders(len(batch))+`)`,
			args...,
		); err != nil {
			return nil, err
		}
	}

	express, err := readExpressItemSet(r)
	if err != nil {
		return nil, err
	}
	out := make([]storeItem, 0, len(byID))
	for _, it := range byID {
		it.Express = express[it.ItemID]
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ItemID < out[j].ItemID })
	return out, nil
}

func replaceRankSelect(q string) string {
	const target = `SELECT item_id, title, state, COALESCE(rank, '') FROM items`
	const legacy = `SELECT item_id, title, state FROM items`
	if len(q) >= len(target) && q[:len(target)] == target {
		return legacy + q[len(target):]
	}
	return q
}

func dispatchSeatsFor(r *store.Reader, runIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(runIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rs, err := r.Query(
			`SELECT run_id, COALESCE(seat, '') FROM dispatches WHERE run_id IN (`+sqlPlaceholders(len(batch))+`)`,
			args...,
		)
		if err != nil {
			if isMissingColumn(err) || isMissingTable(err) {
				return out, nil
			}
			return nil, err
		}
		for rs.Next() {
			var run, seat string
			if err := rs.Scan(&run, &seat); err != nil {
				rs.Close()
				return nil, err
			}
			if seat != "" {
				out[run] = seat
			}
		}
		if err := rs.Err(); err != nil {
			rs.Close()
			return nil, err
		}
		rs.Close()
	}
	return out, nil
}

// readGateVerdictsFor answers the gate's verdict for the named runs using
// idx_events_object_kind_seq instead of scanning every gate verdict in history.
func readGateVerdictsFor(r *store.Reader, runIDs []string) (map[string]gateVerdict, error) {
	out := map[string]gateVerdict{}
	if len(runIDs) == 0 {
		return out, nil
	}
	type verdictRow struct {
		seq     int64
		verdict gateVerdict
	}
	best := map[string]verdictRow{}
	const chunk = 400
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, 0, len(batch)+2)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, "gate.verdict", "drain.gate-verdict")
		rows, err := r.Query(
			`SELECT seq, COALESCE(object_id, ''), payload FROM events WHERE object_id IN (`+sqlPlaceholders(len(batch))+`) AND kind IN (?, ?) AND object_type = 'run'`,
			args...,
		)
		if err != nil {
			if isMissingTable(err) {
				return out, nil
			}
			return nil, err
		}
		for rows.Next() {
			var seq int64
			var runID, payload string
			if err := rows.Scan(&seq, &runID, &payload); err != nil {
				rows.Close()
				return nil, err
			}
			var body struct {
				RunID     string `json:"run_id"`
				VerdictID string `json:"verdict_id"`
				Result    string `json:"result"`
			}
			if err := json.Unmarshal([]byte(payload), &body); err != nil {
				continue
			}
			if runID == "" {
				runID = body.RunID
			}
			if runID == "" {
				continue
			}
			if prev, ok := best[runID]; !ok || seq > prev.seq {
				best[runID] = verdictRow{
					seq:     seq,
					verdict: gateVerdict{RunID: runID, VerdictID: body.VerdictID, Result: body.Result},
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	for id, vr := range best {
		out[id] = vr.verdict
	}
	return out, nil
}

func readLandedAttemptsForVerdicts(r *store.Reader, verdictIDs []string) ([]storeAttempt, error) {
	if len(verdictIDs) == 0 {
		return nil, nil
	}
	var out []storeAttempt
	const chunk = 400
	for start := 0; start < len(verdictIDs); start += chunk {
		end := start + chunk
		if end > len(verdictIDs) {
			end = len(verdictIDs)
		}
		batch := verdictIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(
			`SELECT attempt_id, candidate_id, verdict_id, result, COALESCE(reason, ''), COALESCE(trunk_before, ''), COALESCE(trunk_after, '')
			 FROM landing_attempts WHERE result = 'landed' AND verdict_id IN (`+sqlPlaceholders(len(batch))+`) ORDER BY event_seq, attempt_id`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a storeAttempt
			if err := rows.Scan(&a.AttemptID, &a.CandidateID, &a.VerdictID, &a.Result, &a.Reason, &a.TrunkBefore, &a.TrunkAfter); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, a)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func readCandidatesByIDs(r *store.Reader, candidateIDs []string) ([]storeCandidate, error) {
	if len(candidateIDs) == 0 {
		return nil, nil
	}
	var out []storeCandidate
	const chunk = 400
	for start := 0; start < len(candidateIDs); start += chunk {
		end := start + chunk
		if end > len(candidateIDs) {
			end = len(candidateIDs)
		}
		batch := candidateIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(
			`SELECT candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at
			 FROM candidates WHERE candidate_id IN (`+sqlPlaceholders(len(batch))+`) ORDER BY enqueued_at, candidate_id`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c storeCandidate
			if err := rows.Scan(&c.CandidateID, &c.ItemID, &c.BaseRef, &c.BaseSHA, &c.HeadSHA, &c.TreeSHA, &c.State, &c.EnqueuedMS); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// findStaleEventSeq finds the first event seq with ts > stopTSMS without scanning
// the entire events table from seq=1. It checks the tail in O(1) first, then uses
// exponential primary-key probes backward from the newest event.
func findStaleEventSeq(r *store.Reader, stopTSMS int64) int64 {
	var maxSeq, maxTS int64
	if err := r.QueryRow(`SELECT seq, ts FROM events ORDER BY seq DESC LIMIT 1`).Scan(&maxSeq, &maxTS); err != nil {
		return 0
	}
	if maxTS <= stopTSMS {
		return 0
	}
	lo := int64(0)
	hi := maxSeq
	for step := int64(100); ; step *= 4 {
		probeTarget := maxSeq - step
		if probeTarget <= 0 {
			lo = 0
			break
		}
		var probeSeq, probeTS int64
		if err := r.QueryRow(`SELECT seq, ts FROM events WHERE seq <= ? ORDER BY seq DESC LIMIT 1`, probeTarget).Scan(&probeSeq, &probeTS); err != nil {
			lo = 0
			break
		}
		if probeTS <= stopTSMS {
			lo = probeSeq
			break
		}
		hi = probeSeq
	}
	var staleSeq int64
	_ = r.QueryRow(`SELECT seq FROM events WHERE seq > ? AND seq <= ? AND ts > ? ORDER BY seq LIMIT 1`, lo, hi, stopTSMS).Scan(&staleSeq)
	return staleSeq
}

func sortedMapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
