package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A fork lane's checkout is a repository of its own under .forks/lanes/, and the worktree
// collector deletes it with the lane. Seen 2026-11-28: drain.work-preserved named that
// checkout, the collector removed it 87 seconds later, and the preserved commit — with the
// worker's own commit under it — was in no repository at all. The preserved ref must live
// in a repository the collector never deletes, and the event must name that repository.
func TestForkPreservedWorkSurvivesLaneCollection(t *testing.T) {
	f, l, c := heldForkFixture(t)
	ctx := context.Background()
	writeForkFile(t, filepath.Join(c.Worktree, "candidate.txt"), "uncommitted worker edit\n")
	if err := l.preserveWorkFromBase(ctx, c.LaneID, c.RunID, c.BaseSHA, "held for the operator"); err != nil {
		t.Fatal(err)
	}
	ref := preservedPrefix + c.RunID

	var p PreservedWork
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, workPreservedKind, c.RunID).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &p)
	})
	if p.Ref != ref || filepath.Clean(p.Repository) != filepath.Clean(f.root) {
		t.Fatalf("drain.work-preserved names %s in %q, want %s in the main repository %q", p.Ref, p.Repository, ref, f.root)
	}

	if err := l.deleteEndedItemWorktree(ctx, endedLaneCandidate{lane: c.LaneID, runID: c.RunID, itemID: c.ItemID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Worktree); !os.IsNotExist(err) {
		t.Fatalf("collection left the fork lane checkout in place: %v", err)
	}
	if got := runGit(t, p.Repository, "show", ref+":candidate.txt"); got != "uncommitted worker edit" {
		t.Fatalf("preserved edit after collection = %q", got)
	}
	if got := runGit(t, p.Repository, "rev-parse", ref+"^1"); got != c.HeadSHA {
		t.Fatalf("preserved commit's parent = %s, want the worker's commit %s", got, c.HeadSHA)
	}
	if got := runGit(t, p.Repository, "cat-file", "-t", c.HeadSHA); got != "commit" {
		t.Fatalf("worker's commit after collection: %q", got)
	}
}
