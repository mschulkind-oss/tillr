// Package milestonecutoff shares milestone membership and graph admission across drain and view.
package readiness

import (
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// MilestoneAdmittedSet returns milestone members through the selected numbered milestone,
// their transitive prerequisites, and their split descendants. Prerequisite and split expansion
// continue together until no additional item is admitted.
func MilestoneAdmittedSet(r *store.Reader, cutoff *heavy.MilestoneCutoff) (map[string]bool, error) {
	admitted := map[string]bool{}
	if cutoff == nil || cutoff.Kind != "milestone" || cutoff.Milestone == "" {
		return admitted, nil
	}
	cutoffN := milestoneNumber(cutoff.Milestone)
	rows, err := r.Query(`SELECT item_id, COALESCE(roadmap_milestone,'') FROM items`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, ms string
		if err := rows.Scan(&id, &ms); err != nil {
			rows.Close()
			return nil, err
		}
		n := milestoneNumber(ms)
		if (cutoffN > 0 && n > 0 && n <= cutoffN) || (cutoffN == 0 && ms == cutoff.Milestone) {
			admitted[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(admitted) == 0 {
		return admitted, nil
	}
	splits, err := item.ReadAllSplits(r)
	if err != nil {
		return nil, err
	}
	parts := item.SplitPartIndex(splits)
	for {
		before := len(admitted)
		ids := make([]string, 0, len(admitted))
		for id := range admitted {
			ids = append(ids, id)
		}
		query := `WITH RECURSIVE reach(id) AS (SELECT item_id FROM items WHERE item_id IN (` + strings.TrimRight(strings.Repeat("?,", len(ids)), ",") + `) UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id=reach.id WHERE COALESCE(NULLIF(e.kind,''),'blocked_by') != 'derived_from') SELECT id FROM reach`
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		reach, err := r.Query(query, args...)
		if err != nil && !strings.Contains(err.Error(), "no such table: item_edges") {
			return nil, err
		}
		if err == nil {
			for reach.Next() {
				var id string
				if err := reach.Scan(&id); err != nil {
					reach.Close()
					return nil, err
				}
				admitted[id] = true
			}
			if err := reach.Err(); err != nil {
				reach.Close()
				return nil, err
			}
			reach.Close()
		}
		for childID, membership := range parts {
			if admitted[membership.ParentID] && !admitted[childID] {
				admitted[childID] = true
			}
		}
		if len(admitted) == before {
			return admitted, nil
		}
	}
}

func milestoneNumber(value string) int {
	for i := 0; i < len(value); i++ {
		if value[i] != 'M' && value[i] != 'm' {
			continue
		}
		j := i + 1
		if j < len(value) && (value[j] == 'i' || value[j] == 'I') {
			for j < len(value) && (value[j] < '0' || value[j] > '9') {
				j++
			}
		} else if j < len(value) && value[j] == ' ' {
			j++
		}
		start := j
		for j < len(value) && value[j] >= '0' && value[j] <= '9' {
			j++
		}
		if j > start {
			n, _ := strconv.Atoi(value[start:j])
			return n
		}
	}
	return 0
}
