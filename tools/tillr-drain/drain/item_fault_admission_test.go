package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// admissionLoop points a fixture loop at a tillr source repo, where direct drain-hold
// investigations are authorized by D-OD8.
func admissionLoop(t *testing.T, f refusalLoopFixture, l *Loop) {
	t.Helper()
	root := t.TempDir()
	module := filepath.Join(root, "tools", "tillr", "go.mod")
	if err := os.MkdirAll(filepath.Dir(module), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(module, []byte("module github.com/mschulkind-oss/tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.Root = root
}

func activeFault(t *testing.T, f refusalLoopFixture, id string) (ItemFault, bool) {
	t.Helper()
	var got ItemFault
	var ok bool
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		got, ok = faults[id]
		return err
	})
	return got, ok
}

func holdMoverFor(t *testing.T, f refusalLoopFixture, id string) []string {
	t.Helper()
	var movers []string
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT authorized_mover FROM holds WHERE item_id=? AND cause=? AND state='active'`, id, "item-fault")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m string
			if err := rows.Scan(&m); err != nil {
				return err
			}
			movers = append(movers, m)
		}
		return rows.Err()
	})
	return movers
}

func TestHoldAdmissionCommitsOrRetries(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	admissionLoop(t, f, l)
	stage := func(id string) ItemFault {
		return ItemFault{ItemID: id, RunID: "run-" + id, LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "boom"}
	}

	// One transaction writes the fault, its open investigation, the drain hold and the edge.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, stage("item-a"))
		return err
	})
	a, ok := activeFault(t, f, "item-a")
	if !ok || a.ClearKind != "item" || a.ClearItem == "" || a.AdmissionError != "" {
		t.Fatalf("admitted fault = %+v, held %v", a, ok)
	}
	if movers := holdMoverFor(t, f, "item-a"); len(movers) != 1 || movers[0] != "drain" {
		t.Fatalf("hold movers %v, want [drain]", movers)
	}
	var edges int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='item-a' AND blocked_by=? AND kind='blocked_by'`, a.ClearItem).Scan(&edges)
	})
	if edges != 1 {
		t.Fatalf("blocked_by edge count %d, want 1", edges)
	}

	// A second item with the same cause joins the open investigation.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, stage("item-b"))
		return err
	})
	b, _ := activeFault(t, f, "item-b")
	if b.ClearItem != a.ClearItem {
		t.Fatalf("item-b clears on %q, want the joined investigation %q", b.ClearItem, a.ClearItem)
	}

	// A filing error that fails the edge rolls the admission back: the fault stays open and
	// unlinked, records the error, and the next pass admits it.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER fail_admission_edge BEFORE INSERT ON item_edges WHEN NEW.item_id='item-c'
			BEGIN SELECT RAISE(ABORT, 'edge write refused'); END`)
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, stage("item-c"))
		return err
	})
	c, ok := activeFault(t, f, "item-c")
	if !ok || c.ClearKind == "item" || c.ClearItem != "" || c.AdmissionError == "" {
		t.Fatalf("failed admission fault = %+v, held %v", c, ok)
	}
	if movers := holdMoverFor(t, f, "item-c"); len(movers) != 1 || movers[0] != "operator" {
		t.Fatalf("unlinked hold movers %v, want [operator]", movers)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER fail_admission_edge`)
		return err
	})
	if err := l.retryItemFaultAdmissions(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, _ = activeFault(t, f, "item-c")
	if c.ClearKind != "item" || c.ClearItem == "" || c.AdmissionError != "" {
		t.Fatalf("retried admission fault = %+v", c)
	}

	// Each finished investigation releases its fault, active hold and blocked_by edge; an open
	// investigation releases none of them. Each state runs on its own store.
	edgeCount := func(t *testing.T, f refusalLoopFixture, id, blocker string) (n int) {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=? AND kind='blocked_by'`, id, blocker).Scan(&n)
		})
		return n
	}
	for _, state := range []string{StateLanded, StateResolvedElsewhere, "closed"} {
		t.Run("investigation "+state, func(t *testing.T) {
			f, l := passFixture(t, "item-d")
			admissionLoop(t, f, l)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := l.appendItemFaultTx(tx, stage("item-d"))
				return err
			})
			d, ok := activeFault(t, f, "item-d")
			if !ok || d.ClearItem == "" {
				t.Fatalf("admitted fault = %+v, held %v", d, ok)
			}
			if err := l.clearLandedItemFaults(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !itemFaultActive(t, f, "item-d") || len(holdMoverFor(t, f, "item-d")) != 1 || edgeCount(t, f, "item-d", d.ClearItem) != 1 {
				t.Fatalf("open investigation %s released the fault, hold or edge", d.ClearItem)
			}

			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, d.ClearItem)
				return err
			})
			if err := l.clearLandedItemFaults(context.Background()); err != nil {
				t.Fatal(err)
			}
			if itemFaultActive(t, f, "item-d") {
				t.Fatalf("fault stays active after investigation %s", state)
			}
			if movers := holdMoverFor(t, f, "item-d"); len(movers) != 0 {
				t.Fatalf("active item-fault holds %v remain after investigation %s", movers, state)
			}
			if n := edgeCount(t, f, "item-d", d.ClearItem); n != 0 {
				t.Fatalf("blocked_by edge count %d remains after investigation %s", n, state)
			}
		})
	}
}

// investigationOf returns the item the active fault of id clears on.
func investigationOf(t *testing.T, f refusalLoopFixture, id string) string {
	t.Helper()
	got, ok := activeFault(t, f, id)
	if !ok || got.ClearKind != "item" || got.ClearItem == "" {
		t.Fatalf("fault on %s = %+v, held %v: want an admitted investigation", id, got, ok)
	}
	return got.ClearItem
}

func itemSeat(t *testing.T, f refusalLoopFixture, id string) string {
	t.Helper()
	var seat string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT seat FROM items WHERE item_id=?`, id).Scan(&seat)
	})
	return seat
}

