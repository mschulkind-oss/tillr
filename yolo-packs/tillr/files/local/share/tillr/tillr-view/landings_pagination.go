package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

type landingHistoryPage struct {
	Rows       []landingRow `json:"rows"`
	NextCursor string       `json:"next_cursor"`
}

// readLandingHistoryPage reads only one keyset window from the two authoritative ledgers.
// The extra row is used solely to decide whether another page exists.
func readLandingHistoryPage(r *store.Reader, q archiveQuery) (landingHistoryPage, error) {
	where := ""
	args := []any{}
	if q.before != nil {
		where = " WHERE event_seq < ?"
		args = append(args, *q.before)
	}
	args = append(args, q.limit+1)
	hasKind, err := landingsHaveKind(r)
	if err != nil {
		return landingHistoryPage{}, err
	}
	rows, err := r.Query(`SELECT landing_id, item_id, run_id, verdict_id, result, reason,
 base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree,
 conflict_paths, gate_skipped_reason, event_seq, `+landingKindExpr(hasKind, "")+`
 FROM landings`+where+` ORDER BY event_seq DESC, landing_id DESC LIMIT ?`, args...)
	if err != nil {
		return landingHistoryPage{}, err
	}
	var out []landingRow
	repairs := map[string]string{}
	for rows.Next() {
		l := landingRow{Kind: "landing", EpistemicState: stateUnobservedSeam}
		var paths string
		if err := rows.Scan(&l.LandingID, &l.ItemID, &l.RunID, &l.VerdictID, &l.Result, &l.Reason,
			&l.BaseSHA, &l.HeadSHA, &l.TrunkBefore, &l.TrunkAfter, &l.GatedTree, &l.LandedTree,
			&paths, &l.GateSkippedReason, &l.EventSeq, &l.LandingKind); err != nil {
			rows.Close()
			return landingHistoryPage{}, err
		}
		if err := json.Unmarshal([]byte(paths), &l.ConflictPaths); err != nil {
			rows.Close()
			return landingHistoryPage{}, fmt.Errorf("landing %s conflict paths: %w", l.LandingID, err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return landingHistoryPage{}, err
	}
	rows.Close()

	eventWhere := ""
	eventArgs := []any{}
	if q.before != nil {
		eventWhere = " AND seq < ?"
		eventArgs = append(eventArgs, *q.before)
	}
	eventArgs = append(eventArgs, q.limit+1)
	events, err := r.Query(`SELECT seq, ts, kind, COALESCE(object_type, ''), COALESCE(object_id, ''), payload
 FROM events WHERE kind IN ('drain.revert', 'drain.refusal')`+eventWhere+`
 ORDER BY seq DESC LIMIT ?`, eventArgs...)
	if err != nil && !isMissingTable(err) {
		return landingHistoryPage{}, err
	}
	if err == nil {
		for events.Next() {
			var seq, ts int64
			var kind, objectType, objectID, payload string
			if err := events.Scan(&seq, &ts, &kind, &objectType, &objectID, &payload); err != nil {
				events.Close()
				return landingHistoryPage{}, err
			}
			switch kind {
			case "drain.revert":
				var p struct {
					Landing string   `json:"landing"`
					ItemID  string   `json:"item_id"`
					RunID   string   `json:"run_id"`
					Tip     string   `json:"tip"`
					Checks  []string `json:"checks"`
					Result  string   `json:"result"`
					Revert  string   `json:"revert"`
					Reason  string   `json:"reason"`
				}
				if err := json.Unmarshal([]byte(payload), &p); err != nil {
					events.Close()
					return landingHistoryPage{}, fmt.Errorf("event %d: %w", seq, err)
				}
				at := ts
				out = append(out, landingRow{Kind: "revert", ItemID: p.ItemID, RunID: p.RunID, Result: p.Result, Reason: p.Reason,
					RedSHA: p.Landing, TrunkBefore: p.Tip, TrunkAfter: p.Revert, FailingChecks: p.Checks, EventSeq: seq, AtMS: &at, EpistemicState: stateObserved})
			case "drain.refusal":
				if objectType != "run" || objectID == "" {
					continue
				}
				var p struct {
					Step          string   `json:"step"`
					ItemID        string   `json:"item_id"`
					FixRunID      string   `json:"fix_run_id"`
					FixerItem     string   `json:"fixer_item"`
					RedSHA        string   `json:"red_sha"`
					FailingChecks []string `json:"failing_checks"`
				}
				if err := json.Unmarshal([]byte(payload), &p); err != nil {
					events.Close()
					return landingHistoryPage{}, fmt.Errorf("event %d: %w", seq, err)
				}
				if p.Step == "conflict" && p.FixRunID != "" {
					repairs[objectID] = p.FixRunID
				}
				if p.Step == "trunk-already-red" {
					at := ts
					out = append(out, landingRow{Kind: "acquittal", ItemID: p.ItemID, RunID: objectID,
						Result: p.Step, EventSeq: seq, AtMS: &at, EpistemicState: stateObserved,
						FixerItem: p.FixerItem, RedSHA: p.RedSHA, FailingChecks: p.FailingChecks})
				}
			}
		}
		if err := events.Err(); err != nil {
			events.Close()
			return landingHistoryPage{}, err
		}
		events.Close()
	}

	// Both sources are sequence ordered independently. Merge their bounded windows, keep
	// the newest limit rows, and use the oldest retained sequence as the next keyset.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].EventSeq != out[j].EventSeq {
			return out[i].EventSeq > out[j].EventSeq
		}
		return out[i].LandingID > out[j].LandingID
	})
	more := len(out) > q.limit
	if more {
		out = out[:q.limit]
	}
	if len(out) == 0 {
		return landingHistoryPage{Rows: []landingRow{}, NextCursor: ""}, nil
	}
	page := landingHistoryPage{Rows: out, NextCursor: archiveCursor(out[len(out)-1].EventSeq, more)}
	if err := enrichLandingHistoryPage(r, page.Rows, repairs); err != nil {
		return landingHistoryPage{}, err
	}
	// Preserve the historical endpoint's oldest-first presentation within each page.
	sort.SliceStable(page.Rows, func(i, j int) bool {
		if (page.Rows[i].AtMS == nil) != (page.Rows[j].AtMS == nil) {
			return page.Rows[i].AtMS != nil
		}
		return page.Rows[i].EventSeq < page.Rows[j].EventSeq
	})
	withGaps := make([]landingRow, 0, len(page.Rows)+1)
	var previous *landingRow
	for _, row := range page.Rows {
		if row.Kind == "landing" {
			if previous != nil && previous.TrunkAfter != row.TrunkBefore {
				withGaps = append(withGaps, landingRow{Kind: "gap", TrunkBefore: previous.TrunkAfter, TrunkAfter: row.TrunkBefore, EpistemicState: stateUnobservedSeam})
			}
			copy := row
			previous = &copy
		}
		withGaps = append(withGaps, row)
	}
	page.Rows = withGaps
	return page, nil
}

