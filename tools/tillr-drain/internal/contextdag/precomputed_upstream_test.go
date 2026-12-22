package contextdag

import (
	"context"
	"strings"
	"testing"
	"time"
)

// seedTopicDigest caches both default upstream leaves and a topic-overview digest that recorded
// their hashes at base. It returns the topic params used to key the digest.
func seedTopicDigest(t *testing.T, repoRoot, base, treeBody string) map[string]string {
	t.Helper()
	store := NewStore(repoRoot)
	params := map[string]string{"topic": "pkg:x"}
	tree, err := store.Put(Snapshot{NodeID: LeafTreeAndPackages, BaseSHA: base, WatchPaths: []string{"pkg/**"}, Body: treeBody})
	if err != nil {
		t.Fatalf("Put tree leaf: %v", err)
	}
	docs, err := store.Put(Snapshot{NodeID: LeafDocsIndex, BaseSHA: base, WatchPaths: []string{"docs/**"}, Body: "docs v1"})
	if err != nil {
		t.Fatalf("Put docs leaf: %v", err)
	}
	if _, err := store.Put(Snapshot{
		NodeID:     "topic-overview",
		Params:     params,
		ParamsHash: hashParams(params),
		BaseSHA:    base,
		WatchPaths: []string{"pkg/**"},
		DepHashes:  map[string]string{LeafTreeAndPackages: tree.ContentSHA256, LeafDocsIndex: docs.ContentSHA256},
		Body:       "digest v1",
	}); err != nil {
		t.Fatalf("Put digest: %v", err)
	}
	return params
}

func TestUpstreamStalenessDetectedThroughEntryPoints(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "pkg/a.go", "package pkg\n")
	c1 := commitRepo(t, repoRoot, "init")
	params := seedTopicDigest(t, repoRoot, c1, "tree v1")
	input := RouteInput{RepoRoot: repoRoot, ExplicitTags: []string{"pkg:x"}}

	// Unchanged upstream: the digest is served as a cache hit through every entry point.
	fresh, err := QueryNodeBundle(ctx, "classify", input, "topic-overview", params, c1, c1)
	if err != nil {
		t.Fatalf("QueryNodeBundle fresh: %v", err)
	}
	if fresh.CacheHits != 1 {
		t.Fatalf("unchanged upstream CacheHits = %d, want 1", fresh.CacheHits)
	}
	if _, snap, err := NewStore(repoRoot).Show(ctx, "topic-overview", params, c1); err != nil || snap.Body != "digest v1" {
		t.Fatalf("unchanged Show = %q, %v; want cached digest", snap.Body, err)
	}

	// Warm the deterministic leaves once so the baseline counts only cache hits.
	SeatBundle(ctx, "classify", input, c1, c1)
	seatFresh := SeatBundle(ctx, "classify", input, c1, c1)
	if !strings.Contains(seatFresh.Rendered, "digest v1") {
		t.Fatalf("SeatBundle must include the cached digest, got:\n%s", seatFresh.Rendered)
	}

	// Change an upstream leaf at the same base: the cached digest's DepHashes no longer match.
	if _, err := NewStore(repoRoot).Put(Snapshot{NodeID: LeafTreeAndPackages, BaseSHA: c1, WatchPaths: []string{"pkg/**"}, Body: "tree v2"}); err != nil {
		t.Fatalf("Put changed tree: %v", err)
	}

	stale, err := QueryNodeBundle(ctx, "classify", input, "topic-overview", params, c1, c1)
	if err != nil {
		t.Fatalf("QueryNodeBundle stale: %v", err)
	}
	if stale.CacheHits != 0 {
		t.Fatalf("changed upstream QueryNodeBundle CacheHits = %d, want 0 (dep_hash_mismatch)", stale.CacheHits)
	}

	// The two deterministic leaves stay fresh; only the digest loses its fresh hit.
	seat := SeatBundle(ctx, "classify", input, c1, c1)
	if seat.CacheHits != seatFresh.CacheHits-1 {
		t.Fatalf("changed upstream SeatBundle CacheHits = %d, want %d (digest dep_hash_mismatch)", seat.CacheHits, seatFresh.CacheHits-1)
	}

	res, _, err := NewStore(repoRoot).resolveShow(ctx, "topic-overview", params, c1)
	if err != nil {
		t.Fatalf("resolveShow: %v", err)
	}
	if res.Mode == ResolveFresh {
		t.Fatalf("changed upstream Show mode = %s, want non-fresh", res.Mode)
	}
	if res.TriggerReason != "dep_hash_mismatch" {
		t.Fatalf("changed upstream Show TriggerReason = %q, want dep_hash_mismatch", res.TriggerReason)
	}
}

