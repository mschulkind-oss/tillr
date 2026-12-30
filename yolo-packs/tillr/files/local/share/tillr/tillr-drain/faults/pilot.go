package faults

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

const PilotBrokenCap = 3
const PilotCordHold = "pilot-line-stop"

type PilotCord struct {
	Cause    string   `json:"cause"`
	Rank     string   `json:"rank"`
	Affected []string `json:"affected"`
}

type PilotPressure struct {
	Threshold      int         `json:"threshold"`
	Parked         int         `json:"parked_backlog_count"`
	AdmittedBroken int         `json:"admitted_broken_count"`
	Cords          []PilotCord `json:"cords,omitempty"`
}

func (p PilotPressure) String() string {
	parts := []string{fmt.Sprintf("pilot: %d broken admitted (threshold %d); %d parked backlog", p.AdmittedBroken, p.Threshold, p.Parked)}
	for _, c := range p.Cords {
		parts = append(parts, fmt.Sprintf("%s at rank %s (%s)", c.Cause, c.Rank, strings.Join(c.Affected, ", ")))
	}
	return strings.Join(parts, "; ")
}

// Blocking applies each cord independently. A repair exception for one cord
// does not exempt it from a second cord.
func (p PilotPressure) Blocking(id, rank string, repairs []string) []PilotCord {
	var out []PilotCord
	for _, c := range p.Cords {
		if c.Rank == "" || (rank != "" && rank <= c.Rank) || slices.Contains(c.Affected, id) {
			continue
		}
		if slices.ContainsFunc(repairs, func(parent string) bool { return slices.Contains(c.Affected, parent) }) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func ReadPilotPressure(r *store.Reader) (PilotPressure, error) {
	p := PilotPressure{Threshold: PilotBrokenCap}
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='pilot_broken_facts')`).Scan(&exists); err != nil || !exists {
		return p, err
	}
	var hasLandings bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil {
		return p, err
	}
	q := `SELECT b.item_id,b.rank,b.cause,b.admitted,b.cord FROM pilot_broken_facts b JOIN items i USING(item_id)
 WHERE b.released=0 AND i.state NOT IN ('closed','dropped')
 AND NOT EXISTS(SELECT 1 FROM events e WHERE e.object_type='item' AND e.object_id=b.item_id AND e.kind='item.update' AND e.seq>b.recorded_seq
 AND (json_extract(e.payload,'$.lifecycle_action')='close' OR json_extract(e.payload,'$.waiting_on.source')='split'))`
	if hasLandings {
		q += ` AND NOT EXISTS(SELECT 1 FROM landings l WHERE l.item_id=b.item_id AND l.result='landed' AND l.event_seq>b.recorded_seq)`
	}

	rows, err := r.Query(q + ` ORDER BY b.rank='',b.rank,b.item_id,b.fact_id`)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	admitted, parked := map[string]bool{}, map[string]bool{}
	cap := PilotCord{Cause: "admitted-broken-item-cap"}
	for rows.Next() {
		var id, rank, cause string
		var a, cord bool
		if err := rows.Scan(&id, &rank, &cause, &a, &cord); err != nil {
			return p, err
		}
		if !a {
			parked[id] = true
			continue
		}
		if !admitted[id] {
			admitted[id] = true
			cap.Affected = append(cap.Affected, id)
			if rank != "" && (cap.Rank == "" || cap.Rank < rank) {
				cap.Rank = rank
			}
		}
		if cord {
			p.Cords = append(p.Cords, PilotCord{Cause: cause, Rank: rank, Affected: []string{id}})
		}
	}
	for id := range admitted {
		delete(parked, id)
	}
	p.Parked, p.AdmittedBroken = len(parked), len(admitted)
	if p.AdmittedBroken >= p.Threshold {
		p.Cords = append(p.Cords, cap)
	}
	return p, rows.Err()
}

// ReleasePilotFaultProof releases only pressure bound to the proved fault.
// Acknowledgment and ordinary fault clearing must not call this function.
func ReleasePilotFaultProof(tx *store.Tx, itemID string, faultSeq int64) error {
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='pilot_broken_facts')`).Scan(&exists); err != nil || !exists {
		return err
	}
	if faultSeq <= 0 {
		return nil
	}
	_, err := tx.Exec(`UPDATE pilot_broken_facts SET released=1 WHERE item_id=? AND fault_seq=? AND released=0`, itemID, faultSeq)
	return err
}
