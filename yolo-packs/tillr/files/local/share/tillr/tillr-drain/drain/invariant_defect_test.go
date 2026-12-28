package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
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

func invariantAlerts(t *testing.T, storePath string) (alerts []invariants.AlertPayload, cleared []invariants.AlertClearedPayload) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, payload FROM events WHERE kind IN (?, ?) ORDER BY seq`, invariants.AlertKind, invariants.AlertClearedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var raw []byte
			if err := rows.Scan(&k, &raw); err != nil {
				return err
			}
			if k == invariants.AlertKind {
				var p invariants.AlertPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				alerts = append(alerts, p)
			} else {
				var p invariants.AlertClearedPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				cleared = append(cleared, p)
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return alerts, cleared
}

func markTillrSourceRepo(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "tools", "tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInvariantAlertEmittedForMissingRegisteredWorktreeWithoutRepair(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	markTillrSourceRepo(t, f.root)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	work := filepath.Join(l.cfg.LaneRoot, "item-a", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", work)
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	l.checkInvariants(ctx, "startup")
	if got := invariantDefects(t, f.storePath); len(got) != 0 {
		t.Fatalf("worktree-missing must file 0 defects, got %v", got)
	}
	alerts, cleared := invariantAlerts(t, f.storePath)
	if len(alerts) != 1 || alerts[0].Kind != invariants.KindWorktreeMissing || !strings.Contains(alerts[0].Remedy, "worktree prune") {
		t.Fatalf("alerts = %+v, want 1 worktree-missing alert with remedy", alerts)
	}
	if len(cleared) != 0 {
		t.Fatalf("cleared = %+v, want 0", cleared)
	}
	// A second look at the same state deduplicates the alert, and the registration is left as found.
	l.checkInvariants(ctx, "settlement")
	if again, _ := invariantAlerts(t, f.storePath); len(again) != 1 {
		t.Fatalf("a second check emitted %d alerts, want 1", len(again))
	}
	if list := runGit(t, f.root, "worktree", "list", "--porcelain"); !strings.Contains(list, work) {
		t.Fatalf("the registration was repaired: %s", list)
	}
	// Once pruned, drain.invariant-alert-cleared is emitted.
	runGit(t, f.root, "worktree", "prune")
	l.checkInvariants(ctx, "settlement")
	_, cleared = invariantAlerts(t, f.storePath)
	if len(cleared) != 1 || cleared[0].Kind != invariants.KindWorktreeMissing {
		t.Fatalf("cleared = %+v, want 1 worktree-missing cleared", cleared)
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
	if alerts, _ := invariantAlerts(t, f.storePath); len(alerts) != 0 {
		t.Fatalf("a non-landing loop emitted alerts %+v", alerts)
	}
}

func TestInvariantAlertEmittedForBlockedByCycle(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	markTillrSourceRepo(t, f.root)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a','item-b','blocked_by'), ('item-b','item-a','blocked_by')`)
		return err
	})
	l.checkInvariants(ctx, "settlement")
	l.checkInvariants(ctx, "settlement")
	if got := invariantDefects(t, f.storePath); len(got) != 0 {
		t.Fatalf("blocked-cycle must file 0 defects, got %v", got)
	}
	alerts, _ := invariantAlerts(t, f.storePath)
	if len(alerts) != 1 || alerts[0].Kind != invariants.KindBlockedCycle || !strings.Contains(alerts[0].Remedy, "tillr item dep") {
		t.Fatalf("alerts = %+v, want 1 deduplicated blocked-cycle alert with remedy", alerts)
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
	if alerts, _ := invariantAlerts(t, f.storePath); len(alerts) != 0 {
		t.Fatalf("a worktree the drain does not own emitted alerts %+v", alerts)
	}
}

