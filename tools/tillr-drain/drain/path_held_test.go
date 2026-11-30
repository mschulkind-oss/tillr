package drain

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	"github.com/mschulkind-oss/tillr-item/item"
)

// commitFiles writes files in a fresh repository and answers the base and head shas.
func pathHeldRepo(t *testing.T, files map[string]string) (root, base, head string) {
	t.Helper()
	root = t.TempDir()
	runGitPlain := func(args ...string) string {
		return runGit(t, root, args...)
	}
	runGitPlain("init", "-q")
	os.WriteFile(filepath.Join(root, "seed"), []byte("x"), 0o644)
	runGitPlain("add", "-A")
	runGitPlain("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "seed")
	base = strings.TrimSpace(runGitPlain("rev-parse", "HEAD"))
	for name, body := range files {
		full := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(body), 0o644)
	}
	runGitPlain("add", "-A")
	runGitPlain("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "work")
	head = strings.TrimSpace(runGitPlain("rev-parse", "HEAD"))
	return root, base, head
}

func pathHeldPlanner(works map[string]*pendingWork, states map[string]string) *planner {
	return &planner{itemStates: states, works: works, latest: map[string]string{}, obstacleHolds: nil, tick: Pass{loopHolds: map[string]string{}}}
}

func TestPathHeldLivePathsSeedFromCommittedDiff(t *testing.T) {
	root, base, head := pathHeldRepo(t, map[string]string{
		"tools/tillr/foo.go":                      "package x",
		"tools/tillr/buildstamp/support-revision": "rev",
		"tools/tillr-view/web/dist/app.js":        "js",
	})
	ready := defaultDefinition().Ready
	items := []itemRow{{ItemID: "item-a", State: ready}, {ItemID: "item-b", State: ready}, {ItemID: "item-c", State: ready}}
	works := map[string]*pendingWork{
		"item-a": {Candidate: &Candidate{ItemID: "item-a", BaseSHA: base, HeadSHA: head}},
		// item-c holds the same diff but is parked on a fault with no live run.
		"item-c": {Done: true, Candidate: &Candidate{ItemID: "item-c", BaseSHA: base, HeadSHA: head}},
	}
	p := pathHeldPlanner(works, map[string]string{"item-a": ready, "item-b": ready, "item-c": ready})
	p.seedLivePaths(items, works, map[string]ItemFault{"item-c": {}}, root)

	want := []string{"tools/tillr/foo.go", "yolo-packs/tillr/files/local/share/tillr/tillr/foo.go"}
	if got := p.ownPaths["item-a"]; !slices.Equal(got, want) {
		t.Fatalf("claim = %v, want %v (support-revision and web/dist are shared outputs)", got, want)
	}
	if _, ok := p.ownPaths["item-c"]; ok {
		t.Fatalf("a parked item with no live run holds nothing: %v", p.ownPaths["item-c"])
	}
	holder, contended := p.livePaths.Contended("item-b", 1, []string{"tools/tillr/foo.go", "tools/tillr/other.go"})
	if holder != "item-a" || !slices.Equal(contended, []string{"tools/tillr/foo.go"}) {
		t.Fatalf("holder, contended = %q, %v", holder, contended)
	}
	if holder, _ := p.livePaths.Contended("item-b", 1, []string{"tools/tillr/other.go"}); holder != "" {
		t.Fatalf("a disjoint item must not be held: %q", holder)
	}
}

func TestPathHeldConflictRepairSerialIdleHoldersBlockLaterItemsOnly(t *testing.T) {
	live := pathclaims.Live{}
	paths := []string{"docs/a.md"}
	live.Add(pathclaims.Holder{Item: "item-a", Order: 0}, paths)
	live.Add(pathclaims.Holder{Item: "item-b", Order: 1}, paths)
	if holder, _ := live.Contended("item-a", 0, paths); holder != "" {
		t.Fatalf("the earliest idle holder must dispatch first, held by %q", holder)
	}
	if holder, got := live.Contended("item-b", 1, paths); holder != "item-a" || !slices.Equal(got, paths) {
		t.Fatalf("the later idle holder waits on the earlier: %q %v", holder, got)
	}
	// Once item-a dispatches it claims the file live, and item-b stays held.
	live.Add(pathclaims.Holder{Item: "item-a", Live: true, Order: 0}, paths)
	if holder, _ := live.Contended("item-b", 1, paths); holder != "item-a" {
		t.Fatalf("holder = %q", holder)
	}
	// A mirror-only squash conflict claims nothing of its own.
	root, base, head := pathHeldRepo(t, map[string]string{"docs/z.md": "z"})
	got := pathclaims.CandidatePaths(root, base, head, []string{"CONFLICT (content): Merge conflict in tools/tillr/buildstamp/support-revision"})
	if !slices.Equal(got, []string{"docs/z.md"}) {
		t.Fatalf("claim = %v", got)
	}
}

func TestPathHeldDecisionNamesHolderAndPaths(t *testing.T) {
	d := Decision{ItemID: "item-b", Action: ActionHold, Reason: ReasonPathHeld, DeferredBy: "item-a", ContendedPaths: []string{"docs/a.md"}}
	if got := holdText(d); !strings.Contains(got, "item-a") || !strings.Contains(got, "docs/a.md") {
		t.Fatalf("holdText = %q", got)
	}
	if !strings.Contains(heldDetail([]Decision{d}), "1 deferred item(s)") {
		t.Fatal("a path hold is a deferral, not a held item")
	}
	if class, _, mover := whyPresentation(d); class != "waits on work" || mover != "item-a" {
		t.Fatalf("class, mover = %q, %q", class, mover)
	}
}

func TestConflictDesignClaimHoldsSecondItemBeforeLane(t *testing.T) {
	root := t.TempDir()
	ready := defaultDefinition().Ready
	items := []itemRow{{ItemID: "item-a", State: ready, DesignDoc: "docs/x.md"}, {ItemID: "item-b", State: ready, DesignDoc: "docs/x.md"}}
	p := pathHeldPlanner(map[string]*pendingWork{}, map[string]string{})
	p.items = items
	p.seedLivePaths(items, map[string]*pendingWork{}, nil, root)
	p.livePaths.Add(pathclaims.Holder{Item: "item-a", Live: true, Order: 0}, []string{"docs/x.md"})
	holder, contended := p.conflictPathHolder(items[1], item.Conflict{BodyRef: "docs/y.md#b", Text: "see docs/x.md"})
	if holder != "item-a" || !slices.Equal(contended, []string{"docs/x.md"}) {
		t.Fatalf("holder, contended = %q, %v", holder, contended)
	}
	if holder, _ := p.conflictPathHolder(items[0], item.Conflict{BodyRef: "docs/y.md#b"}); holder != "" {
		t.Fatalf("an item never waits on itself: %q", holder)
	}
}

func TestDesignDeskWithoutCommentsStaticClaims(t *testing.T) {
	p := &planner{}
	design := itemRow{ItemID: "item-design-x", DesignDoc: "docs/x.md", Seat: "plan"}
	if got := p.staticClaims(design, Decision{}); !slices.Equal(got, []string{"docs/x.md", "docs/x-plan.md"}) {
		t.Fatalf("mirrored design claims %v", got)
	}
	build := itemRow{ItemID: "item-t", DesignDoc: "docs/x.md", BodyRef: "docs/x-plan.md#t", Seat: "build"}
	if got := p.staticClaims(build, Decision{}); len(got) != 0 {
		t.Fatalf("a build task claims %v", got)
	}
	docs := itemRow{ItemID: "item-d", BodyRef: "docs/x-plan.md#t", Seat: "docs"}
	if got := p.staticClaims(docs, Decision{}); !slices.Equal(got, []string{"docs/x-plan.md"}) {
		t.Fatalf("a docs item claims %v", got)
	}
}

func TestPieceWriteScopeClaimHoldsSecondItem(t *testing.T) {
	root := t.TempDir()
	ready := defaultDefinition().Ready
	items := []itemRow{
		{ItemID: "item-a", State: ready, Delivery: deliveryDecision{Kind: "repo", WritePaths: []string{"x.go"}}},
		{ItemID: "item-b", State: ready, Delivery: deliveryDecision{Kind: "repo", WritePaths: []string{"x.go"}}},
	}
	p := pathHeldPlanner(map[string]*pendingWork{}, map[string]string{})
	p.items = items
	p.seedLivePaths(items, map[string]*pendingWork{}, nil, root)
	d := Decision{}
	claim := p.declaredClaims(items[1], d)
	p.livePaths.Add(pathclaims.Holder{Item: "item-a", Live: true, Order: 0}, p.declaredClaims(items[0], d))
	if holder, contended := p.livePaths.Contended("item-b", 1, claim); holder != "item-a" || !slices.Equal(contended, []string{"x.go"}) {
		t.Fatalf("holder, contended = %q, %v", holder, contended)
	}
	piece := Decision{Workflow: &Workflow{Stages: []WorkflowStage{{ID: "p", Access: "write", WriteScope: WorkflowScope{Paths: []string{"y.go"}}}}}}
	if got := p.declaredClaims(items[1], piece); !slices.Equal(got, []string{"y.go"}) {
		t.Fatalf("a piece claims its exact write_scope: %v", got)
	}
	p.tick.ClassifyUnanchored = true
	if !p.unanchored(items[0]) {
		t.Fatal("an item with no static or committed path is unanchored")
	}
}

func TestHeldPieceLaneReleaseOnlyAfterACommittedStage(t *testing.T) {
	multi := &Workflow{Stages: []WorkflowStage{{ID: "a", Access: "write"}, {ID: "b", Access: "write"}}}
	row := itemRow{ItemID: "item-a"}
	ready := func(index int, nodeBase, base string) *pendingWork {
		return &pendingWork{Ready: true, BaseSHA: base, Decision: Decision{Workflow: multi, NodeIndex: index, NodeBaseSHA: nodeBase}}
	}
	if !heldAfterCommit(row, ready(1, "head", "base")) {
		t.Fatal("a held second piece after a committed first piece releases its lane")
	}
	if heldAfterCommit(row, ready(1, "base", "base")) || heldAfterCommit(row, ready(0, "head", "base")) {
		t.Fatal("nothing committed: the lane holds nothing worth pinning")
	}
	single := &pendingWork{Ready: true, BaseSHA: "base", Decision: Decision{Workflow: &Workflow{Stages: []WorkflowStage{{ID: "p", Access: "read_only"}, {ID: "w", Access: "write"}}}, NodeIndex: 1, NodeBaseSHA: "head"}}
	if heldAfterCommit(row, single) {
		t.Fatal("a single write node is not a multi-write workflow")
	}
	if !heldAfterCommit(itemRow{ItemID: "item-b", Delivery: deliveryDecision{Kind: "both", Fork: "pi"}}, single) {
		t.Fatal("a both delivery is multi-write")
	}
}

func TestPathHeldLiveContendedRanksLiveThenOrderPerHolder(t *testing.T) {
	live := pathclaims.Live{}
	live.Add(pathclaims.Holder{Item: "idle-early", Order: 0}, []string{"a.go"})
	live.Add(pathclaims.Holder{Item: "idle-late", Order: 3}, []string{"b.go"})
	live.Add(pathclaims.Holder{Item: "mover", Live: true, Order: 5}, []string{"a.go", "c.go"})
	holder, contended := live.Contended("item-x", 9, []string{"a.go", "b.go", "c.go"})
	if holder != "mover" || !slices.Equal(contended, []string{"a.go", "c.go"}) {
		t.Fatalf("holder, contended = %q, %v; want the live mover and only its files", holder, contended)
	}
	holder, contended = live.Contended("item-x", 9, []string{"b.go", "a.go"})
	if holder != "mover" || !slices.Equal(contended, []string{"a.go"}) {
		t.Fatalf("holder, contended = %q, %v", holder, contended)
	}
	if holder, _ := live.Contended("item-x", 1, []string{"b.go"}); holder != "" {
		t.Fatalf("an item placed before an idle holder is not held: %q", holder)
	}
}

func TestPathHeldWaitingCandidateIsNotLiveAndYieldsToHigherPlacedMover(t *testing.T) {
	root, base, head := pathHeldRepo(t, map[string]string{"tools/tillr/foo.go": "package x"})
	ready := defaultDefinition().Ready
	// order: mover (0), waiting candidate (1), examined candidate (2), later item (3).
	items := []itemRow{{ItemID: "item-h", State: ready}, {ItemID: "item-c", State: ready}, {ItemID: "item-e", State: ready}, {ItemID: "item-l", State: ready}}
	works := map[string]*pendingWork{
		"item-c": {Gated: true, Candidate: &Candidate{ItemID: "item-c", BaseSHA: base, HeadSHA: head}},
		"item-e": {Examining: true, Candidate: &Candidate{ItemID: "item-e", BaseSHA: base, HeadSHA: head}},
	}
	p := pathHeldPlanner(works, map[string]string{"item-h": ready, "item-c": ready, "item-e": ready, "item-l": ready})
	p.seedLivePaths(items, works, nil, root)
	file := "tools/tillr/foo.go"
	if h := p.livePaths[file]; h.Item != "item-e" || !h.Live {
		t.Fatalf("the examined candidate is the live holder, got %+v", h)
	}
	if h := p.livePaths["yolo-packs/tillr/files/local/share/tillr/tillr/foo.go"]; !h.Live {
		t.Fatalf("mirror claim must follow: %+v", h)
	}

	// Without the examined candidate, the waiting one is idle and a higher-placed item passes it.
	delete(works, "item-e")
	p.seedLivePaths(items, works, nil, root)
	if h := p.livePaths[file]; h.Item != "item-c" || h.Live || h.Order != 1 {
		t.Fatalf("a waiting candidate holds idle at its order, got %+v", h)
	}
	if holder, _ := p.livePaths.Contended("item-h", 0, []string{file}); holder != "" {
		t.Fatalf("a higher-placed item must pass a waiting candidate, held by %q", holder)
	}
	if holder, _ := p.livePaths.Contended("item-l", 3, []string{file}); holder != "item-c" {
		t.Fatalf("a lower-placed item stays behind the waiting candidate, held by %q", holder)
	}

	// The higher-placed item dispatches and goes live: the candidate's judgment holds.
	p.livePaths.Add(pathclaims.Holder{Item: "item-h", Live: true, Order: 0}, []string{file})
	holder, contended := p.candidatePathHolder(items[1], works["item-c"])
	if holder != "item-h" || !slices.Equal(contended, []string{file}) {
		t.Fatalf("holder, contended = %q, %v", holder, contended)
	}
	// It resumes once the mover no longer holds.
	p.seedLivePaths(items, works, nil, root)
	if holder, _ := p.candidatePathHolder(items[1], works["item-c"]); holder != "" {
		t.Fatalf("a candidate with no live holder judges: %q", holder)
	}
}

func TestPathHeldOpenFixerPassesWaitingCandidates(t *testing.T) {
	root, base, head := pathHeldRepo(t, map[string]string{"tools/tillr/foo.go": "package x"})
	ready := defaultDefinition().Ready
	items := []itemRow{{ItemID: "item-c", State: ready}, {ItemID: "fixer-main-aaaa", State: ready}}
	works := map[string]*pendingWork{
		"item-c": {Candidate: &Candidate{ItemID: "item-c", BaseSHA: base, HeadSHA: head}},
	}
	p := pathHeldPlanner(works, map[string]string{"item-c": ready, "fixer-main-aaaa": ready})
	p.fixerOpen = "fixer-main-aaaa"
	p.seedLivePaths(items, works, nil, root)
	if _, ok := p.livePaths["tools/tillr/foo.go"]; ok {
		t.Fatalf("an open fixer passes a waiting non-fixer candidate: %+v", p.livePaths)
	}
	p.livePaths.Add(pathclaims.Holder{Item: "fixer-main-aaaa", Live: true, Order: 1}, []string{"tools/tillr/foo.go"})
	if holder, _ := p.candidatePathHolder(items[0], works["item-c"]); holder != "fixer-main-aaaa" {
		t.Fatalf("the candidate's judgment holds behind the live fixer: %q", holder)
	}
}
