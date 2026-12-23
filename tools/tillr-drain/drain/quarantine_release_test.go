package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/store"
)

// A quarantine that lands for a red trunk fixer's checks closes that fixer as covered,
// releases a trunk waiter that was held behind it while the waiter still had a pending
// candidate, and records neither a green proof of the fixer nor a trunk-repair.json: a
// quarantined check is neither green nor blocking. The receipt names the open
// repair-disabled job that keeps the flaky test under repair.
func TestQuarantineLandingReleasesWaitersWithoutFixerProved(t *testing.T) {
	const sel = "go-test:tools/m:example.com/m:TestFlaky"
	const waiterID, runID, repairID = "held-item", "run-held-item-a1", "repair-disabled-flaky"
	h := newRevertHarness(t, func(context.Context, string, string) ([]HeavyCheck, error) { return nil, nil })
	proved := h.land("item-a", "a", "a")
	fixerID := TrunkFixerID(proved)
	ctx := context.Background()
	writeFixtureOrFail(t, h, func(tx *store.Tx) error {
		for _, id := range []string{fixerID, repairID} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, id, id, StateInQueue, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green',?,'not-done')`, id, "Disabled test: "+sel); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, waiterID, waiterID, StateInQueue, waiterID); err != nil {
			return err
		}
		decision := Decision{ItemID: waiterID, LaneID: "lane-1", Action: ActionDispatch, RunRequest: &run.Request{ItemID: waiterID, RunID: runID, LaneID: "lane-1", Backend: "fixture"}}
		candidate := Candidate{ItemID: waiterID, RunID: runID, LaneID: "lane-1", BaseSHA: proved, HeadSHA: proved}
		if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: decision, BaseSHA: proved, Candidate: &candidate}, time.Now()); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, waiterID, StateBlocked, time.Now(), item.WaitingOn{
			Waiter: "item:" + fixerID,
			Reason: RefusalTrunkAlreadyRed + ": " + sel + " on " + proved[:12],
		})
		return err
	})

	entry := disabledtests.Entry{Selector: sel, Source: disabledtests.SourceTrunkProof, FailedOn: proved}
	list := disabledtests.List{Version: disabledtests.Version, Disabled: []disabledtests.Entry{entry}}
	if err := h.loop.resolveFixersDisabledByQuarantine(ctx, proved, list, []disabledtests.Entry{entry}); err != nil {
		t.Fatalf("resolveFixersDisabledByQuarantine: %v", err)
	}
	if err := h.loop.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatalf("releaseTrunkAcquittals: %v", err)
	}

	if got := h.query(`SELECT state FROM items WHERE item_id=?`, fixerID); len(got) != 1 || got[0] != StateResolvedElsewhere {
		t.Fatalf("the quarantine should close %s as resolved-elsewhere: %v", fixerID, got)
	}
	if got := h.query(`SELECT COALESCE(lifecycle_reason,'') FROM items WHERE item_id=?`, fixerID); len(got) != 1 || !strings.Contains(got[0], repairID) {
		t.Fatalf("the closing receipt should name the open repair job %s: %v", repairID, got)
	}
	if got := h.query(`SELECT state FROM items WHERE item_id=?`, waiterID); len(got) != 1 || got[0] != StateInQueue {
		t.Fatalf("the waiter should be released to %s: %v", StateInQueue, got)
	}
	if got := h.query(`SELECT COUNT(*) FROM events WHERE kind=?`, "drain.fixer-proved"); len(got) != 1 || got[0] != "0" {
		t.Fatalf("a quarantined check must not record drain.fixer-proved: %v", got)
	}
	if _, err := os.Stat(filepath.Join(h.root, heavyGitPath(t, h.root, "tillr-gate/trunk-repair.json"))); !os.IsNotExist(err) {
		t.Fatalf("a quarantined check must not write trunk-repair.json (stat err %v)", err)
	}
}

// A fixer whose checks were disabled across two quarantine commits closes only once the
// last of them lands, and its receipt names both selectors and the open repair job for
// each landing.
func TestQuarantineClosesFixerWhoseChecksAreSplitAcrossLandings(t *testing.T) {
	const a, b = "go-test:tools/m:example.com/m:TestA", "go-test:tools/m:example.com/m:TestB"
	h := newRevertHarness(t, func(context.Context, string, string) ([]HeavyCheck, error) { return nil, nil })
	tip := h.land("item-a", "a", "a")
	const fixerID = "fixer-main-split"
	writeFixtureOrFail(t, h, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, fixerID, fixerID, StateInQueue, fixerID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green',?,'not-done')`, fixerID, "Disabled test: "+a+"\nDisabled test: "+b); err != nil {
			return err
		}
		for id, sel := range map[string]string{"repair-disabled-a": a, "repair-disabled-b": b} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, id, id, StateInQueue, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green',?,'not-done')`, id, "Disabled test: "+sel); err != nil {
				return err
			}
		}
		return nil
	})
	entry := func(sel string) disabledtests.Entry {
		return disabledtests.Entry{Selector: sel, Source: disabledtests.SourceTrunkProof, FailedOn: tip}
	}
	onlyA := disabledtests.List{Version: disabledtests.Version, Disabled: []disabledtests.Entry{entry(a)}}
	both := disabledtests.List{Version: disabledtests.Version, Disabled: []disabledtests.Entry{entry(a), entry(b)}}
	ctx := context.Background()

	if err := h.loop.resolveFixersDisabledByQuarantine(ctx, tip, onlyA, []disabledtests.Entry{entry(a)}); err != nil {
		t.Fatal(err)
	}
	if got := h.query(`SELECT state FROM items WHERE item_id=?`, fixerID); len(got) != 1 || got[0] != StateInQueue {
		t.Fatalf("a partly covered fixer must stay open: %v", got)
	}
	if err := h.loop.resolveFixersDisabledByQuarantine(ctx, tip, both, []disabledtests.Entry{entry(b)}); err != nil {
		t.Fatal(err)
	}
	if got := h.query(`SELECT state FROM items WHERE item_id=?`, fixerID); len(got) != 1 || got[0] != StateResolvedElsewhere {
		t.Fatalf("the second landing should close the fixer: %v", got)
	}
	receipt := strings.Join(h.query(`SELECT payload FROM events WHERE payload LIKE ?`, "%quarantine at "+tip+"%"), "\n")
	for _, want := range []string{a, b, "repair-disabled-a", "repair-disabled-b"} {
		if !strings.Contains(receipt, want) {
			t.Fatalf("receipt should name %q: %q", want, receipt)
		}
	}
}

func writeFixtureOrFail(t *testing.T, h *revertHarness, fn func(*store.Tx) error) {
	t.Helper()
	if err := writeFixture(h.path, fn); err != nil {
		t.Fatal(err)
	}
}

// heavyGitPath resolves a path under the repository's git directory, relative to root.
func heavyGitPath(t *testing.T, root, rel string) string {
	t.Helper()
	return heavyGit(t, root, "rev-parse", "--git-path", rel)
}
