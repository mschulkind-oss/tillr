package rewritehistory

import (
	"context"
	"strings"
	"testing"
)

// A kept candidate head whose parent is the old trunk must be replayed onto the rewritten base;
// a replay conflict must surface as a conflict, never as the unreparented kept head.
func TestAdoptKeptHeadReparentsOrConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	kept := commitFile(t, dir, "b.txt", "feature\n", "add b")
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", baseOld)
	baseNew := commitFile(t, dir, "c.txt", "scrub\n", "base2")
	r := Repo{Dir: dir}
	got, err := adoptKeptHead(ctx, r, kept, Candidate{BaseOld: baseOld, HeadOld: kept, BaseNew: baseNew})
	if err != nil || got.Conflict != nil || got.HeadNew == kept || got.HeadNew == "" {
		t.Fatalf("clean reparent: %+v err=%v", got, err)
	}
	if p := gitIn(t, dir, "rev-parse", got.HeadNew+"^"); p != baseNew {
		t.Errorf("reparented head parent = %s, want %s", p, baseNew)
	}

	// Already parented on the new base: adopted unchanged.
	again, err := adoptKeptHead(ctx, r, got.HeadNew, Candidate{BaseOld: baseNew, HeadOld: got.HeadNew, BaseNew: baseNew})
	if err != nil || again.Conflict != nil || again.HeadNew != got.HeadNew {
		t.Fatalf("already parented: %+v err=%v", again, err)
	}

	dir2 := newRepo(t)
	base2Old := commitFile(t, dir2, "a.txt", "one\n", "base")
	kept2 := commitFile(t, dir2, "a.txt", "mine\n", "edit")
	gitIn(t, dir2, "checkout", "-q", "-b", "rewritten", base2Old)
	base2New := commitFile(t, dir2, "a.txt", "scrubbed\n", "scrub")
	got2, err := adoptKeptHead(ctx, Repo{Dir: dir2}, kept2, Candidate{BaseOld: base2Old, HeadOld: kept2, BaseNew: base2New})
	if err != nil || got2.Conflict == nil || got2.HeadNew != "" {
		t.Fatalf("conflict: %+v err=%v; want a conflict and no head", got2, err)
	}
	if len(got2.Conflict.Paths) != 1 || got2.Conflict.Paths[0] != "a.txt" {
		t.Errorf("conflict paths = %v", got2.Conflict.Paths)
	}
}

// A paired retirement keeps its worker commit: the kept head replays on the replayed worker head.
func TestAdoptKeptHeadPairedReplaysWorkerFirst(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	worker := commitFile(t, dir, "w.txt", "work\n", "work")
	head := commitFile(t, dir, "retire.txt", "done\n", "retire")
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", baseOld)
	baseNew := commitFile(t, dir, "c.txt", "x\n", "base2")
	got, err := adoptKeptHead(context.Background(), Repo{Dir: dir}, head, Candidate{BaseOld: baseOld, HeadOld: head, WorkerHeadOld: worker, BaseNew: baseNew})
	if err != nil || got.Conflict != nil || got.WorkerHeadNew == "" {
		t.Fatalf("paired adopt: %+v err=%v", got, err)
	}
	if p := gitIn(t, dir, "rev-parse", got.HeadNew+"^"); p != got.WorkerHeadNew {
		t.Errorf("kept head parent = %s, want replayed worker %s", p, got.WorkerHeadNew)
	}
}

// A carried candidate with a retirement pair must get the replayed worker head and the tree of the
// replayed head, so recoverRetirement can accept it after the rewrite.
func TestTranslateCarriedRawRebindsRetirementTree(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	worker := commitFile(t, dir, "w.txt", "work\n", "work")
	head := commitFile(t, dir, "retire.txt", "done\n", "retire")
	gitIn(t, dir, "checkout", "-q", "-b", "rewritten", baseOld)
	baseNew := commitFile(t, dir, "c.txt", "x\n", "base2")
	r := Repo{Dir: dir}
	replayed, err := r.ReplayCandidate(context.Background(), nil, Candidate{BaseOld: baseOld, HeadOld: head, WorkerHeadOld: worker, BaseNew: baseNew})
	if err != nil || replayed.Conflict != nil || replayed.WorkerHeadNew == "" {
		t.Fatalf("replay: %+v %v", replayed, err)
	}
	raw := map[string]any{"worker_head_sha": worker, "retirement_tree_sha": "stale"}
	if err := translateCarriedRaw(context.Background(), r, raw, replayed); err != nil {
		t.Fatal(err)
	}
	if raw["worker_head_sha"] != replayed.WorkerHeadNew {
		t.Errorf("worker_head_sha = %v, want %s", raw["worker_head_sha"], replayed.WorkerHeadNew)
	}
	want := gitIn(t, dir, "rev-parse", replayed.HeadNew+"^{tree}")
	if raw["retirement_tree_sha"] != want {
		t.Errorf("retirement_tree_sha = %v, want %s", raw["retirement_tree_sha"], want)
	}
	// Parity with drain recoverRetirement: one parent, the replayed worker head, and the
	// recorded maintenance tree. Any mismatch would refuse the retirement after the rewrite.
	if p := gitIn(t, dir, "rev-parse", replayed.HeadNew+"^1"); p != replayed.WorkerHeadNew {
		t.Errorf("replayed head parent = %s, want worker %s", p, replayed.WorkerHeadNew)
	}
	if fields := strings.Fields(gitIn(t, dir, "rev-list", "--parents", "-n", "1", replayed.HeadNew)); len(fields) != 2 {
		t.Errorf("replayed head parents = %v, want exactly one", fields)
	}
}

// An unpaired replay has no retirement, so stale worker and tree bindings must not survive.
func TestTranslateCarriedRawUnpairedDropsStaleBindings(t *testing.T) {
	t.Parallel()
	raw := map[string]any{"worker_head_sha": "old-worker", "retirement_tree_sha": "old-tree", "head_sha": "h"}
	if err := translateCarriedRaw(context.Background(), Repo{}, raw, Replayed{HeadNew: "h"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["worker_head_sha"]; ok {
		t.Errorf("stale worker_head_sha kept: %v", raw)
	}
	if _, ok := raw["retirement_tree_sha"]; ok {
		t.Errorf("stale retirement_tree_sha kept: %v", raw)
	}
	if raw["head_sha"] != "h" {
		t.Errorf("unrelated key changed: %v", raw)
	}
}

// A kept head that is missing from the object store is a hard replay error, never a conflict and
// never an adopted head.
func TestAdoptKeptHeadMissingHeadIsError(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	baseOld := commitFile(t, dir, "a.txt", "one\n", "base")
	got, err := adoptKeptHead(context.Background(), Repo{Dir: dir}, strings.Repeat("0", 40), Candidate{BaseOld: baseOld, HeadOld: baseOld, BaseNew: baseOld})
	if err == nil {
		t.Fatalf("missing kept head adopted: %+v", got)
	}
	if got.HeadNew != "" || got.Conflict != nil {
		t.Errorf("error path returned a head or conflict: %+v", got)
	}
}