// A defect whose build seat no policy maps cannot be built, so the item it was filed
// about does not wait on it: the report is filed and the stall is not.
func TestInvariantDefectWithUnmappedSeatDoesNotBlockItem(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	markTillrSourceRepo(t, f.root)
	old := l.cfg.Now().Add(-time.Hour).UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET updated_at = ? WHERE item_id = 'item-a'`, old); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO lanes (lane_id, state) VALUES ('lane-1', 'idle')`)
		return err
	})
	l.mu.Lock()
	l.stageLaunch.MarkOffered("item-a")
	l.mu.Unlock()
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
// sitting idle past the grace window files a defect in a tillr-source repo, or emits
// an operator alert in a consumer repo.
func TestInvariantIdleLaneSkipsItemNotYetOfferedLane(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	markTillrSourceRepo(t, f.root)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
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
	got := invariantDefects(t, f.storePath)
	if len(got) != 1 {
		t.Fatalf("offered item sitting idle filed %v, want 1 defect", got)
	}
	for id, waiting := range got {
		if len(waiting) != 1 || waiting[0] != "item-a" {
			t.Fatalf("%s waiting = %v, want [item-a]", id, waiting)
		}
	}

	// In a consumer repository (no tools/tillr/go.mod), idle-lane emits an alert and files 0 defects.
	cf, cl := passFixture(t, "item-b")
	cl.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, cf, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET updated_at = ? WHERE item_id = 'item-b'`, old); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO lanes (lane_id, state) VALUES ('lane-1', 'idle')`)
		return err
	})
	makeConsumerRepoFixture(t, cf)
	cl.mu.Lock()
	cl.stageLaunch.MarkOffered("item-b")
	cl.mu.Unlock()
	cl.checkInvariants(ctx, "settlement")
	if got := invariantDefects(t, cf.storePath); len(got) != 0 {
		t.Fatalf("consumer repo filed defects %v, want 0", got)
	}
	if alerts, _ := invariantAlerts(t, cf.storePath); len(alerts) != 1 || alerts[0].Kind != invariants.KindIdleLane {
		t.Fatalf("consumer alerts = %+v, want 1 idle-lane alert", alerts)
	}
}

func TestInvariantTransientSuppressedAcrossFullPass(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-landed", "item-dead")
	markTillrSourceRepo(t, f.root)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-landed'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS items_sm_update`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'in-progress' WHERE item_id = 'item-dead'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO events (ts, kind, payload) VALUES (1, 'run.allocate', '{"run_id":"r-dead","item_id":"item-dead"}')`)
		return err
	})
	work := filepath.Join(l.cfg.LaneRoot, "item-landed", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", work)
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}

	// Startup: both unlocked missing worktree under collected lane and startup run-not-live
	// are suppressed on first sight.
	l.checkInvariants(ctx, "startup")
	if got := invariantDefects(t, f.storePath); len(got) != 0 {
		t.Fatalf("startup filed %v, want 0", got)
	}
	if alerts, _ := invariantAlerts(t, f.storePath); len(alerts) != 0 {
		t.Fatalf("startup emitted alerts %+v, want 0", alerts)
	}

	// After a full pass completes, persistent violations act.
	l.mu.Lock()
	l.invariantTracker.AdvancePass()
	l.mu.Unlock()
	l.checkInvariants(ctx, "settlement")
	if got := invariantDefects(t, f.storePath); len(got) != 1 {
		t.Fatalf("after pass, defects = %v, want 1 (run-not-live)", got)
	}
	if alerts, _ := invariantAlerts(t, f.storePath); len(alerts) != 1 || alerts[0].Kind != invariants.KindWorktreeMissing {
		t.Fatalf("after pass, alerts = %+v, want 1 worktree-missing alert", alerts)
	}
}

