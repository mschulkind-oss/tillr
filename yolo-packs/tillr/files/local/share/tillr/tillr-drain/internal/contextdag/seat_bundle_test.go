package contextdag

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSeatBundleCacheHitServesCachedBodyWithoutRebuild(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	c1 := commitRepo(t, repoRoot, "init")

	store := NewStore(repoRoot)
	if _, err := store.Put(Snapshot{
		NodeID:     LeafBuildContract,
		BaseSHA:    c1,
		WatchPaths: []string{"Taskfile.yml"},
		Body:       "cached build contract marker",
	}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	b := SeatBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot}, c1, c1)
	if !strings.Contains(b.Rendered, "cached build contract marker") {
		t.Fatalf("cache hit must serve the cached body, got:\n%s", b.Rendered)
	}
	if !strings.Contains(b.Rendered, "### Context: "+LeafBuildContract+" (as of "+c1+")") {
		t.Fatalf("cache hit must label the snapshot as of its base, got:\n%s", b.Rendered)
	}
	if strings.Contains(b.Rendered, "Delta since") {
		t.Fatalf("unchanged base must not render a delta block, got:\n%s", b.Rendered)
	}
}

func TestSeatBundleSmallWatchedDeltaServesCachedBodyPlusDelta(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "pkg/a.go", "package pkg\n")
	c1 := commitRepo(t, repoRoot, "init")

	store := NewStore(repoRoot)
	if _, err := store.Put(Snapshot{
		NodeID:     LeafTreeAndPackages,
		BaseSHA:    c1,
		WatchPaths: []string{"pkg/**"},
		Body:       "cached tree marker",
	}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	writeRepoFile(t, repoRoot, "pkg/b.go", "package pkg\n")
	c2 := commitRepo(t, repoRoot, "add b")

	b := SeatBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot}, c2, c2)
	if !strings.Contains(b.Rendered, "cached tree marker") {
		t.Fatalf("small delta must serve the cached body, got:\n%s", b.Rendered)
	}
	if !strings.Contains(b.Rendered, "(as of "+c1+")") {
		t.Fatalf("snapshot must be labelled as of its cached base %s, got:\n%s", c1, b.Rendered)
	}
	if !strings.Contains(b.Rendered, "Delta since "+shortSHA(c1)+" (1 commits") {
		t.Fatalf("small watched delta must render a delta block, got:\n%s", b.Rendered)
	}
}

func TestSeatBundleSkipsUncachedLLMDigestWithoutBuilding(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	c1 := commitRepo(t, repoRoot, "init")

	b := SeatBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot, ExplicitTags: []string{"docs:design-pair:missing"}}, c1, c1)
	for _, id := range b.IncludedNodes {
		if id == "topic-overview" {
			t.Fatalf("uncached llm-digest must not be included, got included nodes %v", b.IncludedNodes)
		}
	}
	if !containsWarning(b.Warnings, "skipped node topic-overview: not cached") {
		t.Fatalf("uncached llm-digest must be logged as skipped, got warnings %v", b.Warnings)
	}
	if _, found, err := NewStore(repoRoot).Get("topic-overview", hashParams(map[string]string{"topic": "docs:design-pair:missing"})); err != nil || found {
		t.Fatalf("uncached llm-digest must not be built or stored: found=%v err=%v", found, err)
	}
}

