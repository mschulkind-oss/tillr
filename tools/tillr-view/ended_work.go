package main

import (
	"encoding/json"

	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

// Event kinds the drain appends when an ended-work save is given a disposition or its ref
// is pruned. The drain keeps their payload types internal, so the view reads the fields it
// shows.
const (
	endedDisposedKind = "drain.ended-work-disposed"
	endedPrunedKind   = "drain.ended-work-pruned"
)

// endedWorkView is one unpruned refs/tillr/ended/<run> save: work found in the lane of an
// item that had already ended. It is recovery evidence, never a candidate to land.
type endedWorkView struct {
	RunID       string `json:"run_id"`
	ItemID      string `json:"item_id"`
	ItemState   string `json:"item_state"`
	Ref         string `json:"ref"`
	IndexRef    string `json:"index_ref,omitempty"`
	Reason      string `json:"reason"`
	Summary     string `json:"summary"`
	Files       int    `json:"files"`
	Bytes       int64  `json:"bytes"`
	Disposition string `json:"disposition"`
	HoldRef     string `json:"hold_ref,omitempty"`
	TargetItem  string `json:"target_item,omitempty"`
	Inspect     string `json:"inspect"`
}

// readEndedWorkFor projects the saves that keep matches, drops those whose ref a later
// drain.ended-work-pruned removed, and attaches the latest disposition of each run.
func readEndedWorkFor(r *store.Reader, keep func(preserved.EndedWorkSaved) bool) ([]endedWorkView, error) {
	saved, err := preserved.ReadEndedWork(r)
	if isMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pruned := map[string]bool{}
	disposed := map[string]struct{ Disposition, HoldRef, TargetItem string }{}
	for _, kind := range []string{endedPrunedKind, endedDisposedKind} {
		events, err := r.EventsOfKind(0, kind)
		if isMissingTable(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			var p struct {
				RunID       string `json:"run_id"`
				Ref         string `json:"ref"`
				Disposition string `json:"disposition"`
				HoldRef     string `json:"hold_ref"`
				TargetItem  string `json:"target_item"`
			}
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, err
			}
			if kind == endedPrunedKind {
				pruned[p.RunID] = true
			} else {
				disposed[p.RunID] = struct{ Disposition, HoldRef, TargetItem string }{p.Disposition, p.HoldRef, p.TargetItem}
			}
		}
	}
	out := []endedWorkView{}
	for _, p := range saved {
		if pruned[p.RunID] || !keep(p) {
			continue
		}
		files := p.FilesTotal
		if files == 0 {
			files = len(p.Files)
		}
		v := endedWorkView{RunID: p.RunID, ItemID: p.ItemID, ItemState: p.ItemState, Ref: p.Ref, IndexRef: p.IndexRef,
			Reason: p.Reason, Summary: p.Summary, Files: files, Bytes: p.KeptBytes, Disposition: "undisposed",
			Inspect: "git show --stat " + p.Ref}
		if d, ok := disposed[p.RunID]; ok {
			v.Disposition, v.HoldRef, v.TargetItem = d.Disposition, d.HoldRef, d.TargetItem
		}
		out = append(out, v)
	}
	return out, nil
}

// readPreservedWorkFor is the item page's refs/tillr/preserved/<run> records.
func readPreservedWorkFor(r *store.Reader, itemID string) ([]preserved.PreservedWork, error) {
	saved, err := preserved.ReadPreservedWork(r)
	if isMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []preserved.PreservedWork
	for _, p := range saved {
		if p.ItemID == itemID {
			out = append(out, p)
		}
	}
	return out, nil
}