func TestResolvePlannedBundleEnforcesRequestMaxBytes(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	c1 := commitRepo(t, repoRoot, "init")

	plan := PlannedNode{NodeID: LeafBuildContract, Kind: NodeKindDeterministic, Required: true, MaxBytes: 10}
	b := resolvePlannedBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot}, DefaultConfig(), []PlannedNode{plan}, c1, c1, nil)
	if len(b.IncludedNodes) != 0 {
		t.Fatalf("over-cap deterministic build must not be included, got %v", b.IncludedNodes)
	}
	if !containsWarning(b.Warnings, "exceeds max_bytes") {
		t.Fatalf("over-cap build must warn about max_bytes, got %v", b.Warnings)
	}
}

func TestPlanNodesPopulatesDependsOnQuestionAndMaxBytes(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Nodes["custom:digest"] = NodeOverride{
		Kind:      NodeKindLLMDigest,
		Question:  "custom question",
		DependsOn: []string{LeafBuildContract},
		MaxBytes:  99,
	}
	planned := PlanNodes(RouteInput{ExplicitTags: []string{"pkg:x", "custom:digest"}}, cfg)

	var topic, custom, leaf *PlannedNode
	for i := range planned {
		switch {
		case planned[i].NodeID == "topic-overview":
			topic = &planned[i]
		case planned[i].NodeID == "custom:digest":
			custom = &planned[i]
		case planned[i].NodeID == LeafTreeAndPackages:
			leaf = &planned[i]
		}
	}
	if topic == nil || custom == nil {
		t.Fatalf("expected topic-overview and custom:digest in plan, got %+v", planned)
	}
	if strings.Join(topic.DependsOn, ",") != LeafTreeAndPackages+","+LeafDocsIndex {
		t.Fatalf("topic-overview DependsOn = %v", topic.DependsOn)
	}
	if !strings.Contains(topic.Question, "pkg:x") || topic.MaxBytes != DefaultNodeMaxBytes {
		t.Fatalf("topic-overview Question/MaxBytes = %q/%d", topic.Question, topic.MaxBytes)
	}
	if custom.Question != "custom question" || custom.MaxBytes != 99 || strings.Join(custom.DependsOn, ",") != LeafBuildContract {
		t.Fatalf("override not applied: %+v", *custom)
	}
	if leaf != nil && leaf.MaxBytes != 0 {
		t.Fatalf("deterministic leaf MaxBytes = %d, want 0 (uncapped)", leaf.MaxBytes)
	}
}

func TestPlanQueryNodeLeavesLargeDeterministicLeafUncapped(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	c1 := commitRepo(t, repoRoot, "init")
	large := strings.Repeat("x", DefaultNodeMaxBytes*3)
	if _, err := NewStore(repoRoot).Put(Snapshot{NodeID: LeafBuildContract, BaseSHA: c1, WatchPaths: []string{"Taskfile.yml"}, Body: large}); err != nil {
		t.Fatalf("Put large leaf: %v", err)
	}

	pn, ok, err := planQueryNode(RouteInput{RepoRoot: repoRoot}, DefaultConfig(), LeafBuildContract, nil)
	if err != nil || !ok {
		t.Fatalf("planQueryNode = %v, %v", ok, err)
	}
	if pn.MaxBytes != 0 {
		t.Fatalf("deterministic leaf MaxBytes = %d, want 0", pn.MaxBytes)
	}
	b, err := QueryNodeBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot}, LeafBuildContract, nil, c1, c1)
	if err != nil {
		t.Fatalf("QueryNodeBundle large leaf rejected: %v", err)
	}
	if !strings.Contains(b.Rendered, large) {
		t.Fatalf("large deterministic leaf body must be served, got %d bytes", len(b.Rendered))
	}
}
