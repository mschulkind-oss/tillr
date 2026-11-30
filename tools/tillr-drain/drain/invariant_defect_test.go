package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// invariantDefects answers the defect items the invariant check filed, with the items
// that wait on each.
func invariantDefects(t *testing.T, storePath string) map[string][]string {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := map[string][]string{}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id FROM items WHERE item_id LIKE ? ORDER BY item_id`, DefectItemPrefix+"%")
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		for _, id := range ids {
			out[id] = nil
			edges, err := r.Query(`SELECT item_id FROM item_edges WHERE blocked_by = ? ORDER BY item_id`, id)
			if err != nil {
				return err
			}
			for edges.Next() {
				var w string
				if err := edges.Scan(&w); err != nil {
					edges.Close()
					return err
				}
				out[id] = append(out[id], w)
			}
			edges.Close()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInvariantDefectFiledForMissingRegisteredWorktreeWithoutRepair(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	work := filepath.Join(l.cfg.LaneRoot, "item-a", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", work)
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	l.checkInvariants(ctx, "startup")
	got := invariantDefects(t, f.storePath)
	if len(got) != 1 {
		t.Fatalf("defect items = %v, want exactly one", got)
	}
	for id, waiting := range got {
		if len(waiting) != 1 || waiting[0] != "item-a" {
			t.Fatalf("%s is waited on by %v, want item-a", id, waiting)
		}
	}
	// A second look at the same state files nothing new, and the registration is left as found.
	l.checkInvariants(ctx, "settlement")
	if again := invariantDefects(t, f.storePath); len(again) != 1 {
		t.Fatalf("a second check filed %v, want the one item", again)
	}
	if list := runGit(t, f.root, "worktree", "list", "--porcelain"); !strings.Contains(list, work) {
		t.Fatalf("the registration was repaired: %s", list)
	}
}

// A loop whose definition skips Git never lists worktrees, so a registration the listing
// would flag files nothing there.
func TestInvariantCheckSkipsWorktreeListingWhenNonLanding(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	work := filepath.Join(l.cfg.LaneRoot, "item-a", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", work)
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	l.nonLanding = true
	l.checkInvariants(ctx, "startup")
	if got := invariantDefects(t, f.storePath); len(got) != 0 {
		t.Fatalf("a non-landing loop filed %v from a worktree listing", got)
	}
}

func TestInvariantDefectFiledForBlockedByCycle(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a','item-b','blocked_by'), ('item-b','item-a','blocked_by')`)
		return err
	})
	l.checkInvariants(ctx, "settlement")
	l.checkInvariants(ctx, "settlement")
	got := invariantDefects(t, f.storePath)
	if len(got) != 1 {
		t.Fatalf("defect items = %v, want one for the one cycle", got)
	}
	for _, waiting := range got {
		if strings.Join(waiting, ",") != "item-a,item-b" {
			t.Fatalf("waiting = %v, want both cycle members", waiting)
		}
	}
}

func TestInvariantDefectIgnoresWorktreeTheDrainDoesNotOwn(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	// A registration outside the lane root and the store directory is not the drain's.
	outside := filepath.Join(t.TempDir(), "elsewhere")
	runGit(t, f.root, "worktree", "add", "--detach", outside)
	if err := os.RemoveAll(outside); err != nil {
		t.Fatal(err)
	}
	l.checkInvariants(ctx, "startup")
	if got := invariantDefects(t, f.storePath); len(got) != 0 {
		t.Fatalf("a worktree the drain does not own filed %v", got)
	}
}

// A defect whose build seat no policy maps cannot be built, so the item it was filed
// about does not wait on it: the report is filed and the stall is not.
func TestInvariantDefectWithUnmappedSeatDoesNotBlockItem(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a','item-b','blocked_by'), ('item-b','item-a','blocked_by')`)
		return err
	})
	l.checkInvariants(ctx, "settlement")
	got := invariantDefects(t, f.storePath)
	if len(got) != 1 {
		t.Fatalf("defect items = %v, want one filed", got)
	}
	for id, waiting := range got {
		if len(waiting) != 0 {
			t.Fatalf("%s is waited on by %v, want no item blocked by an unbuildable defect", id, waiting)
		}
	}
}

// An item not yet offered a lane in this loop session is not an idle-lane violation,
// even when its updated_at is older than the idle grace window. Once offered a lane,
// sitting idle past the grace window does file a defect.
func TestInvariantIdleLaneSkipsItemNotYetOfferedLane(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	old := l.cfg.Now().Add(-time.Hour).UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET updated_at = ? WHERE item_id = 'item-a'`, old); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO lanes (lane_id, state) VALUES ('lane-1', 'idle')`)
		return err
	})
	l.checkInvariants(ctx, "startup")
	if got := invariantDefects(t, f.storePath); len(got) != 0 {
		t.Fatalf("item not yet offered a lane filed %v", got)
	}
	l.mu.Lock()
	l.stageLaunch.MarkOffered("item-a")
	l.mu.Unlock()
	l.checkInvariants(ctx, "settlement")
	if got := invariantDefects(t, f.storePath); len(got) != 1 {
		t.Fatalf("offered item sitting idle filed %v, want 1 defect", got)
	}
}