func TestSeatBundleDropsLowestPriorityTopicDigestFirstUnderCap(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	c1 := commitRepo(t, repoRoot, "init")

	store := NewStore(repoRoot)
	pkgTag := "pkg:oversized"
	designTag := "docs:design-pair:small"
	putTopic := func(tag, body string) {
		if _, err := store.Put(Snapshot{
			NodeID:     "topic-overview",
			ParamsHash: hashParams(map[string]string{"topic": tag}),
			BaseSHA:    c1,
			Body:       body,
		}); err != nil {
			t.Fatalf("Put(%s) failed: %v", tag, err)
		}
	}
	putTopic(pkgTag, strings.Repeat("x", DefaultSeatMaxBytes))
	putTopic(designTag, "small design digest marker")

	input := RouteInput{RepoRoot: repoRoot, ExplicitTags: []string{pkgTag, designTag}}
	b := SeatBundle(ctx, "classify", input, c1, c1)
	if b.BudgetBytes != DefaultSeatMaxBytes {
		t.Fatalf("classify BudgetBytes = %d, want %d", b.BudgetBytes, DefaultSeatMaxBytes)
	}
	if len(b.Rendered) > DefaultSeatMaxBytes {
		t.Fatalf("rendered %d bytes exceeds seat cap %d", len(b.Rendered), DefaultSeatMaxBytes)
	}
	if !b.Truncated {
		t.Fatalf("oversized topic digest must mark the bundle truncated")
	}
	if !strings.Contains(b.Rendered, "small design digest marker") {
		t.Fatalf("higher-priority design digest must survive the cap, got:\n%.200s", b.Rendered)
	}
	if strings.Contains(b.Rendered, strings.Repeat("x", 1024)) {
		t.Fatalf("lowest-priority pkg digest must be dropped, not rendered")
	}
	if !containsWarning(b.Warnings, "dropped node topic-overview") {
		t.Fatalf("dropped digest must be logged, got warnings %v", b.Warnings)
	}
}

func TestSeatBundleUsesExplicitCacheRootWithoutDirtyingRepo(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	cacheRoot := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	head := commitRepo(t, repoRoot, "init")
	store := NewStoreAt(repoRoot, filepath.Join(cacheRoot, DefaultCacheDir))
	if _, err := store.Put(Snapshot{
		NodeID: "topic-overview", ParamsHash: hashParams(map[string]string{"topic": "docs:design-pair:cache-root"}),
		BaseSHA: head, Body: "external cache topic marker",
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	b := SeatBundle(ctx, "classify", RouteInput{
		RepoRoot: repoRoot, CacheRoot: cacheRoot, ExplicitTags: []string{"docs:design-pair:cache-root"},
	}, head, head)
	if !strings.Contains(b.Rendered, "external cache topic marker") {
		t.Fatalf("seat bundle did not read explicit cache root:\n%s", b.Rendered)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, DefaultCacheDir)); !os.IsNotExist(err) {
		t.Fatalf("repo cache was dirtied: %v", err)
	}
}

func TestSeatBundleResolvesHeadAndCachesRebuildAtHead(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "old\n")
	base := commitRepo(t, repoRoot, "base")
	writeRepoFile(t, repoRoot, "README.md", "new\n")
	head := commitRepo(t, repoRoot, "head")

	b := SeatBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot}, base, "")
	if strings.TrimSpace(b.Rendered) == "" {
		t.Fatal("SeatBundle did not resolve HEAD")
	}
	for _, id := range b.IncludedNodes {
		if id == "topic-overview" {
			continue
		}
		snap, found, err := NewStore(repoRoot).Get(id, "")
		if err != nil || !found {
			continue
		}
		if snap.BaseSHA != head {
			t.Fatalf("snapshot %s BaseSHA = %q, want resolved HEAD %q", id, snap.BaseSHA, head)
		}
	}
}

func TestSeatBundleWithoutGitHeadDoesNotPersistEmptyBase(t *testing.T) {
	repoRoot := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	SeatBundle(ctx, "classify", RouteInput{RepoRoot: repoRoot}, "", "")
	if _, err := os.Stat(filepath.Join(repoRoot, DefaultCacheDir)); !os.IsNotExist(err) {
		t.Fatalf("cache was created without a git HEAD: %v", err)
	}
}

func TestSeatBundleReviewSeatUsesReviewCap(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "readme\n")
	c1 := commitRepo(t, repoRoot, "init")

	b := SeatBundle(ctx, "review", RouteInput{RepoRoot: repoRoot}, c1, c1)
	if b.BudgetBytes != DefaultReviewSeatMaxBytes {
		t.Fatalf("review BudgetBytes = %d, want %d", b.BudgetBytes, DefaultReviewSeatMaxBytes)
	}
}

func containsWarning(warnings []string, want string) bool {
	for _, w := range warnings {
		if strings.Contains(w, want) {
			return true
		}
	}
	return false
}
