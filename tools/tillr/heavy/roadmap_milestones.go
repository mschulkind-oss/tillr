package heavy

import (
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// RoadmapMilestonesDDL is the table that roadmap sync rewrites. It holds one row per `##`
// heading of each synced roadmap file. Position is the heading's 1-based ordinal among that
// file's `##` headings, and order inside one file is the only thing a cutoff compares.
const RoadmapMilestonesDDL = `CREATE TABLE IF NOT EXISTS roadmap_milestones (
  roadmap_file TEXT NOT NULL,
  position INTEGER NOT NULL,
  heading TEXT NOT NULL,
  milestone_id TEXT NOT NULL DEFAULT '',
  line INTEGER NOT NULL,
  PRIMARY KEY (roadmap_file, position)
)`

// RoadmapMilestone is one `##` milestone heading in a synced roadmap.
type RoadmapMilestone struct {
	RoadmapFile string
	Position    int
	Heading     string
	// ID is the permanent ms- anchor written under the heading, or "" when there is none.
	ID   string
	Line int
}

// ReadRoadmapMilestones returns every stored milestone row, ordered by file and position.
// A store with no table yet has no milestones.
func ReadRoadmapMilestones(r *store.Reader) ([]RoadmapMilestone, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='roadmap_milestones')`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	rows, err := r.Query(`SELECT roadmap_file, position, heading, milestone_id, line FROM roadmap_milestones ORDER BY roadmap_file, position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoadmapMilestone
	for rows.Next() {
		var m RoadmapMilestone
		if err := rows.Scan(&m.RoadmapFile, &m.Position, &m.Heading, &m.ID, &m.Line); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func init() {
	// The table is part of the store schema, so a migrated store has it and a sync never creates
	// it. Creating a table after migration changes the schema cookie, which makes the next open
	// migrate again.
	if err := store.RegisterDDL("heavy-roadmap-milestones", RoadmapMilestonesDDL); err != nil {
		panic(err)
	}
}

// ensureRoadmapMilestones creates the table only for a store that was migrated by a program that
// does not link this package. Every store migrated by a linked program already has it.
func ensureRoadmapMilestones(tx *store.Tx) error {
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='roadmap_milestones')`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := tx.Exec(RoadmapMilestonesDDL)
	return err
}

// ReplaceRoadmapMilestones deletes the rows of the files in clear, then inserts rows. Sync is
// the only caller. Rows of files that are not cleared stay as they are, so a partial sync
// leaves the other roadmaps alone.
func ReplaceRoadmapMilestones(tx *store.Tx, clear []string, rows []RoadmapMilestone) error {
	if err := ensureRoadmapMilestones(tx); err != nil {
		return err
	}
	for _, file := range clear {
		if _, err := tx.Exec(`DELETE FROM roadmap_milestones WHERE roadmap_file = ?`, file); err != nil {
			return err
		}
	}
	for _, m := range rows {
		if _, err := tx.Exec(`INSERT INTO roadmap_milestones(roadmap_file, position, heading, milestone_id, line) VALUES(?,?,?,?,?)`,
			m.RoadmapFile, m.Position, m.Heading, m.ID, m.Line); err != nil {
			return err
		}
	}
	return nil
}

// MilestoneBoundary selects the last live ranked member of a milestone cutoff. A cutoff that
// stores an ID finds its members through the roadmap rows of that ID, so a rename does not
// change them. A cutoff stored by heading matches the item heading text, as before. It returns
// sql.ErrNoRows when no live ranked member exists.
func MilestoneBoundary(r *store.Reader, cutoff *MilestoneCutoff) (string, string, error) {
	const order = `ORDER BY CASE WHEN rank GLOB 'r-*' THEN 0 ELSE 1 END, rank DESC, item_id DESC LIMIT 1`
	var itemID, rank string
	var err error
	if cutoff.MilestoneID == "" {
		err = r.QueryRow(
			`SELECT item_id, rank FROM items
WHERE roadmap_milestone = ? AND rank != ''
  AND state NOT IN ('landed', 'closed', 'resolved-elsewhere')
`+order,
			cutoff.Milestone,
		).Scan(&itemID, &rank)
	} else {
		err = r.QueryRow(
			`SELECT i.item_id, i.rank FROM items i
JOIN roadmap_milestones m ON m.roadmap_file = i.roadmap_file AND m.heading = i.roadmap_milestone
WHERE m.milestone_id = ? AND i.rank != ''
  AND i.state NOT IN ('landed', 'closed', 'resolved-elsewhere')
`+orderQualified,
			cutoff.MilestoneID,
		).Scan(&itemID, &rank)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", sql.ErrNoRows
		}
		return "", "", err
	}
	return itemID, rank, nil
}

// orderQualified is the boundary order with column names qualified for the joined query.
const orderQualified = `ORDER BY CASE WHEN i.rank GLOB 'r-*' THEN 0 ELSE 1 END, i.rank DESC, i.item_id DESC LIMIT 1`