func TestInvariantStartupClearsDrainOwnedDeadWorktreeLockAndFilesDefect(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-foreign")
	markTillrSourceRepo(t, f.root)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	var report bytes.Buffer
	l.cfg.Report = &report

	// Drain-owned missing worktree locked with a dead PID.
	deadWork := filepath.Join(l.cfg.LaneRoot, "item-a", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", deadWork)
	runGit(t, f.root, "worktree", "lock", "--reason", "claimed by process 999999", deadWork)
	if err := os.RemoveAll(deadWork); err != nil {
		t.Fatal(err)
	}

	// Foreign/external-tool lock on a missing worktree must stay untouched and alert.
	foreignWork := filepath.Join(l.cfg.LaneRoot, "item-foreign", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", foreignWork)
	runGit(t, f.root, "worktree", "lock", "--reason", "external-tool", foreignWork)
	if err := os.RemoveAll(foreignWork); err != nil {
		t.Fatal(err)
	}

	l.checkInvariants(ctx, "startup")

	list := runGit(t, f.root, "worktree", "list", "--porcelain")
	if strings.Contains(list, deadWork) {
		t.Fatalf("drain-owned dead-PID registration was not cleared:\n%s", list)
	}
	if !strings.Contains(list, foreignWork) || !strings.Contains(list, "locked external-tool") {
		t.Fatalf("foreign lock was not preserved:\n%s", list)
	}
	if !strings.Contains(report.String(), "cleared stale dead-holder worktree registration "+deadWork) {
		t.Fatalf("report log missing cleared message:\n%s", report.String())
	}

	defects := invariantDefects(t, f.storePath)
	if len(defects) != 1 {
		t.Fatalf("defects = %v, want 1 deduplicated defect item for the dead lock", defects)
	}
	for id, waiting := range defects {
		if len(waiting) != 0 {
			t.Fatalf("defect %s has waiters %v, want 0 so item-a can continue", id, waiting)
		}
	}

	alerts, _ := invariantAlerts(t, f.storePath)
	if len(alerts) != 1 || alerts[0].Kind != invariants.KindWorktreeMissing || alerts[0].Subject != foreignWork {
		t.Fatalf("alerts = %+v, want 1 worktree-missing alert for %s", alerts, foreignWork)
	}

	// Re-running startup check does not duplicate the defect or alert.
	l.checkInvariants(ctx, "startup")
	if again := invariantDefects(t, f.storePath); len(again) != 1 {
		t.Fatalf("defects after repeat = %v, want 1", again)
	}
	if alertsAgain, _ := invariantAlerts(t, f.storePath); len(alertsAgain) != 1 {
		t.Fatalf("alerts after repeat = %+v, want 1", alertsAgain)
	}
}

func TestInvariantStartupLeavesLivePIDAndSettlementLocksUntouched(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-live", "item-settlement")
	markTillrSourceRepo(t, f.root)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}

	liveWork := filepath.Join(l.cfg.LaneRoot, "item-live", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", liveWork)
	runGit(t, f.root, "worktree", "lock", "--reason", fmt.Sprintf("claimed by process %d", os.Getpid()), liveWork)
	if err := os.RemoveAll(liveWork); err != nil {
		t.Fatal(err)
	}

	l.checkInvariants(ctx, "startup")

	if list := runGit(t, f.root, "worktree", "list", "--porcelain"); !strings.Contains(list, liveWork) {
		t.Fatalf("live-PID registration was removed:\n%s", list)
	}
	if defects := invariantDefects(t, f.storePath); len(defects) != 0 {
		t.Fatalf("live-PID lock filed defects %v, want 0", defects)
	}
	if alerts, _ := invariantAlerts(t, f.storePath); len(alerts) != 1 || alerts[0].Kind != invariants.KindWorktreeMissing {
		t.Fatalf("alerts = %+v, want 1 worktree-missing alert", alerts)
	}

	// Settlement does not run startup dead-lock repair.
	settlementWork := filepath.Join(l.cfg.LaneRoot, "item-settlement", "worktree")
	runGit(t, f.root, "worktree", "add", "--detach", settlementWork)
	runGit(t, f.root, "worktree", "lock", "--reason", "claimed by process 999999", settlementWork)
	if err := os.RemoveAll(settlementWork); err != nil {
		t.Fatal(err)
	}
	l.checkInvariants(ctx, "settlement")
	if list := runGit(t, f.root, "worktree", "list", "--porcelain"); !strings.Contains(list, settlementWork) {
		t.Fatalf("settlement removed dead-PID registration (only startup should):\n%s", list)
	}
}
