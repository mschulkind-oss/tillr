package boundary

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/fixer"
)

func TestOnlyLoopHistoryPinsAreExcused(t *testing.T) {
	t.Parallel()
	main := Worktree{Path: "/repo", Head: "base", Branch: "refs/heads/main"}
	lane := Worktree{Path: "/lane", Head: "base", Branch: "refs/heads/tillr/lane-1"}
	before := &Boundary{Repo: "/repo", Targets: []string{lane.Path}, Refs: map[string]string{}, Worktrees: []Worktree{main, lane}}
	after := &Boundary{Repo: before.Repo, Targets: before.Targets, Refs: map[string]string{fixer.ObservedTrunkRef: "new", fixer.LostTrunkRef: "old"}, Worktrees: before.Worktrees}
	for _, compare := range []func(*Boundary, *Boundary) ([]Violation, error){Compare, CompareRun} {
		if violations, err := compare(before, after); err != nil || len(violations) != 0 {
			t.Fatalf("loop history pins convicted a run: %v / %v", violations, err)
		}
	}
	after.Refs["refs/tillr/trunk-history/unauthorized"] = "rogue"
	if violations, err := Compare(before, after); err != nil || len(violations) != 1 {
		t.Fatalf("unassigned history ref excused by the standalone check: %v / %v", violations, err)
	}
	// A run's bracket observes it rather than convicting: it cannot be attributed.
	if violations, observed, err := CompareRunObserved(before, after); err != nil || len(violations) != 0 || len(observed) != 1 {
		t.Fatalf("unassigned history ref in a run bracket: violations %v, observed %v / %v", violations, observed, err)
	}
}
