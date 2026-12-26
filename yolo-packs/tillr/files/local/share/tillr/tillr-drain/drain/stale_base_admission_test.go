package drain

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestStaleBaseFaultAdmitsMechanicInvestigationAndReturnsCitingPrevious drives a real store
// through the stale-base cycle of statemap-liveness section 8.7: the hold is admitted to a
// mechanic investigation, the drain never moves the stale lane, and a base that is still
// stale after the investigation settles raises the hold again and admits a new investigation
// that cites the previous one. The third return goes to design.
func TestStaleBaseFaultAdmitsMechanicInvestigationAndReturnsCitingPrevious(t *testing.T) {
	ctx := context.Background()
	f, l, _, trunkTip := staleItemBaseLane(t, func(worktree string) {
		writeForkFile(t, filepath.Join(worktree, "scratch.txt"), "work\n")
	})
	worktree := l.laneTarget("lane-1")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	runID := "run-item-a-a1"

	raise := func(t *testing.T) string {
		t.Helper()
		_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC())
		if !errors.Is(err, errItemFaultHeld) {
			t.Fatalf("settleRebasedBaseForRecovery error = %v, want errItemFaultHeld", err)
		}
		fault, ok := activeFault(t, f, "item-a")
		if !ok || fault.Reason != ReasonStaleBase {
			t.Fatalf("item-a fault = %+v, held %v: want an active %s hold", fault, ok, ReasonStaleBase)
		}
		return investigationOf(t, f, "item-a")
	}
	laneUntouched := func(t *testing.T) {
		t.Helper()
		if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
			t.Fatalf("lane HEAD moved to %s, want %s", got, head)
		}
		if got := l.laneFile("lane-1", ItemBaseSHAFile); got != trunkTip {
			t.Fatalf("item_base_sha = %s, want unchanged %s", got, trunkTip)
		}
	}
	finish := func(t *testing.T, id string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, id)
			return err
		})
		if err := l.clearLandedItemFaults(ctx); err != nil {
			t.Fatalf("settle sweep: %v", err)
		}
		if _, ok := activeFault(t, f, "item-a"); ok {
			t.Fatalf("item-a fault still active after investigation %s closed", id)
		}
	}
	words := func(t *testing.T, id string) string {
		t.Helper()
		var w string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, id).Scan(&w)
		})
		return w
	}

	first := raise(t)
	laneUntouched(t)
	if seat := itemSeat(t, f, first); seat != "mechanic" {
		t.Fatalf("first stale-base investigation %s seat %q, want mechanic", first, seat)
	}

	// The base is still stale after the investigation settles, so the next pass raises the
	// hold again and admits a new investigation that names the previous one.
	finish(t, first)
	laneUntouched(t)
	second := raise(t)
	if second == first {
		t.Fatalf("returning stale base joined the finished investigation %s", first)
	}
	laneUntouched(t)
	if seat := itemSeat(t, f, second); seat != "mechanic" {
		t.Fatalf("returning stale-base investigation %s seat %q, want mechanic", second, seat)
	}
	if w := words(t, second); !strings.Contains(w, first) {
		t.Fatalf("returning investigation words do not cite %s: %q", first, w)
	}

	// The third attempt goes to design and cites the second.
	finish(t, second)
	laneUntouched(t)
	third := raise(t)
	laneUntouched(t)
	if seat := itemSeat(t, f, third); seat != "design" {
		t.Fatalf("third stale-base investigation %s seat %q, want design", third, seat)
	}
	if w := words(t, third); !strings.Contains(w, second) {
		t.Fatalf("third investigation words do not cite %s: %q", second, w)
	}
}
