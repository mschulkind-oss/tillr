package boundary

import "testing"

// A worktree a sibling lane's run registers inside the sibling's own lane directory is the
// sibling's doing. On 2026-11-15, with nine runs in flight, one run added a scratch
// worktree under its lane directory and five other runs that ended while it existed were
// each convicted of it, although the path named the lane and the run that wrote it.
func TestARunIsNotConvictedOfAWorktreeInsideASiblingLanesDirectory(t *testing.T) {
	t.Parallel()
	mainWT := Worktree{Path: "/repo", Head: "aaa", Branch: "refs/heads/main"}
	own := Worktree{Path: "/repo/.tillr/lanes/lane-1/worktree", Head: "aaa", Branch: "refs/heads/tillr/x/lane-1"}
	sibling := Worktree{Path: "/repo/.tillr/lanes/lane-5/worktree", Head: "aaa", Branch: "refs/heads/tillr/x/lane-5"}
	scratch := Worktree{Path: "/repo/.tillr/lanes/lane-5/durable/run-a3/old-recipe", Head: "aaa"}
	snap := func(worktrees ...Worktree) *Boundary {
		return &Boundary{
			Repo:        "/repo",
			Targets:     []string{own.Path},
			SiblingDirs: []string{"/repo/.tillr/lanes/lane-5"},
			Refs:        map[string]string{},
			Worktrees:   worktrees,
		}
	}

	appeared, err := compareAll(snap(mainWT, own, sibling), snap(mainWT, own, sibling, scratch))
	if err != nil {
		t.Fatal(err)
	}
	if len(appeared) != 0 {
		t.Fatalf("a worktree that appeared inside a sibling lane's directory convicted this run: %v", appeared)
	}
	gone, err := compareAll(snap(mainWT, own, sibling, scratch), snap(mainWT, own, sibling))
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 0 {
		t.Fatalf("a worktree that went away inside a sibling lane's directory convicted this run: %v", gone)
	}
}

// The excuse is the sibling's directory and nothing wider: a worktree that appears in the
// run's own lane directory, or anywhere else, is still observed on this run's bracket — as
// information, since a worktree registration cannot be attributed to the run
// (CompareRunObserved).
func TestAWorktreeOutsideASiblingLanesDirectoryIsObserved(t *testing.T) {
	t.Parallel()
	mainWT := Worktree{Path: "/repo", Head: "aaa", Branch: "refs/heads/main"}
	own := Worktree{Path: "/repo/.tillr/lanes/lane-1/worktree", Head: "aaa", Branch: "refs/heads/tillr/x/lane-1"}
	for _, path := range []string{
		"/repo/.tillr/lanes/lane-1/durable/run-a1/scratch",
		"/repo/elsewhere",
		"/repo/.tillr/lanes/lane-50/worktree",
	} {
		before := &Boundary{Repo: "/repo", Targets: []string{own.Path}, SiblingDirs: []string{"/repo/.tillr/lanes/lane-5"},
			Refs: map[string]string{}, Worktrees: []Worktree{mainWT, own}}
		after := &Boundary{Repo: "/repo", Targets: []string{own.Path}, SiblingDirs: []string{"/repo/.tillr/lanes/lane-5"},
			Refs: map[string]string{}, Worktrees: []Worktree{mainWT, own, {Path: path, Head: "aaa"}}}
		violations, observed, err := CompareRunObserved(before, after)
		if err != nil {
			t.Fatal(err)
		}
		if len(violations) != 0 || len(observed) != 1 || observed[0].Kind != "worktree" || observed[0].Where != path {
			t.Fatalf("a worktree appearing at %s answered violations %v, observed %v, want the one observation naming it", path, violations, observed)
		}
	}
}