func TestAdmissionDoesNotFileForConsumerRepo(t *testing.T) {
	f, l := passFixture(t, "item-m")
	// The root has no tillr source, so a direct drain-hold is escalated without a local item.
	l.cfg.Root = t.TempDir()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-m", RunID: "run-m", LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "boom"})
		return err
	})
	if fault, ok := activeFault(t, f, "item-m"); !ok || fault.ClearKind == "item" {
		t.Fatalf("consumer fault = %+v (%v), want visible and unlinked", fault, ok)
	}
	if n := investigationCount(t, f, "drain-hold:"); n != 0 {
		t.Fatalf("consumer investigations = %d, want 0", n)
	}
}

func TestAdmissionThirdReturnRoutesToDesignCitingPrevious(t *testing.T) {
	f, l := passFixture(t, "item-r")
	admissionLoop(t, f, l)
	raise := func(run string) {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-r", RunID: run, LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "boom"})
			return err
		})
	}
	// Each investigation is finished before the cause returns, so the next raise files a new one.
	finish := func(id string) {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, id)
			return err
		})
	}
	raise("run-1")
	first := investigationOf(t, f, "item-r")
	finish(first)
	raise("run-2")
	second := investigationOf(t, f, "item-r")
	if second == first {
		t.Fatalf("second return joined the finished investigation %s", first)
	}
	finish(second)
	raise("run-3")
	third := investigationOf(t, f, "item-r")
	if seat := itemSeat(t, f, third); seat != "design" {
		t.Fatalf("third investigation %s seat %q, want design", third, seat)
	}
	var words string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, third).Scan(&words)
	})
	if !strings.Contains(words, second) {
		t.Fatalf("third investigation words do not cite the previous investigation %s: %q", second, words)
	}
}

// whyRowFor returns the tillr drain why row of itemID from the store.
func whyRowFor(t *testing.T, f refusalLoopFixture, itemID string) string {
	t.Helper()
	var why string
	fixtureRead(t, f, func(r *store.Reader) error {
		ans, err := WhyForItem(r, Pass{}, nil, nil, itemID)
		if err != nil {
			return err
		}
		for _, row := range ans.Rows {
			if row.ItemID == itemID {
				why = row.Why
			}
		}
		return nil
	})
	return why
}

