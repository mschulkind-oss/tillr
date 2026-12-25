// Package mechanic computes the live readings that sit beside the fixed [mechanic]
// thresholds (D-MC5): how far an item is from each escalation threshold in its current
// convergence epoch. It only observes; nothing here routes an item.
package mechanic

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// Standing and RulingRef mark the thresholds as fixed by owner ruling, not measured.
	Standing  = "fixed-by-ruling"
	RulingRef = "R-MC1"

	refusalKind  = "drain.refusal"
	seatMechanic = "mechanic"
)

// Anchor names the event that opened the item's current convergence epoch.
type Anchor struct {
	Kind string `json:"kind"`
	Seq  int64  `json:"seq"`
}

// Count is one counted reading beside its threshold.
type Count struct {
	Reading   int64 `json:"reading"`
	Threshold int64 `json:"threshold"`
	Held      bool  `json:"held"`
}

// Causes is the distinct-cause reading.
type Causes struct {
	Count
	Causes []string `json:"causes"`
}

// Trunk is the caller-supplied unproved-landings reading, because it needs git.
type Trunk struct {
	Reading  int64  `json:"reading"`
	TrunkRed bool   `json:"trunk_red"`
	GreenSHA string `json:"green_sha,omitempty"`
	TrunkSHA string `json:"trunk_sha,omitempty"`
}

// TrunkReading is Trunk with its threshold and held flag.
type TrunkReading struct {
	Reading   int64  `json:"reading"`
	Threshold int64  `json:"threshold"`
	TrunkRed  bool   `json:"trunk_red"`
	Held      bool   `json:"held"`
	GreenSHA  string `json:"green_sha,omitempty"`
	TrunkSHA  string `json:"trunk_sha,omitempty"`
}

// Readings is the `mechanic_readings` object recorded on a candidate-verdict refusal.
type Readings struct {
	EpochAnchor           Anchor       `json:"epoch_anchor"`
	Standing              string       `json:"standing"`
	RulingRef             string       `json:"ruling_ref"`
	NonConvergingRefusals Count        `json:"non_converging_refusals"`
	DistinctFailingCauses Causes       `json:"distinct_failing_causes"`
	UnprovedTrunkLandings TrunkReading `json:"unproved_trunk_landings"`
	MechanicRefusals      Count        `json:"mechanic_refusals"`
}

// rec is the part of a store event the epoch walk reads.
type rec struct {
	seq     int64
	kind    string
	objID   string
	payload map[string]json.RawMessage
	raw     []byte
}

func (e rec) str(key string) string {
	var s string
	_ = json.Unmarshal(e.payload[key], &s)
	return s
}

// resetsEpoch reports whether e starts a new convergence epoch for item id. answers holds
// the answers already recorded for the item, so a repeated answer does not start one (D-MC11).
func resetsEpoch(e rec, id string, answers *item.AnswerEpochs) bool {
	switch e.kind {
	case "item.add", "item.wait-released":
		return e.objID == id
	case "item.update":
		if e.objID != id {
			return false
		}
		var w struct {
			Source string `json:"source"`
		}
		_ = json.Unmarshal(e.payload["waiting_on"], &w)
		return w.Source == "split"
	case "item.split-answer":
		return e.objID == id && e.str("status") == "split"
	case "item.conflict":
		// An answer the item already recorded is a rewrite, not a new answer. Stage
		// claims close an answered conflict and a refused stage restores it, so the
		// reopened record repeats the answer (D-MC11, D-SCH2).
		return e.objID == id && answers.Starts(e.raw)
	case "drain.stale-base":
		return e.str("item_id") == id
	}
	return false
}

// nonCandidateLand names the lander answers that say nothing about the candidate.
var nonCandidateLand = []string{"verdict-error", "trunk-worktree-uncommitted", "trunk-rewritten", "already-on-trunk"}

// ChargesStep reports whether a drain.refusal with the given step and detail is a
// candidate verdict that charges the item's convergence epoch (Landing Principle 5:
// only verdicts charge). Machinery endings (gate-no-verdict, verify-no-verdict,
// gate-stall-rerun), infrastructure attempts, quota pauses and lander errors that
// are not the candidate's do not.
func ChargesStep(step, detail string) bool {
	switch step {
	case "gate", "verify-not-done", "conflict", "reverted":
		return true
	case "land":
		for _, reason := range nonCandidateLand {
			if strings.Contains(detail, reason) {
				return false
			}
		}
		return true
	}
	return false
}

func charges(e rec) bool {
	return ChargesStep(e.str("step"), e.str("detail"))
}