// Concurrent lanes stage and retire sibling item and lane branches under
// refs/heads/tillr/items-<8hex>/* and refs/heads/tillr/lanes-<8hex>/* (and their -nodes
// counterparts) while other runs are in flight. CompareRunObserved must ignore these
// sibling-managed branches and worktrees rather than flagging them as outside-lane changes,
// while still observing unmanaged refs and target-branch switches.
func TestCompareRunObservedIgnoresSiblingManagedItemAndLaneBranches(t *testing.T) {
	t.Parallel()
	mainWT := Worktree{Path: "/repo", Head: "aaa", Branch: "refs/heads/main"}
	own := Worktree{Path: "/repo/.tillr/items/item-a/worktree", Head: "aaa", Branch: "refs/heads/tillr/items-12345678/item-a"}
	siblingWT := Worktree{Path: "/repo/.tillr/items/item-b/worktree", Head: "bbb", Branch: "refs/heads/tillr/items-12345678/item-b"}

	snap := func(refs map[string]string, worktrees ...Worktree) *Boundary {
		return &Boundary{
			Repo:      "/repo",
			Targets:   []string{own.Path},
			LaneRoot:  "/repo/.tillr/items",
			LaneScope: "items-12345678",
			Refs:      refs,
			Worktrees: worktrees,
		}
	}

	siblingRefs := map[string]string{
		"refs/heads/tillr/items-12345678/item-b":                        "bbb",
		"refs/heads/tillr/items-abcdef01/item-c":                        "ccc",
		"refs/heads/tillr/items-12345678-nodes/item-b/work-p1-abcdef01": "ddd",
		"refs/heads/tillr/lanes-deadbeef/lane-2":                        "eee",
		"refs/heads/tillr/lanes-deadbeef-nodes/item-d/work-p1-12345678": "fff",
	}
	// Appearing during the run (including a sibling item worktree not pre-listed in SiblingDirs).
	siblingWithOwn := map[string]string{"refs/heads/tillr/items-12345678/item-a": "aaa"}
	for k, v := range siblingRefs {
		siblingWithOwn[k] = v
	}
	violations, observed, err := CompareRunObserved(
		snap(map[string]string{"refs/heads/tillr/items-12345678/item-a": "aaa"}, mainWT, own),
		snap(siblingWithOwn, mainWT, own, siblingWT),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 || len(observed) != 0 {
		t.Fatalf("sibling managed item/lane refs appearing produced violations=%v observed=%v, want none", violations, observed)
	}

	// Moving and disappearing during the run.
	moved := map[string]string{
		"refs/heads/tillr/items-12345678/item-a": "aaa",
		"refs/heads/tillr/items-12345678/item-b": "bbb2",
	}
	violations, observed, err = CompareRunObserved(
		snap(siblingWithOwn, mainWT, own, siblingWT),
		snap(moved, mainWT, own),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 || len(observed) != 0 {
		t.Fatalf("sibling managed item/lane refs moving/disappearing produced violations=%v observed=%v, want none", violations, observed)
	}

	// Unmanaged / rogue refs under refs/heads/tillr/ must still be observed.
	for _, ref := range []string{
		"refs/heads/tillr/x/rogue",
		"refs/heads/tillr/other/desk-doc",
		"refs/heads/tillr/items-nothex/item-b",
		"refs/heads/tillr/items-12345678/nested/extra",
	} {
		before := snap(map[string]string{"refs/heads/tillr/items-12345678/item-a": "aaa"}, mainWT, own)
		after := snap(map[string]string{"refs/heads/tillr/items-12345678/item-a": "aaa", ref: "999"}, mainWT, own)
		violations, observed, err := CompareRunObserved(before, after)
		if err != nil {
			t.Fatal(err)
		}
		if len(violations) != 0 || len(observed) != 1 || observed[0].Kind != "ref" || observed[0].Ref != ref {
			t.Fatalf("unmanaged ref %s produced violations=%v observed=%v, want 1 ref observation", ref, violations, observed)
		}
	}

	// If the target worktree detaches from its own items-<8hex> branch and that branch moves,
	// it must NOT be excused as a sibling branch.
	detachedOwn := own
	detachedOwn.Branch = ""
	violations, observed, err = CompareRunObserved(
		snap(map[string]string{"refs/heads/tillr/items-12345678/item-a": "aaa"}, mainWT, own),
		snap(map[string]string{"refs/heads/tillr/items-12345678/item-a": "aaa2"}, mainWT, detachedOwn),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 || len(observed) != 1 || observed[0].Ref != "refs/heads/tillr/items-12345678/item-a" {
		t.Fatalf("target branch move after detach produced violations=%v observed=%v, want 1 ref observation", violations, observed)
	}
}
