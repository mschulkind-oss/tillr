package holdrules

import "testing"

// Every reason declares a valid kind, and the kinds that name a target are pinned
// independently of the table that declares them.
func TestEveryReasonDeclaresItsClearingFact(t *testing.T) {
	want := map[string]FactKind{
		"gate-failed": CheckAndCommit, "red-cap": CheckAndCommit, "trunk-broken": CheckAndCommit,
		"trunk-unproved": CheckAndCommit, "obstacle-trunk": CheckAndCommit,
		"tooling-defect": ItemLanded, "obstacle-tooling": ItemLanded,
	}
	for reason := range Rules {
		kind, ok := ClearingFacts[reason]
		if !ok {
			t.Errorf("%q declares no clearing fact", reason)
			continue
		}
		expect, named := want[reason]
		if !named {
			expect = NoFact
		}
		if kind != expect {
			t.Errorf("%q declares %q, want %q", reason, kind, expect)
		}
	}
	for reason := range ClearingFacts {
		if _, ok := Rules[reason]; !ok {
			t.Errorf("clearing fact for %q has no rule", reason)
		}
	}
	for reason := range want {
		if _, ok := Rules[reason]; !ok {
			t.Errorf("expectation for %q has no rule", reason)
		}
	}
}

func TestClearingFactForResolvesDetail(t *testing.T) {
	if got := ClearingFactFor("red-cap: x"); got != CheckAndCommit {
		t.Fatalf("got %q", got)
	}
	if got := ClearingFactFor("nonsense"); got != NoFact {
		t.Fatalf("got %q", got)
	}
}
