package contextdag

import (
	"strings"
	"testing"
)

func TestContextRunMetricsFromMarkedBundles(t *testing.T) {
	brief := MetricsMarker(Bundle{TotalBytes: 23, DeltaBytes: 10, CacheHits: 1, Rendered: "Delta since abc123 (2 commits, 1 files, 3 lines)"}) +
		MetricsMarker(Bundle{TotalBytes: 7, DeltaBytes: 5, CacheMisses: 1, SkippedNodes: 1, Rendered: "Delta since def456 (4 commits, 2 files, 8 lines)"})
	got := RunMetricsFromBrief(brief)
	if got.BytesInjected != 30 || got.DeltaCommits != 6 || got.DeltaBytes != 15 || got.CacheHits != 1 || got.CacheMisses != 1 || got.SkippedNodes != 1 {
		t.Fatalf("metrics = %+v, want bytes=30 commits=6", got)
	}
	if got := RunMetricsFromBrief("no markers"); got.BytesInjected != 0 || got.DeltaCommits != 0 {
		t.Fatalf("negative control metrics = %+v, want zero", got)
	}
}

func TestContextRecordOutcomeCountsAsyncCompactingAsPassThrough(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.RecordOutcome("topic-overview", "params", ResolveAsyncCompacting, false); err != nil {
		t.Fatal(err)
	}
	metrics, _, err := store.NodeMetrics("topic-overview", "params")
	if err != nil {
		t.Fatal(err)
	}
	if metrics.PassThroughCount != 1 || metrics.HitCount != 0 {
		t.Fatalf("metrics = %+v, want one pass-through", metrics)
	}
}

func TestContextShowMatchesInjectedBundleSection(t *testing.T) {
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	store := NewStore(repo)
	_, err := store.Put(Snapshot{NodeID: LeafBuildContract, BaseSHA: head, Body: "same exact body"})
	if err != nil {
		t.Fatal(err)
	}
	shown, _, err := store.Show(t.Context(), LeafBuildContract, nil, head)
	if err != nil {
		t.Fatal(err)
	}
	bundle := SeatBundle(t.Context(), "review", RouteInput{RepoRoot: repo}, head, head)
	if !strings.Contains(bundle.Rendered, shown) {
		t.Fatalf("show bytes differ from injected section\nshow:\n%s\nbundle:\n%s", shown, bundle.Rendered)
	}
}
