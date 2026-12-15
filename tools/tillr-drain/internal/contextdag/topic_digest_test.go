package contextdag

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

type fakeTopicScout struct {
	calls   atomic.Int32
	request ScoutRequest
	body    string
	err     error
	started chan struct{}
	release chan struct{}
}

func (f *fakeTopicScout) RunScout(ctx context.Context, req ScoutRequest) (string, error) {
	f.calls.Add(1)
	f.request = req
	if f.started != nil {
		close(f.started)
		select {
		case <-f.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return f.body, f.err
}

func TestTopicOverviewCompactorBuildsBoundedColdAndIncrementalBriefs(t *testing.T) {
	leaves := map[string]Snapshot{
		"architecture": {NodeID: "architecture", BaseSHA: "head", Body: "updated architecture leaf"},
		"unrelated":    {NodeID: "unrelated", BaseSHA: "head", Body: "unrelated secret"},
	}
	load := func(_ context.Context, ids []string, head string) ([]Snapshot, error) {
		if head != "head" {
			t.Fatalf("leaf head = %q, want head", head)
		}
		if strings.Join(ids, ",") != "architecture" {
			t.Fatalf("requested upstream leaves = %v, want only architecture", ids)
		}
		return []Snapshot{leaves["architecture"], leaves["unrelated"]}, nil
	}
	cfg := TopicOverviewSpec{
		NodeID: "topic-overview", ParamsHash: "topic-hash", Question: "Summarize architecture",
		DependsOn: []string{"architecture"}, WatchPaths: []string{"docs/design/**"}, MaxBytes: 64,
	}
	scout := &fakeTopicScout{body: "topic digest"}
	compact := NewTopicOverviewCompactor(cfg, load, scout)

	cold, err := compact(context.Background(), Snapshot{}, GitDelta{HeadSHA: "head"})
	if err != nil {
		t.Fatalf("cold compaction: %v", err)
	}
	if !scout.request.ReadOnly || scout.request.Seat != "scout" || scout.request.MaxOutputBytes != 64 {
		t.Fatalf("scout request must be bounded and read-only: %+v", scout.request)
	}
	for _, want := range []string{"Summarize architecture", "depends_on: architecture", "watch_paths: docs/design/**", "updated architecture leaf"} {
		if !strings.Contains(scout.request.Brief, want) {
			t.Errorf("cold brief missing %q: %s", want, scout.request.Brief)
		}
	}
	if strings.Contains(scout.request.Brief, "unrelated secret") {
		t.Fatal("cold brief leaked unrelated data")
	}
	if cold.NodeID != cfg.NodeID || cold.ParamsHash != cfg.ParamsHash || cold.BaseSHA != "head" || cold.Body != "topic digest" {
		t.Fatalf("cold snapshot not anchored to head/config: %+v", cold)
	}
	if strings.Join(cold.WatchPaths, ",") != "docs/design/**" {
		t.Fatalf("snapshot watch paths = %v", cold.WatchPaths)
	}

	scout.request = ScoutRequest{}
	_, err = compact(context.Background(), Snapshot{NodeID: cfg.NodeID, ParamsHash: cfg.ParamsHash, BaseSHA: "old", Body: "cached digest"}, GitDelta{
		BaseSHA: "old", HeadSHA: "head", BaseIsAncestor: true,
		Summary: "scoped delta summary", Stats: DeltaStats{Commits: 1},
	})
	if err != nil {
		t.Fatalf("incremental compaction: %v", err)
	}
	for _, want := range []string{"cached digest", "scoped delta summary", "updated architecture leaf"} {
		if !strings.Contains(scout.request.Brief, want) {
			t.Errorf("incremental brief missing %q: %s", want, scout.request.Brief)
		}
	}
	if strings.Contains(scout.request.Brief, "Summarize architecture") || strings.Contains(scout.request.Brief, "watch_paths:") {
		t.Fatalf("incremental brief included cold-build-only fields: %s", scout.request.Brief)
	}
}

func TestTopicOverviewCompactorHistoryRewriteIsColdAndRejectsOverBudgetOutput(t *testing.T) {
	var loaded int
	load := func(_ context.Context, ids []string, _ string) ([]Snapshot, error) {
		loaded++
		return []Snapshot{{NodeID: ids[0], Body: "leaf"}}, nil
	}
	cfg := TopicOverviewSpec{NodeID: "topic-overview", Question: "cold question", DependsOn: []string{"dep"}, WatchPaths: []string{"docs/**"}, MaxBytes: 4}
	scout := &fakeTopicScout{body: "too long"}
	compact := NewTopicOverviewCompactor(cfg, load, scout)
	_, err := compact(context.Background(), Snapshot{NodeID: cfg.NodeID, BaseSHA: "old", Body: "prior digest"}, GitDelta{BaseSHA: "old", HeadSHA: "new", BaseIsAncestor: false, Summary: "history rewritten"})
	if err == nil || !strings.Contains(err.Error(), "max_bytes") {
		t.Fatalf("over-budget output error = %v, want max_bytes refusal", err)
	}
	if loaded != 1 || strings.Contains(scout.request.Brief, "prior digest") || strings.Contains(scout.request.Brief, "history rewritten") || !strings.Contains(scout.request.Brief, "cold question") {
		t.Fatalf("history rewrite must cold rebuild, loaded=%d brief=%s", loaded, scout.request.Brief)
	}
	if scout.request.MaxOutputBytes != 4 {
		t.Fatalf("runner output budget = %d, want 4", scout.request.MaxOutputBytes)
	}
}

func TestTopicOverviewCompactionStoresSuccessfulDigestAtHead(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	writeRepoFile(t, repoRoot, "docs/topic.md", "topic source\n")
	head := commitRepo(t, repoRoot, "topic source")
	scout := &fakeTopicScout{body: "generated topic digest"}
	compact := NewTopicOverviewCompactor(TopicOverviewSpec{
		NodeID: "topic-overview", ParamsHash: "topic-hash", WatchPaths: []string{"docs/**"}, MaxBytes: 64,
	}, nil, scout)
	resolver := NewResolver(store, DefaultDeltaThresholds())
	result, err := resolver.Resolve(context.Background(), ResolveRequest{
		NodeID: "topic-overview", ParamsHash: "topic-hash", Kind: NodeKindLLMDigest,
		HeadSHA: head, WatchPaths: []string{"docs/**"}, MaxBytes: 64, Compact: compact,
	})
	if err != nil || result.Mode != ResolveMiss || !result.CompactionQueued {
		t.Fatalf("Resolve = %+v, %v; want miss with queued compaction", result, err)
	}
	resolver.Wait()
	got, found, err := store.Get("topic-overview", "topic-hash")
	if err != nil || !found || got.BaseSHA != head || got.Body != "generated topic digest" {
		t.Fatalf("stored digest = %+v found=%v err=%v", got, found, err)
	}
	if strings.Join(got.WatchPaths, ",") != "docs/**" {
		t.Fatalf("stored watch paths = %v", got.WatchPaths)
	}
	if metrics := resolver.Metrics(); metrics.CompactionsSucceeded != 1 || metrics.CompactionsFailed != 0 {
		t.Fatalf("success metrics = %+v", metrics)
	}
}

func TestTopicOverviewCompactionAsyncLeaseFailurePreservesSnapshot(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	writeRepoFile(t, repoRoot, "docs/topic.md", "initial\n")
	base := commitRepo(t, repoRoot, "init")
	if _, err := store.Put(Snapshot{NodeID: "topic-overview", ParamsHash: "p", BaseSHA: base, WatchPaths: []string{"docs/**"}, Body: "previous digest"}); err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, repoRoot, "docs/topic.md", "one\ntwo\nthree\n")
	head := commitRepo(t, repoRoot, "large edit")
	started, release := make(chan struct{}), make(chan struct{})
	scout := &fakeTopicScout{started: started, release: release, err: errors.New("scout failed")}
	compact := NewTopicOverviewCompactor(TopicOverviewSpec{NodeID: "topic-overview", ParamsHash: "p", WatchPaths: []string{"docs/**"}, MaxBytes: 64}, nil, scout)
	resolver := NewResolver(store, DeltaThresholds{MaxLines: 1, MaxCommits: 25})
	first, err := resolver.Resolve(context.Background(), ResolveRequest{NodeID: "topic-overview", ParamsHash: "p", Kind: NodeKindLLMDigest, HeadSHA: head, WatchPaths: []string{"docs/**"}, MaxBytes: 64, Compact: compact})
	if err != nil || !first.CompactionQueued {
		t.Fatalf("Resolve = %+v, %v; want async queued compaction", first, err)
	}
	<-started
	second, err := resolver.Resolve(context.Background(), ResolveRequest{NodeID: "topic-overview", ParamsHash: "p", Kind: NodeKindLLMDigest, HeadSHA: head, WatchPaths: []string{"docs/**"}, MaxBytes: 64, Compact: compact})
	if err != nil || second.CompactionQueued || !second.CompactionActive {
		t.Fatalf("second Resolve = %+v, %v; want deduplicated active lease", second, err)
	}
	close(release)
	resolver.Wait()
	if scout.calls.Load() != 1 {
		t.Fatalf("scout calls = %d, want 1", scout.calls.Load())
	}
	if metrics := resolver.Metrics(); metrics.CompactionsFailed != 1 || metrics.CompactionsDeduplicated != 1 || metrics.LastWarning == "" {
		t.Fatalf("failure/lease metrics = %+v", metrics)
	}
	got, found, err := store.Get("topic-overview", "p")
	if err != nil || !found || got.Body != "previous digest" {
		t.Fatalf("failed compaction changed previous snapshot: %+v found=%v err=%v", got, found, err)
	}
}

func TestTopicOverviewCompactorRecordsUpstreamDepHashesForStaleness(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	writeRepoFile(t, repoRoot, "docs/topic.md", "topic source\n")
	head := commitRepo(t, repoRoot, "topic source")
	upstream := Snapshot{NodeID: "architecture", BaseSHA: head, Body: "architecture leaf"}
	load := func(_ context.Context, ids []string, _ string) ([]Snapshot, error) {
		return []Snapshot{upstream}, nil
	}
	cfg := TopicOverviewSpec{NodeID: "topic-overview", ParamsHash: "topic-hash", DependsOn: []string{"architecture"}, WatchPaths: []string{"docs/**"}, MaxBytes: 64}
	compact := NewTopicOverviewCompactor(cfg, load, &fakeTopicScout{body: "digest"})
	snap, err := compact(context.Background(), Snapshot{}, GitDelta{HeadSHA: head})
	if err != nil {
		t.Fatalf("compaction: %v", err)
	}
	wantHash := sha256Hex([]byte("architecture leaf"))
	if snap.DepHashes["architecture"] != wantHash {
		t.Fatalf("DepHashes = %v, want architecture=%s", snap.DepHashes, wantHash)
	}
	upstream.ContentSHA256 = wantHash
	opts := StalenessOptions{Upstream: map[string]Snapshot{"architecture": upstream}}
	res, err := store.CheckStaleness(context.Background(), snap, head, opts)
	if err != nil || res.Stale {
		t.Fatalf("unchanged upstream CheckStaleness = %+v, %v; want fresh", res, err)
	}
	changed := Snapshot{NodeID: "architecture", BaseSHA: head, Body: "architecture leaf changed", ContentSHA256: sha256Hex([]byte("architecture leaf changed"))}
	res, err = store.CheckStaleness(context.Background(), snap, head, StalenessOptions{Upstream: map[string]Snapshot{"architecture": changed}})
	if err != nil || !res.Stale || res.Reason != "dep_hash_mismatch" {
		t.Fatalf("changed upstream CheckStaleness = %+v, %v; want dep_hash_mismatch", res, err)
	}
}

func TestTopicOverviewCompactorRejectsBlankHeadSHABeforeLoadingOrScouting(t *testing.T) {
	var loaded int
	load := func(_ context.Context, ids []string, _ string) ([]Snapshot, error) {
		loaded++
		return []Snapshot{{NodeID: ids[0], Body: "leaf"}}, nil
	}
	scout := &fakeTopicScout{body: "digest"}
	cfg := TopicOverviewSpec{NodeID: "topic-overview", Question: "q", DependsOn: []string{"dep"}, MaxBytes: 64}
	compact := NewTopicOverviewCompactor(cfg, load, scout)
	for _, head := range []string{"", "   "} {
		_, err := compact(context.Background(), Snapshot{}, GitDelta{HeadSHA: head})
		if err == nil || !strings.Contains(err.Error(), "head_sha") {
			t.Fatalf("blank head %q error = %v, want head_sha refusal", head, err)
		}
	}
	if loaded != 0 || scout.calls.Load() != 0 {
		t.Fatalf("blank head must not load or scout: loaded=%d scout calls=%d", loaded, scout.calls.Load())
	}
}
