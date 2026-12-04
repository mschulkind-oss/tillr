package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/unrelatedstop"
	"github.com/mschulkind-oss/tillr/store"
)

// holdByFailure records the cause statement of a post-run hold on each item and gives it
// its allowed paths, the way the loop does when it holds a run's item.
func holdByFailure(t *testing.T, f refusalLoopFixture, l *Loop, items map[string]string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for id, path := range items {
			if _, err := tx.Exec(`UPDATE items SET allowed_paths = ? WHERE item_id = ?`, `["`+path+`"]`, id); err != nil {
				return err
			}
			s := holdcause.Statement{ItemID: id, Reason: ReasonGateFailed, Stage: "gate", Error: "failing checks: go-test-x"}
			if err := holdcause.Record(tx, "d-"+id, s, l.cfg.Now()); err != nil {
				return err
			}
		}
		return nil
	})
}

func countDefects(t *testing.T, f refusalLoopFixture) int {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE ?`, DefectItemPrefix+"unrelated-%").Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func planForItem(t *testing.T, l *Loop, id string) Decision {
	t.Helper()
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == id {
			return p.decision
		}
	}
	t.Fatalf("no decision for %s", id)
	return Decision{}
}

// One failure holding two items with disjoint allowed paths stops new dispatch and files
// one defect item; a third held item files nothing; landing the defect resumes dispatch.
func TestUnrelatedFailureStopStopsDispatchFilesOneDefectAndResumes(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d")
	ctx := context.Background()
	holdByFailure(t, f, l, map[string]string{"item-a": "docs/a", "item-b": "docs/b"})
	if err := l.fileUnrelatedFailureStop(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countDefects(t, f); n != 1 {
		t.Fatalf("defect items = %d, want 1", n)
	}
	defect := unrelatedstop.DefectItemID("gate", "failing checks: go-test-x")
	d := planForItem(t, l, "item-d")
	if d.Action != ActionHold || d.Reason != ReasonUnrelatedFailureStop || d.DeferredBy != defect {
		t.Fatalf("item-d = %s %s by %q, want a hold behind %s", d.Action, d.Reason, d.DeferredBy, defect)
	}
	holdByFailure(t, f, l, map[string]string{"item-c": "docs/c"})
	if err := l.fileUnrelatedFailureStop(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countDefects(t, f); n != 1 {
		t.Fatalf("a third item filed a defect: %d items", n)
	}
	var text string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := tx.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ?`, defect).Scan(&text); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, defect)
		return err
	})
	for _, want := range []string{"gate", "failing checks: go-test-x", "item-a", "item-b"} {
		if !strings.Contains(text, want) {
			t.Fatalf("defect criterion %q lacks %q", text, want)
		}
	}
	if d := planForItem(t, l, "item-d"); d.Reason == ReasonUnrelatedFailureStop {
		t.Fatalf("dispatch is still stopped after the defect landed: %+v", d)
	}
}

// Two items whose allowed paths overlap, held by the same failure, are held one by one
// and dispatch continues.
func TestUnrelatedFailureStopIgnoresOverlappingPaths(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-d")
	holdByFailure(t, f, l, map[string]string{"item-a": "docs/x", "item-b": "docs/x/y"})
	if err := l.fileUnrelatedFailureStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := countDefects(t, f); n != 0 {
		t.Fatalf("overlapping items filed %d defects", n)
	}
	if d := planForItem(t, l, "item-d"); d.Reason == ReasonUnrelatedFailureStop {
		t.Fatalf("dispatch stopped for overlapping items: %+v", d)
	}
}

// The repeated-refusal count reports and holds nothing.
func TestRepeatedRefusalStaysANonHoldingReport(t *testing.T) {
	if RepeatedRefusalThreshold != 2 {
		t.Fatalf("threshold = %d", RepeatedRefusalThreshold)
	}
	_, l := passFixture(t, "item-a", "item-b")
	for _, p := range mustPlan(t, l) {
		if p.decision.Reason == ReasonUnrelatedFailureStop {
			t.Fatalf("refusal counting alone stopped dispatch: %+v", p.decision)
		}
	}
}