func TestWhyShowsInvestigationOrLastAdmissionError(t *testing.T) {
	f, l := passFixture(t, "item-w", "item-x")
	admissionLoop(t, f, l)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-w", RunID: "run-w", LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "boom"})
		return err
	})
	inv := investigationOf(t, f, "item-w")
	if why := whyRowFor(t, f, "item-w"); !strings.Contains(why, "investigation "+inv) {
		t.Fatalf("why for linked item = %q, want the investigation %s", why, inv)
	}

	// A refused edge leaves the fault unlinked, and why reports the admission error.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER why_refuse_edge BEFORE INSERT ON item_edges WHEN NEW.item_id='item-x'
			BEGIN SELECT RAISE(ABORT, 'edge write refused'); END`)
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-x", RunID: "run-x", LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "boom"})
		return err
	})
	if why := whyRowFor(t, f, "item-x"); !strings.Contains(why, "last admission error") || !strings.Contains(why, "edge write refused") {
		t.Fatalf("why for unlinked item = %q, want the last admission error", why)
	}
}

func TestConsumerRepoDoesNotAdmitDefectOrTrunkFixerSelfFault(t *testing.T) {
	defectID := DefectItemPrefix + "abc"
	fixerID := TrunkFixerPrefix + "abc"
	f, l := passFixture(t, defectID, fixerID)
	l.cfg.Root = t.TempDir()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := l.appendItemFaultTx(tx, ItemFault{ItemID: defectID, RunID: "run-def", LaneID: "lane-1", Reason: ReasonSettleFailed, Detail: "boom"}); err != nil {
			return err
		}
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: fixerID, RunID: "run-fix", LaneID: "lane-1", Reason: ReasonSettleFailed, Detail: "boom"})
		return err
	})

	for _, id := range []string{defectID, fixerID} {
		if fault, ok := activeFault(t, f, id); !ok || fault.ClearKind == "item" {
			t.Fatalf("consumer self-fault %s = %+v (%v), want visible and unlinked", id, fault, ok)
		}
	}
	if n := investigationCount(t, f, "drain-hold:"); n != 0 {
		t.Fatalf("consumer drain-hold investigations = %d, want 0", n)
	}
	if n := investigationCount(t, f, "drain-self-fault:"); n != 0 {
		t.Fatalf("consumer drain-self-fault investigations = %d, want 0", n)
	}
	var alerts int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.invariant-alert' AND object_type='invariant' AND object_id LIKE 'consumer-item-fault:%'`).Scan(&alerts)
	})
	if alerts != 2 {
		t.Fatalf("consumer fault escalation alerts = %d, want 2", alerts)
	}
}

func TestDrainHoldItemDoesNotRecursivelyFileInvestigation(t *testing.T) {
	f, l := passFixture(t, "item-orig")
	admissionLoop(t, f, l)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-orig", RunID: "run-orig", LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "boom"})
		return err
	})
	inv := investigationOf(t, f, "item-orig")
	if inv == "" {
		t.Fatal("expected initial drain-hold investigation for item-orig")
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: inv, RunID: "run-inv", LaneID: "lane-2", Reason: ReasonSettleFailed, Detail: "settle boom"})
		return err
	})
	if fault, ok := activeFault(t, f, inv); !ok || fault.ClearKind == "item" {
		t.Fatalf("recursive drain-hold fault on %s = %+v (%v), want visible and unlinked", inv, fault, ok)
	}
	if n := investigationCount(t, f, "drain-hold:"); n != 1 {
		t.Fatalf("drain-hold investigations = %d, want 1", n)
	}
	if n := investigationCount(t, f, "drain-self-fault:"); n != 0 {
		t.Fatalf("drain-self-fault investigations = %d, want 0", n)
	}
}

func TestDrainHoldItemDoesNotRewriteUnchangedBreakerFault(t *testing.T) {
	f, l := passFixture(t, "item-orig")
	admissionLoop(t, f, l)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-orig", RunID: "run-orig", Reason: ReasonStageFailed, Detail: "boom"})
		return err
	})
	inv := investigationOf(t, f, "item-orig")
	if inv == "" {
		t.Fatal("expected a drain-hold investigation")
	}
	fault := ItemFault{ItemID: inv, RunID: "run-inv", Reason: ReasonRetryCircuitBreaker, Detail: "repeated failures"}
	write := func(fault ItemFault) int64 {
		t.Helper()
		var seq int64
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var err error
			seq, err = l.appendItemFaultAt(tx, fault, true)
			return err
		})
		return seq
	}
	first := write(fault)
	before := eventCount(t, f.storePath)
	if repeated := write(fault); repeated != first {
		t.Fatalf("unchanged fault returned seq %d, want existing seq %d", repeated, first)
	}
	if after := eventCount(t, f.storePath); after != before {
		t.Fatalf("unchanged fault appended %d events", after-before)
	}
	fault.Detail = "new mechanic evidence"
	if changed := write(fault); changed <= first {
		t.Fatalf("changed fault did not advance seq: %d <= %d", changed, first)
	}
}
