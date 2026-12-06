package readiness_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/readiness"
)

// dispatchableCase is one row of contract/readiness/dispatchable.json: the pure half of the
// rule (item state, blockers, hold, owner criterion) that a consumer can replay without a
// store.
type dispatchableCase struct {
	Name       string            `json:"name"`
	Item       readiness.Item    `json:"item"`
	States     map[string]string `json:"states"`
	Edges      []readiness.Edge  `json:"edges"`
	Findings   map[string]bool   `json:"findings"`
	Hold       string            `json:"hold"`
	Dispatched bool              `json:"dispatchable"`
}

func TestDispatchableExamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "contract", "readiness", "dispatchable.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []dispatchableCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil || len(file.Cases) == 0 {
		t.Fatalf("contract/readiness/dispatchable.json: %d cases, %v", len(file.Cases), err)
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			h := readiness.KnownHistory(c.Item.ItemID)
			edges := map[string][]readiness.Edge{c.Item.ItemID: c.Edges}
			if got := h.Dispatchable(c.Item, c.States, edges, c.Hold, c.Findings); got != c.Dispatched {
				t.Errorf("Dispatchable = %v, want %v", got, c.Dispatched)
			}
		})
	}
}

func TestUnmetBlockerAfterVsBlockedBy(t *testing.T) {
	states := map[string]string{"dep-closed": "closed", "dep-landed": "landed", "dep-resolved": "resolved-elsewhere", "dep-queued": "in-queue"}
	edge := func(target, kind string) map[string][]readiness.Edge {
		return map[string][]readiness.Edge{"x": {{ItemID: "x", BlockedBy: target, Kind: kind}}}
	}
	for _, c := range []struct {
		target, kind string
		unmet        bool
	}{
		{"dep-closed", "after", false}, {"dep-landed", "after", false}, {"dep-resolved", "after", false},
		{"dep-queued", "after", true}, {"dep-missing", "after", true},
		{"dep-closed", "blocked_by", true}, {"dep-landed", "blocked_by", false},
		{"dep-resolved", "blocked_by", false}, {"dep-queued", "blocked_by", true},
	} {
		if got := readiness.UnmetBlocker(states, edge(c.target, c.kind), "x", nil); got != c.unmet {
			t.Errorf("%s %s: unmet = %v, want %v", c.kind, c.target, got, c.unmet)
		}
	}
	// A closed target with a verified no_change finding satisfies a blocked_by edge.
	if readiness.UnmetBlocker(states, edge("dep-closed", "blocked_by"), "x", map[string]bool{"dep-closed": true}) {
		t.Error("closed blocker with a finding is unmet, want met")
	}
}