func causesOf(e rec) []string {
	var causes []struct {
		Cause string `json:"cause"`
	}
	_ = json.Unmarshal(e.payload["refusal_causes"], &causes)
	var out []string
	for _, c := range causes {
		if c.Cause != "" {
			out = append(out, c.Cause)
		}
	}
	if e.str("step") == "conflict" {
		var paths []string
		_ = json.Unmarshal(e.payload["conflict_paths"], &paths)
		for _, p := range paths {
			out = append(out, "conflict:"+p)
		}
	}
	return out
}

// Compute reads the item's events and returns its readings for the current epoch.
func Compute(r *store.Reader, itemID string, m settings.MechanicSettings, trunk Trunk) (Readings, error) {
	return ComputeWith(r, itemID, m, trunk, nil)
}

// ComputeWith is Compute counting one more refusal payload that is not stored yet, so a
// refusal can carry readings that include itself.
func ComputeWith(r *store.Reader, itemID string, m settings.MechanicSettings, trunk Trunk, pending json.RawMessage) (Readings, error) {
	rows, err := r.Query(`SELECT seq, kind, COALESCE(object_id,''), payload FROM events
 WHERE kind IN ('item.add','item.update','item.split-answer','item.conflict','item.wait-released','drain.stale-base','drain.refusal')
   AND (object_id = ? OR (json_valid(payload) AND json_extract(payload,'$.item_id') = ?))
 ORDER BY seq`, itemID, itemID)
	if err != nil {
		return Readings{}, err
	}
	defer rows.Close()
	out := Readings{Standing: Standing, RulingRef: RulingRef}
	causes := map[string]bool{}
	reset := func(a Anchor) {
		out.EpochAnchor = a
		out.NonConvergingRefusals.Reading, out.MechanicRefusals.Reading = 0, 0
		causes = map[string]bool{}
	}
	var recs []rec
	for rows.Next() {
		var e rec
		var raw []byte
		if err := rows.Scan(&e.seq, &e.kind, &e.objID, &raw); err != nil {
			return Readings{}, err
		}
		e.raw = raw
		_ = json.Unmarshal(raw, &e.payload)
		recs = append(recs, e)
	}
	if err := rows.Err(); err != nil {
		return Readings{}, err
	}
	if len(pending) != 0 {
		e := rec{kind: refusalKind}
		_ = json.Unmarshal(pending, &e.payload)
		recs = append(recs, e)
	}
	var answers item.AnswerEpochs
	for _, e := range recs {
		if e.kind == refusalKind {
			// A refusal names its item in the payload; a run-keyed object_id is not the item.
			if e.str("item_id") != itemID || !charges(e) {
				continue
			}
			if e.str("seat") == seatMechanic {
				out.MechanicRefusals.Reading++
				continue
			}
			out.NonConvergingRefusals.Reading++
			for _, c := range causesOf(e) {
				causes[c] = true
			}
			continue
		}
		if resetsEpoch(e, itemID, &answers) {
			reset(Anchor{Kind: e.kind, Seq: e.seq})
		}
	}
	out.NonConvergingRefusals.Threshold = m.NonConvergingRefusals
	out.NonConvergingRefusals.Held = out.NonConvergingRefusals.Reading >= m.NonConvergingRefusals
	out.DistinctFailingCauses.Causes = make([]string, 0, len(causes))
	for c := range causes {
		out.DistinctFailingCauses.Causes = append(out.DistinctFailingCauses.Causes, c)
	}
	sort.Strings(out.DistinctFailingCauses.Causes)
	out.DistinctFailingCauses.Reading = int64(len(causes))
	out.DistinctFailingCauses.Threshold = m.DistinctFailingCauses
	out.DistinctFailingCauses.Held = out.DistinctFailingCauses.Reading >= m.DistinctFailingCauses
	out.UnprovedTrunkLandings = TrunkReading{Reading: trunk.Reading, Threshold: m.UnprovedTrunkLandings, TrunkRed: trunk.TrunkRed, GreenSHA: trunk.GreenSHA, TrunkSHA: trunk.TrunkSHA,
		Held: trunk.TrunkRed && trunk.Reading >= m.UnprovedTrunkLandings}
	out.MechanicRefusals.Threshold = m.MechanicRefusalLimit
	out.MechanicRefusals.Held = out.MechanicRefusals.Reading >= m.MechanicRefusalLimit
	return out, nil
}

// String names the readings briefly for logs.
func (r Readings) String() string {
	return fmt.Sprintf("refusals=%d causes=%d unproved=%d mechanic=%d", r.NonConvergingRefusals.Reading, r.DistinctFailingCauses.Reading, r.UnprovedTrunkLandings.Reading, r.MechanicRefusals.Reading)
}
