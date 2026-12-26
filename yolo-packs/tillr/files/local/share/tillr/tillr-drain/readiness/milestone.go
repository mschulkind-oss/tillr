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
	if cutoff == nil || cutoff.Kind != "milestone" || (cutoff.Milestone == "" && cutoff.MilestoneID == "") {
		return admitted, nil
	}
	var err error
	if cutoff.MilestoneID != "" {
		err = seedByPosition(r, cutoff, admitted)
	} else {
		err = seedByHeading(r, cutoff, admitted)
	}
	if err != nil {
		return nil, err
	}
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

// seedByHeading admits the items whose milestone heading has the cutoff's number or, when it has
// none, its exact text. A cutoff stored before milestone IDs keeps this rule.
func seedByHeading(r *store.Reader, cutoff *heavy.MilestoneCutoff, admitted map[string]bool) error {
	cutoffN := milestoneNumber(cutoff.Milestone)
	rows, err := r.Query(`SELECT item_id, COALESCE(roadmap_milestone,'') FROM items`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, ms string
		if err := rows.Scan(&id, &ms); err != nil {
			rows.Close()
			return err
		}
		n := milestoneNumber(ms)
		if (cutoffN > 0 && n > 0 && n <= cutoffN) || (cutoffN == 0 && ms == cutoff.Milestone) {
			admitted[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	return nil
}

// seedByPosition admits the items whose milestone sits at or before the cutoff's milestone in the
// same roadmap file. The cutoff's milestone is found by its ID, so renaming or renumbering its
// heading changes nothing. If the ID is no longer in the roadmap, the place stored on the cutoff
// stays in force.
func seedByPosition(r *store.Reader, cutoff *heavy.MilestoneCutoff, admitted map[string]bool) error {
	milestones, err := heavy.ReadRoadmapMilestones(r)
	if err != nil {
		return err
	}
	file, position := cutoff.RoadmapFile, cutoff.Position
	for _, m := range milestones {
		if m.ID == cutoff.MilestoneID {
			file, position = m.RoadmapFile, m.Position
			break
		}
	}
	if file == "" || position == 0 {
		return nil
	}
	byPlace := map[string]heavy.RoadmapMilestone{}
	for _, m := range milestones {
		key := m.RoadmapFile + "\x00" + m.Heading
		if _, ok := byPlace[key]; !ok {
			byPlace[key] = m
		}
	}
	var hasFile int
	if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_file'`).Scan(&hasFile); err != nil {
		return err
	}
	fileColumn := `''`
	if hasFile > 0 {
		fileColumn = `COALESCE(roadmap_file,'')`
	}
	rows, err := r.Query(`SELECT item_id, ` + fileColumn + `, COALESCE(roadmap_milestone,'') FROM items`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, itemFile, ms string
		if err := rows.Scan(&id, &itemFile, &ms); err != nil {
			return err
		}
		m, ok := byPlace[itemFile+"\x00"+ms]
		if itemFile == "" || !ok {
			m, ok = uniqueMilestone(milestones, ms)
		}
		// A ## section that is not a milestone (no ID and no number) orders nothing, so work under
		// it is not admitted by position.
		if ok && isMilestoneRow(m) && m.RoadmapFile == file && m.Position <= position {
			admitted[id] = true
		}
	}
	return rows.Err()
}

// isMilestoneRow reports whether a ## heading is a milestone: it has a milestone ID, or its text
// carries a milestone number.
func isMilestoneRow(m heavy.RoadmapMilestone) bool {
	return m.ID != "" || milestoneNumber(m.Heading) > 0
}

// uniqueMilestone resolves free text to one milestone. The text must match exactly one
// milestone's ID or heading; anything else resolves to nothing.
func uniqueMilestone(milestones []heavy.RoadmapMilestone, text string) (heavy.RoadmapMilestone, bool) {
	if text == "" {
		return heavy.RoadmapMilestone{}, false
	}
	var found []heavy.RoadmapMilestone
	for _, m := range milestones {
		if m.ID == text || m.Heading == text {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		return heavy.RoadmapMilestone{}, false
	}
	return found[0], true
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
