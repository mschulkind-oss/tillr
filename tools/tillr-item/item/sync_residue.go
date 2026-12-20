// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// item_sync_residue holds only the last whole writing sync's observation, not an event.
// Its singleton key enforces one row; the caller's sync transaction replaces it atomically.
func init() {
}

func replaceSyncResidue(tx *store.Tx, report SyncReport, at time.Time) error {
	open, err := json.Marshal(report.UnsharedOpenIDs)
	if err != nil {
		return err
	}
	stale, err := json.Marshal(report.StaleDocBlockIDs)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO item_sync_residue(singleton,synced_at,unshared_open_ids,unshared_open_oldest,stale_doc_block_ids)
 VALUES(1,?,?,?,?) ON CONFLICT(singleton) DO UPDATE SET
 synced_at=excluded.synced_at, unshared_open_ids=excluded.unshared_open_ids,
 unshared_open_oldest=excluded.unshared_open_oldest, stale_doc_block_ids=excluded.stale_doc_block_ids`,
		at.UTC().Format(time.RFC3339Nano), string(open), report.UnsharedOpenOldest, string(stale))
	if err != nil {
		return err
	}
	return nil
}

func replaceSyncSkippedRoadmapEntries(tx *store.Tx, report SyncReport, partial bool, roadmaps []string) error {
	if partial {
		if len(roadmaps) == 0 {
			return nil
		}
		for _, roadmap := range roadmaps {
			if _, err := tx.Exec(`DELETE FROM item_sync_skipped_roadmap_entries WHERE roadmap=?`, roadmap); err != nil {
				return err
			}
		}
	} else if _, err := tx.Exec(`DELETE FROM item_sync_skipped_roadmap_entries`); err != nil {
		return err
	}
	for _, entry := range report.SkippedRoadmapEntries {
		if _, err := tx.Exec(`INSERT INTO item_sync_skipped_roadmap_entries(roadmap,heading,line,title,path,reason) VALUES(?,?,?,?,?,?)`,
			entry.Roadmap, entry.Heading, entry.Line, entry.Title, entry.Path, entry.Reason); err != nil {
			return err
		}
	}
	return nil
}

// ReadSyncSkippedRoadmapEntries returns the last whole sync's explicit roadmap omissions.
func ReadSyncSkippedRoadmapEntries(r *store.Reader) ([]SyncSkippedRoadmapEntry, error) {
	rows, err := r.Query(`SELECT roadmap,heading,line,title,path,reason FROM item_sync_skipped_roadmap_entries ORDER BY roadmap,line,path`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return []SyncSkippedRoadmapEntry{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := []SyncSkippedRoadmapEntry{}
	for rows.Next() {
		var entry SyncSkippedRoadmapEntry
		if err := rows.Scan(&entry.Roadmap, &entry.Heading, &entry.Line, &entry.Title, &entry.Path, &entry.Reason); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
