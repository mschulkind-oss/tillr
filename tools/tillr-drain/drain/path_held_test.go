package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestConflictDesignItemsDispatchInParallel(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			UPDATE items SET state='blocked', design_doc='docs/x.md', body_ref='docs/x.md#a' WHERE item_id='item-a';
			UPDATE items SET state='blocked', design_doc='docs/x.md', body_ref='docs/x.md#b' WHERE item_id='item-b';
			INSERT INTO lanes(lane_id,state) VALUES ('lane-1','idle'), ('lane-2','idle');
		`); err != nil {
			return err
		}
		for _, id := range []string{"item-a", "item-b"} {
			if err := appendEffect(tx, "item.conflict", id, map[string]any{
				"item_id":     id,
				"conflict_id": "c-" + id,
				"status":      "raised",
				"waiting_on":  "design",
				"body_ref":    "docs/x.md#" + id,
				"text":        "see docs/x.md",
			}, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	s := openFixture(t, f.storePath)
	defer s.Close()

	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		lanes := []string{"lane-1", "lane-2"}
		envs, err := Plan(r, Pass{AvailableLanes: &lanes, ItemWorktrees: true}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		for _, id := range []string{"item-a", "item-b"} {
			if got := decisions[id]; got.Action != ActionDispatch || got.Seat != "design" {
				t.Fatalf("%s planned %s (%s, seat=%s), want parallel design dispatch", id, got.Action, got.Reason, got.Seat)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDesignDeskWithoutCommentsStaticClaims(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestOverlappingItemsDispatchInParallel(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','idle'), ('lane-2','idle')`); err != nil {
			return err
		}
		for _, id := range []string{"item-a", "item-b"} {
			if err := appendEffectOn(tx, deliveryDecisionKind, "item", id, deliveryDecision{
				Kind:       "repo",
				WritePaths: []string{"tools/tillr-drain/drain/plan.go"},
			}, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	s := openFixture(t, f.storePath)
	defer s.Close()

	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		lanes := []string{"lane-1", "lane-2"}
		envs, err := Plan(r, Pass{AvailableLanes: &lanes, ItemWorktrees: true}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		for _, id := range []string{"item-a", "item-b"} {
			if got := decisions[id]; got.Action != ActionDispatch {
				t.Fatalf("%s planned %s (%s), want parallel dispatch", id, got.Action, got.Reason)
			}
		}
		if decisions["item-a"].LaneID == decisions["item-b"].LaneID {
			t.Fatalf("overlapping items shared a lane: %q", decisions["item-a"].LaneID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPathHeldLiveContendedRanksLiveThenOrderPerHolder(t *testing.T) {
	t.Parallel()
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

func TestWaitingCandidateJudgesAlongsideActiveOverlappingWriter(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-c")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "tools/tillr/foo.go"), []byte("package tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "tools/tillr/foo.go")
	runGit(t, f.root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "foo")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','busy'), ('lane-2','busy')`); err != nil {
			return err
		}
		if err := appendEffectOn(tx, deliveryDecisionKind, "item", "item-a", deliveryDecision{
			Kind:       "repo",
			WritePaths: []string{"tools/tillr/foo.go"},
		}, time.Now().UTC()); err != nil {
			return err
		}
		if err := appendEffectOn(tx, "drain.started", "run", "run-a1", map[string]any{"decision": Decision{
			ItemID:     "item-a",
			Attempt:    1,
			From:       "queued",
			Action:     ActionDispatch,
			To:         "running",
			LaneID:     "lane-1",
			Seat:       "build",
			RunRequest: l.cfg.Policy.Request("item-a", "lane-1", "run-a1", "fixture"),
		}}, time.Now().UTC()); err != nil {
			return err
		}
		if err := appendEffectOn(tx, "drain.started", "run", "run-c1", map[string]any{"decision": Decision{
			ItemID:     "item-c",
			Attempt:    1,
			From:       "queued",
			Action:     ActionDispatch,
			To:         "running",
			LaneID:     "lane-2",
			Seat:       "build",
			RunRequest: l.cfg.Policy.Request("item-c", "lane-2", "run-c1", "fixture"),
		}}, time.Now().UTC()); err != nil {
			return err
		}
		return appendEffectOn(tx, candidateReadyKind, "run", "run-c1", Candidate{
			ItemID:  "item-c",
			LaneID:  "lane-2",
			RunID:   "run-c1",
			BaseSHA: base,
			HeadSHA: head,
		}, time.Now().UTC())
	})
	s := openFixture(t, f.storePath)
	defer s.Close()

	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		lanes := []string{"lane-1", "lane-2"}
		envs, err := Plan(r, Pass{Root: f.root, AvailableLanes: &lanes, ItemWorktrees: true}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		if got := decisions["item-c"]; got.Action != ActionJudge {
			t.Fatalf("item-c planned %s (%s), want ActionJudge alongside active writer", got.Action, got.Reason)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSplitPartStaticClaimsAndClassifySkip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tools/tillr-item/item"), 0o755); err != nil {
		t.Fatal(err)
	}
	partID := "item-part-1"
	parentID := "item-parent-1"

	exactPart := itemRow{ItemID: partID, Seat: "build"}
	p := &planner{
		root: root,
		tick: Pass{ClassifyUnanchored: true},
		items: []itemRow{
			{ItemID: parentID, Delivery: deliveryDecision{Kind: "repo"}},
			exactPart,
		},
		splitParts: map[string]item.SplitPartMembership{
			partID: {
				ParentID: parentID,
				Label:    "p1",
				Part: item.SplitPart{
					Paths:       []string{"tools/tillr-item/item/split.go"},
					SharedFiles: []string{"docs/x.md"},
				},
			},
		},
	}

	got := p.staticClaims(exactPart, Decision{})
	want := []string{
		"tools/tillr-item/item/split.go",
		"yolo-packs/tillr/files/local/share/tillr/tillr-item/item/split.go",
		"docs/x.md",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("staticClaims = %v, want %v", got, want)
	}
	if p.unanchored(exactPart) {
		t.Fatal("exact-file split part must not be unanchored")
	}
	if !p.splitPartSkipClassify(exactPart, nil) {
		t.Fatal("expected classify skip when known == nil")
	}
	if !p.splitPartSkipClassify(exactPart, map[string]bool{"pi": true}) {
		t.Fatal("expected classify skip when parent recorded delivery.Kind == repo")
	}

	// Non-repo parent delivery must not skip classify when fork catalog is present.
	p.items[0].Delivery = deliveryDecision{Kind: "both", Fork: "pi"}
	if p.splitPartSkipClassify(exactPart, map[string]bool{"pi": true}) {
		t.Fatal("expected no classify skip when parent delivery is not repo")
	}
	p.items[0].Delivery = deliveryDecision{Kind: "repo"}

	// Directory, glob, .., or empty paths fall back to unanchored classify.
	for name, paths := range map[string][]string{
		"empty":     nil,
		"directory": {"tools/tillr-item/item"},
		"slash":     {"tools/tillr-item/"},
		"glob":      {"tools/tillr-item/*.go"},
		"traversal": {"../outside.go"},
	} {
		p.splitParts[partID] = item.SplitPartMembership{
			ParentID: parentID,
			Label:    "p1",
			Part:     item.SplitPart{Paths: paths},
		}
		if claims := p.staticClaims(exactPart, Decision{}); len(claims) != 0 {
			t.Errorf("%s: staticClaims = %v, want empty", name, claims)
		}
		if !p.unanchored(exactPart) {
			t.Errorf("%s: expected unanchored == true", name)
		}
		if p.splitPartSkipClassify(exactPart, map[string]bool{"pi": true}) {
			t.Errorf("%s: expected no classify skip", name)
		}
	}
}