func enrichLandingHistoryPage(r *store.Reader, out []landingRow, repairs map[string]string) error {
	itemIDs, runIDs, seqs := []string{}, []string{}, []int64{}
	seenItems, seenRuns := map[string]bool{}, map[string]bool{}
	for _, row := range out {
		if row.ItemID != "" && !seenItems[row.ItemID] {
			seenItems[row.ItemID] = true
			itemIDs = append(itemIDs, row.ItemID)
		}
		if row.RunID != "" && !seenRuns[row.RunID] {
			seenRuns[row.RunID] = true
			runIDs = append(runIDs, row.RunID)
		}
		if fixRunID := repairs[row.RunID]; fixRunID != "" && !seenRuns[fixRunID] {
			seenRuns[fixRunID] = true
			runIDs = append(runIDs, fixRunID)
		}
		if row.Kind == "landing" {
			seqs = append(seqs, row.EventSeq)
		}
	}
	if len(seqs) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(seqs)), ",")
		args := make([]any, len(seqs))
		for i, seq := range seqs {
			args[i] = seq
		}
		rows, err := r.Query(`SELECT seq, ts FROM events WHERE kind = 'land.landing' AND seq IN (`+marks+`)`, args...)
		if err != nil && !isMissingTable(err) {
			return err
		}
		clocks := map[int64]int64{}
		if err == nil {
			for rows.Next() {
				var seq, ts int64
				if err := rows.Scan(&seq, &ts); err != nil {
					rows.Close()
					return err
				}
				clocks[seq] = ts
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		for i := range out {
			if ms, ok := clocks[out[i].EventSeq]; ok && out[i].Kind == "landing" {
				out[i].AtMS = &ms
				out[i].EpistemicState = stateObserved
			}
		}
	}
	passes := map[string]string{}
	if len(runIDs) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(runIDs)), ",")
		args := make([]any, len(runIDs))
		for i, id := range runIDs {
			args[i] = id
		}
		rows, err := r.Query(`SELECT run_id, dispatched_at FROM dispatches WHERE run_id IN (`+marks+`)`, args...)
		if err != nil && !isMissingTable(err) {
			return err
		}
		if err == nil {
			for rows.Next() {
				var id string
				var at int64
				if err := rows.Scan(&id, &at); err != nil {
					rows.Close()
					return err
				}
				passes[id] = time.UnixMilli(at).UTC().Format("20060102T150405Z")
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
	}
	for runID, fixRunID := range repairs {
		if passes[fixRunID] == "" {
			passes[fixRunID] = passes[runID]
		}
	}
	items, err := readItemsByIDs(r, itemIDs)
	if err != nil && !isMissingTable(err) {
		return err
	}
	byItem := map[string]storeItem{}
	for _, item := range items {
		byItem[item.ItemID] = item
	}
	splits, err := readSplitsForItems(r, itemIDs)
	if err != nil && !isMissingTable(err) {
		return err
	}
	parts := splitPartIndex(splits)
	for i := range out {
		out[i].PassID = passes[out[i].RunID]
		if fixRunID := repairs[out[i].RunID]; fixRunID != "" {
			out[i].FixRunID = fixRunID
			if passes[fixRunID] == "" {
				passes[fixRunID] = out[i].PassID
			}
		}
		if item, ok := byItem[out[i].ItemID]; ok {
			out[i].ItemTitle = item.Title
			out[i].Category = item.Category
			out[i].RoadmapMilestone = item.RoadmapMilestone
		}
		if member, ok := parts[out[i].ItemID]; ok {
			out[i].ParentID = member.ParentID
			out[i].PartLabel = member.Label
			if parent, ok := byItem[member.ParentID]; ok {
				out[i].ParentTitle = parent.Title
			}
		}
	}
	return nil
}
