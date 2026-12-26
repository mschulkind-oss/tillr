package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// milestoneAnchor is the permanent ID line written directly under a milestone heading, for example
// <a id="ms-ticket-zero"></a>. The ID is the name a cutoff stores, so the heading text can change.
var milestoneAnchor = regexp.MustCompile(`^\s*<a id="(ms-[a-z0-9][a-z0-9-]*)"></a>\s*$`)

// roadmapMilestones lists the ## headings of one roadmap in file order, each with the ms- ID on
// the first non-blank line under it, if that line is one. Headings inside code fences are skipped.
func roadmapMilestones(doc SyncDocument) []heavy.RoadmapMilestone {
	lines := splitLines(doc.Content)
	fence := fenceState{}
	var out []heavy.RoadmapMilestone
	for i, line := range lines {
		if fence.step(line) {
			continue
		}
		h := headingLine.FindStringSubmatch(line)
		if h == nil || len(h[1]) != 2 {
			continue
		}
		m := heavy.RoadmapMilestone{
			RoadmapFile: doc.Path,
			Position:    len(out) + 1,
			Heading:     strings.TrimSpace(strings.TrimRight(h[2], "#")),
			Line:        i + 1,
		}
		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) == "" {
				continue
			}
			if a := milestoneAnchor.FindStringSubmatch(next); a != nil {
				m.ID = a[1]
			}
			break
		}
		out = append(out, m)
	}
	return out
}

// milestoneRecords is what one sync writes to the roadmap milestone table: the rows of every
// roadmap file it scanned, the files whose old rows it replaces, and every row that remains.
type milestoneRecords struct {
	rows    []heavy.RoadmapMilestone
	clear   []string
	current []heavy.RoadmapMilestone
}

// scanRoadmapMilestones reads the milestones of the roadmaps this sync covers. It refuses a
// milestone ID that two places use, in one roadmap or across roadmaps, and names both places. It
// reads only; the write happens inside the sync transaction.
func scanRoadmapMilestones(r *store.Reader, in SyncInput) (milestoneRecords, error) {
	var out milestoneRecords
	scanned := map[string]bool{}
	for _, d := range in.Documents {
		if !isRoadmap(d.Path, in.Roadmaps) {
			continue
		}
		scanned[d.Path] = true
		out.rows = append(out.rows, roadmapMilestones(d)...)
	}
	var stored []heavy.RoadmapMilestone
	if r != nil {
		var err error
		if stored, err = heavy.ReadRoadmapMilestones(r); err != nil {
			return milestoneRecords{}, Internalf("reading the stored roadmap milestones: %v", err)
		}
	}
	clearing := map[string]bool{}
	for file := range scanned {
		clearing[file] = true
	}
	if len(in.Roadmaps) == 0 {
		// A whole sync owns every roadmap, so a roadmap that was removed loses its rows too.
		for _, m := range stored {
			clearing[m.RoadmapFile] = true
		}
	}
	for file := range clearing {
		out.clear = append(out.clear, file)
	}
	sort.Strings(out.clear)
	out.current = append(out.current, out.rows...)
	for _, m := range stored {
		if !clearing[m.RoadmapFile] {
			out.current = append(out.current, m)
		}
	}
	if err := checkMilestoneIDs(out.current); err != nil {
		return milestoneRecords{}, err
	}
	return out, nil
}

// checkMilestoneIDs refuses a milestone ID that two headings use. A cutoff names one milestone by its
// ID, so a shared ID would have no single meaning.
func checkMilestoneIDs(rows []heavy.RoadmapMilestone) error {
	first := map[string]heavy.RoadmapMilestone{}
	for _, m := range rows {
		if m.ID == "" {
			continue
		}
		if prev, ok := first[m.ID]; ok {
			return Usagef("roadmap milestone ID %q is on both %s:%d (%s) and %s:%d (%s); give each milestone its own ID",
				m.ID, prev.RoadmapFile, prev.Line, prev.Heading, m.RoadmapFile, m.Line, m.Heading)
		}
		first[m.ID] = m
	}
	return nil
}

// writeRoadmapMilestones replaces the scanned rows and keeps any ID-bearing milestone cutoff in step.
func writeRoadmapMilestones(tx *store.Tx, rec milestoneRecords) error {
	if err := heavy.ReplaceRoadmapMilestones(tx, rec.clear, rec.rows); err != nil {
		return Internalf("recording the roadmap milestones: %v", err)
	}
	return refreshMilestoneCutoff(tx, rec.current)
}

// refreshMilestoneCutoff updates the stored milestone cutoff from the roadmap rows. A cutoff that
// stores an ID takes the heading, file and position its ID now has. A cutoff stored by heading gains
// the ID when exactly one milestone with an ID has that heading. An ID missing from the roadmap leaves
// the stored place as it is.
func refreshMilestoneCutoff(tx *store.Tx, rows []heavy.RoadmapMilestone) error {
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil {
		return Internalf("checking the stored cutoff: %v", err)
	}
	if !exists {
		return nil
	}
	var raw string
	err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key = ?`, heavy.CutoffKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return Internalf("reading the stored cutoff: %v", err)
	}
	var cutoff map[string]any
	if json.Unmarshal([]byte(raw), &cutoff) != nil || cutoff["kind"] != "milestone" {
		return nil
	}
	heading, _ := cutoff["milestone"].(string)
	id, _ := cutoff["milestone_id"].(string)
	var match *heavy.RoadmapMilestone
	switch {
	case id != "":
		for i := range rows {
			if rows[i].ID == id {
				match = &rows[i]
				break
			}
		}
	case heading != "":
		var found []int
		for i := range rows {
			if rows[i].ID != "" && rows[i].Heading == heading {
				found = append(found, i)
			}
		}
		if len(found) == 1 {
			match = &rows[found[0]]
		}
	}
	if match == nil {
		return nil
	}
	want := map[string]any{
		"milestone":    match.Heading,
		"milestone_id": match.ID,
		"roadmap_file": match.RoadmapFile,
		"position":     float64(match.Position),
	}
	changed := false
	for key, value := range want {
		if cutoff[key] != value {
			cutoff[key] = value
			changed = true
		}
	}
	if !changed {
		return nil
	}
	body, err := json.Marshal(cutoff)
	if err != nil {
		return Internalf("encoding the stored cutoff: %v", err)
	}
	if _, err := tx.Exec(`UPDATE drain_runtime_config SET value_json = ? WHERE key = ?`, string(body), heavy.CutoffKey); err != nil {
		return Internalf("updating the stored cutoff: %v", err)
	}
	return nil
}
