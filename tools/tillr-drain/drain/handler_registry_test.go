package drain

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func nonNilRegistry(t *testing.T, name string, refs map[string]escalation.HandlerRef) {
	t.Helper()
	if len(refs) == 0 {
		t.Fatalf("%s is empty", name)
	}
	if bad := escalation.NilEntries(refs); len(bad) != 0 {
		slices.Sort(bad)
		t.Errorf("%s has nil entries: %v", name, bad)
	}
}

// Every drain:* and seat:* HandlerID in the hold table resolves to a live, non-nil
// function in a registry, and no row names an ID outside its kind's registry.
func TestLoopHandlerRegistry(t *testing.T) {
	loop, seat := LoopHandlerRegistry(), SeatHandlerRegistry()
	nonNilRegistry(t, "LoopHandlerRegistry", loop)
	nonNilRegistry(t, "SeatHandlerRegistry", seat)
	for reason, rule := range holdrules.Rules {
		switch rule.HandlerKind {
		case holdrules.HandlerDrain:
			if _, ok := loop[rule.HandlerID]; !ok {
				t.Errorf("%s: drain handler %q is not in LoopHandlerRegistry", reason, rule.HandlerID)
			}
		case holdrules.HandlerWorker, holdrules.HandlerDesigner:
			if _, ok := seat[rule.HandlerID]; !ok {
				t.Errorf("%s: seat handler %q is not in SeatHandlerRegistry", reason, rule.HandlerID)
			}
		}
	}
	for id := range loop {
		if !strings.HasPrefix(id, "drain:") {
			t.Errorf("LoopHandlerRegistry key %q lacks the drain: prefix", id)
		}
	}
	for id := range seat {
		if !strings.HasPrefix(id, "seat:") {
			t.Errorf("SeatHandlerRegistry key %q lacks the seat: prefix", id)
		}
	}
}

// The item-state and conflict-state registries cover every non-terminal state.
func TestStateHandlerRegistriesCoverNonTerminalStates(t *testing.T) {
	def, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	var items []string
	for _, s := range def.AllStates() {
		if !slices.Contains(def.AllFinished(), s) {
			items = append(items, s)
		}
	}
	got := ItemStateHandlers()
	nonNilRegistry(t, "ItemStateHandlers", got)
	for _, s := range items {
		if _, ok := got[s]; !ok {
			t.Errorf("ItemStateHandlers lacks non-terminal state %q", s)
		}
	}
	if len(got) != len(items) {
		t.Errorf("ItemStateHandlers has %d entries, want the %d non-terminal states %v", len(got), len(items), items)
	}
	conflicts := ConflictStateHandlers()
	nonNilRegistry(t, "ConflictStateHandlers", conflicts)
	for _, s := range []string{"raised", "awaiting", "whale", "owner", "question", "answered"} {
		if _, ok := conflicts[s]; !ok {
			t.Errorf("ConflictStateHandlers lacks %q", s)
		}
	}
	if _, ok := conflicts["closed"]; ok || len(conflicts) != 6 {
		t.Errorf("ConflictStateHandlers = %d entries (closed present: %v), want the six non-terminal statuses", len(conflicts), ok)
	}
}

// A boundary-scope-escape hold whose design answer was SPLIT-ANSWER: no-split climbs the
// ladder: the whale when one is attached, the owner otherwise. It never lands on the
// prose "builder; repair the fence violation" mover.
func TestBoundaryScopeEscapeNoSplit(t *testing.T) {
	f, l, parent := splitFixture(t)
	recordTestSplitCallFromRefusal(t, f, l, parent, "run-bse-nosplit", 3, 2, false, nil)
	s, err := store.Open(context.Background(), l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.AnswerSplitNoSplit(context.Background(), tx, parent, "design-bse-1", "one invariant spans the files", l.cfg.Now())
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	decision := Decision{Action: ActionHold, Reason: ReasonBoundaryScopeEscape, ItemID: parent}
	present := func() (class, mover string) {
		t.Helper()
		if err := l.readStore(context.Background(), func(r *store.Reader) error {
			_, noSplit, err := readSplitCallsForPlannerForItems(r, []string{parent})
			if err != nil {
				return err
			}
			c, _, m, ok, err := routeBoundaryNoSplit(r, decision, noSplit)
			if err == nil && !ok {
				t.Fatal("a recorded no-split answer was not routed")
			}
			class, mover = c, m
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return class, mover
	}
	if class, mover := present(); class != "needs you" || !strings.HasPrefix(mover, "owner; ") {
		t.Errorf("no whale: class %q mover %q, want the owner", class, mover)
	}
	attachForegroundWatch(t, f, true)
	class, mover := present()
	if class != "waits on work" || !strings.HasPrefix(mover, "whale; ") {
		t.Errorf("whale attached: class %q mover %q, want the whale", class, mover)
	}
	if strings.Contains(mover, "repair the fence violation") {
		t.Errorf("mover %q is the prose-only builder mover", mover)
	}
	// No answer, or another reason: the ordinary presentation stays.
	if err := l.readStore(context.Background(), func(r *store.Reader) error {
		if _, _, _, ok, _ := routeBoundaryNoSplit(r, decision, nil); ok {
			t.Error("routed a hold with no no-split answer")
		}
		if _, _, _, ok, _ := routeBoundaryNoSplit(r, Decision{Reason: ReasonNoLane, ItemID: parent}, map[string]item.SplitCall{parent: {}}); ok {
			t.Error("routed a hold that is not a boundary-scope-escape")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The loop acts on a recorded no-split when the fence refuses the cohesive candidate: it
// records a whale conflict when a whale is attached and an owner conflict otherwise, and
// a fence refusal with no no-split answer records none.
func TestBoundaryScopeEscapeNoSplitRecordsLadderConflict(t *testing.T) {
	for _, tc := range []struct {
		name      string
		whale     bool
		noSplit   bool
		wantOwner string
	}{
		{"whale attached", true, true, "whale"},
		{"no whale", false, true, "owner"},
		{"no no-split answer", true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, parent := splitFixture(t)
			if tc.noSplit {
				recordTestSplitCallFromRefusal(t, f, l, parent, "run-bse-nosplit", 3, 2, false, nil)
				s, err := store.Open(context.Background(), l.cfg.Store, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
					_, err := item.AnswerSplitNoSplit(context.Background(), tx, parent, "design-bse-1", "one invariant spans the files", l.cfg.Now())
					return err
				}); err != nil {
					s.Close()
					t.Fatal(err)
				}
				s.Close()
			}
			if tc.whale {
				attachForegroundWatch(t, f, true)
			}
			if err := l.recordRefusal(context.Background(), Candidate{ItemID: parent, LaneID: "lane-1", RunID: "run-bse-fence"}, RefusalFence); err != nil {
				t.Fatal(err)
			}
			var c item.Conflict
			var found bool
			if err := l.readStore(context.Background(), func(r *store.Reader) error {
				cs, err := item.ReadConflictsForItems(r, []string{parent})
				c, found = cs[parent], err == nil && len(cs) > 0
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.wantOwner == "" {
				if found && c.ConflictID != "" {
					t.Fatalf("recorded conflict %+v with no no-split answer", c)
				}
				return
			}
			if !found || c.WaitingOn != tc.wantOwner || c.Status != tc.wantOwner {
				t.Fatalf("conflict = %+v, want waiting_on and status %q", c, tc.wantOwner)
			}
		})
	}
}
