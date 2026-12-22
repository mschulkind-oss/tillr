package contextdag

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubScout is a read-only ScoutRunner double that records its calls.
type stubScout struct {
	body  string
	err   error
	calls int
}

func (s *stubScout) RunScout(_ context.Context, _ ScoutRequest) (string, error) {
	s.calls++
	return s.body, s.err
}

func topicParams(topic string) map[string]string {
	return map[string]string{"topic": topic}
}

func TestSeatBundleColdMissQueuesDurableCompaction(t *testing.T) {
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	params := topicParams("ops")
	pn := applyPlanDefaults(DefaultConfig(), PlannedNode{NodeID: "topic-overview", Params: params, ParamsHash: hashParams(params), Kind: NodeKindLLMDigest, Priority: 500, Required: true, Question: topicOverviewQuestion("ops")})

	_ = resolvePlannedBundle(t.Context(), "review", RouteInput{RepoRoot: repo}, DefaultConfig(), []PlannedNode{pn}, head, head, nil)
	reqs, err := NewStore(repo).PendingCompactions()
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].NodeID != "topic-overview" || reqs[0].Question == "" || reqs[0].HeadSHA != head {
		t.Fatalf("pending = %+v, want one topic-overview request at head with question", reqs)
	}
}

func TestCompactionDrainBuildsColdSnapshotWithStubbedScout(t *testing.T) {
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	store := NewStore(repo)
	if _, err := store.EnqueueCompaction(CompactionRequest{NodeID: "topic-overview", Params: topicParams("ops"), ParamsHash: hashParams(topicParams("ops")), HeadSHA: head, Question: topicOverviewQuestion("ops"), MaxBytes: 4096}); err != nil {
		t.Fatal(err)
	}
	scout := &stubScout{body: "digest for ops"}
	report, err := store.DrainCompactions(t.Context(), CompactionDrainOptions{RepoRoot: repo, Scout: scout})
	if err != nil {
		t.Fatal(err)
	}
	if report.Succeeded != 1 || scout.calls != 1 {
		t.Fatalf("report = %+v calls = %d, want one success", report, scout.calls)
	}
	snap, found, err := store.Get("topic-overview", hashParams(topicParams("ops")))
	if err != nil || !found || snap.Body != "digest for ops" {
		t.Fatalf("snapshot = %+v found=%v err=%v, want the scout body", snap, found, err)
	}
	if pending, _ := store.PendingCompactions(); len(pending) != 0 {
		t.Fatalf("pending = %+v, want drained queue", pending)
	}
}

func TestContextCompactQueueDrainsCachedNode(t *testing.T) {
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	store := NewStore(repo)
	params := topicParams("ops")
	if _, err := store.Put(Snapshot{NodeID: "topic-overview", Params: params, ParamsHash: hashParams(params), BaseSHA: head, Body: "old digest"}); err != nil {
		t.Fatal(err)
	}
	result, err := store.QueueCompaction("topic-overview", params, head)
	if err != nil || !result.Queued {
		t.Fatalf("QueueCompaction = %+v, %v; want queued", result, err)
	}
	scout := &stubScout{body: "new digest"}
	if _, err := store.DrainCompactions(t.Context(), CompactionDrainOptions{RepoRoot: repo, Scout: scout}); err != nil {
		t.Fatal(err)
	}
	snap, _, _ := store.Get("topic-overview", hashParams(params))
	if snap.Body != "new digest" {
		t.Fatalf("body = %q, want the drained compaction", snap.Body)
	}
}

func TestCompactionLeaseSerializesWriters(t *testing.T) {
	store := NewStore(t.TempDir())
	release, ok, err := store.acquireCompactionLease("topic-overview", "h")
	if err != nil || !ok {
		t.Fatalf("first lease ok=%v err=%v", ok, err)
	}
	if _, ok, _ := store.acquireCompactionLease("topic-overview", "h"); ok {
		t.Fatal("second writer acquired a held lease")
	}
	release()
	if _, ok, _ := store.acquireCompactionLease("topic-overview", "h"); !ok {
		t.Fatal("lease not reusable after release")
	}
}

func TestCompactionDrainDefersHeldLease(t *testing.T) {
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	store := NewStore(repo)
	if _, err := store.EnqueueCompaction(CompactionRequest{NodeID: "topic-overview", Params: topicParams("ops"), ParamsHash: hashParams(topicParams("ops")), HeadSHA: head, Question: topicOverviewQuestion("ops"), MaxBytes: 4096}); err != nil {
		t.Fatal(err)
	}
	release, _, _ := store.acquireCompactionLease("topic-overview", hashParams(topicParams("ops")))
	scout := &stubScout{body: "digest"}
	report, err := store.DrainCompactions(t.Context(), CompactionDrainOptions{RepoRoot: repo, Scout: scout})
	if err != nil {
		t.Fatal(err)
	}
	if report.Deferred != 1 || scout.calls != 0 {
		t.Fatalf("report = %+v calls = %d, want deferred without scout", report, scout.calls)
	}
	release()
	if pending, _ := store.PendingCompactions(); len(pending) != 1 {
		t.Fatalf("deferred request dropped: %+v", pending)
	}
}

func TestCompactionFailureAndOverBudgetPreservePriorSnapshot(t *testing.T) {
	for name, scout := range map[string]*stubScout{
		"scout error": {err: errors.New("scout timed out")},
		"over budget": {body: strings.Repeat("x", 100)},
	} {
		t.Run(name, func(t *testing.T) {
			repo := initTestGitRepo(t)
			writeRepoFile(t, repo, "README.md", "fixture\n")
			head := commitRepo(t, repo, "fixture")
			store := NewStore(repo)
			params := topicParams("ops")
			hash := hashParams(params)
			if _, err := store.Put(Snapshot{NodeID: "topic-overview", Params: params, ParamsHash: hash, BaseSHA: head, Body: "prior"}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.EnqueueCompaction(CompactionRequest{NodeID: "topic-overview", Params: params, ParamsHash: hash, HeadSHA: head, Question: "q", MaxBytes: 10}); err != nil {
				t.Fatal(err)
			}
			report, err := store.DrainCompactions(t.Context(), CompactionDrainOptions{RepoRoot: repo, Scout: scout})
			if err != nil {
				t.Fatal(err)
			}
			if report.Failed != 1 {
				t.Fatalf("report = %+v, want one failure", report)
			}
			snap, found, _ := store.Get("topic-overview", hash)
			if !found || snap.Body != "prior" {
				t.Fatalf("snapshot = %+v, want prior body preserved", snap)
			}
			metrics, _, _ := store.NodeMetrics("topic-overview", hash)
			if metrics.CompactionFailures != 1 {
				t.Fatalf("metrics = %+v, want one recorded failure", metrics)
			}
		})
	}
}

func TestCompactionRequestsDedupeByNodeAndParams(t *testing.T) {
	store := NewStore(t.TempDir())
	for _, head := range []string{"aaa", "bbb"} {
		if _, err := store.EnqueueCompaction(CompactionRequest{NodeID: "topic-overview", ParamsHash: "h", HeadSHA: head}); err != nil {
			t.Fatal(err)
		}
	}
	reqs, _ := store.PendingCompactions()
	if len(reqs) != 1 || reqs[0].HeadSHA != "bbb" {
		t.Fatalf("pending = %+v, want one request at the newest head", reqs)
	}
	if _, err := os.Stat(filepath.Join(store.CacheDir(), compactionRequestsSubdir)); err != nil {
		t.Fatal(err)
	}
}
