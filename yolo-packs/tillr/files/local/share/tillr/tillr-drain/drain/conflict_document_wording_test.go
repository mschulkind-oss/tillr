package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A conflict record with no body reference does not mean the item has no document
// (TILLR-291): a boundary-no-split conflict never carries one, and an item may name its
// design document while its conflict does not. The row shows the recorded reason and a
// runnable retry instead of telling the operator to name a document that exists.
func TestWhyConflictWithoutBodyRefDoesNotDenyTheDocument(t *testing.T) {
	const design = "docs/design/adapt-branches.md"
	noSplitText := "Run run-old was refused by the fence (boundary-scope-escape) after the design seat answered SPLIT-ANSWER: no-split, so the cohesive change cannot be split to fit."
	for _, tc := range []struct {
		name, conflictPrefix, text, designDoc string
		wantMover                             string
	}{
		{"boundary no-split", "boundary-no-split-", noSplitText, design, "allowed_paths"},
		{"boundary no-split without a design doc", "boundary-no-split-", noSplitText, "", "allowed_paths"},
		{"other conflict on a documented item", "conflict-", "The two criteria contradict each other.", design, design},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
			runID := d.RunRequest.RunID
			if err := os.MkdirAll(RunDir(f.root, runID), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(RunDir(f.root, runID), ItemBaseSHAFile), l.laneBase(d.LaneID)+"\n")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, tc.designDoc, d.ItemID); err != nil {
					return err
				}
				return item.RecordConflict(tx, item.Conflict{
					ConflictID: tc.conflictPrefix + runID, ItemID: d.ItemID, RunID: runID, Text: tc.text,
					Status: "whale", WaitingOn: "whale", Mover: "whale", BlockedCriteria: []string{},
				}, l.cfg.Now())
			})
			if err := l.markExamined(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				answer, err := Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				for _, row := range answer.Rows {
					if row.ItemID != d.ItemID {
						continue
					}
					if row.Reason != ReasonConflictWhale {
						t.Fatalf("reason = %q, want %q", row.Reason, ReasonConflictWhale)
					}
					if strings.Contains(row.Why, "no document exists") || strings.Contains(row.Mover, "name or triage") {
						t.Fatalf("row denies the document: why=%q mover=%q", row.Why, row.Mover)
					}
					if strings.Count(row.Why, tc.text) != 1 {
						t.Fatalf("why = %q, want the recorded reason once", row.Why)
					}
					if !strings.Contains(row.Mover, tc.wantMover) || !strings.Contains(row.Mover, "tillr drain retry --item "+d.ItemID+" --run "+runID) {
						t.Fatalf("mover = %q, want %q and a runnable retry", row.Mover, tc.wantMover)
					}
					return nil
				}
				t.Fatalf("no row for %s", d.ItemID)
				return nil
			})
		})
	}
}
