package contextdag

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TestDeltaThresholdsSettledRuling pins the OQ-PC4 boundaries: 15 commits and
// 400 lines pass, 16 commits and 401 lines trigger, age over 24h triggers, and
// changed-file count alone never triggers compaction.
func TestDeltaThresholdsSettledRuling(t *testing.T) {
	th := DefaultDeltaThresholds()
	cases := []struct {
		name       string
		stats      DeltaStats
		age        time.Duration
		wantExceed bool
	}{
		{"15_commits_passes", DeltaStats{Commits: 15, Lines: 1}, time.Hour, false},
		{"16_commits_triggers", DeltaStats{Commits: 16, Lines: 1}, time.Hour, true},
		{"400_lines_passes", DeltaStats{Commits: 1, Lines: 400}, time.Hour, false},
		{"401_lines_triggers", DeltaStats{Commits: 1, Lines: 401}, time.Hour, true},
		{"24h_age_passes", DeltaStats{Commits: 1, Lines: 1}, 24 * time.Hour, false},
		{"over_24h_age_triggers", DeltaStats{Commits: 1, Lines: 1}, 24*time.Hour + time.Nanosecond, true},
		{"many_files_do_not_trigger", DeltaStats{Commits: 1, Lines: 1, Files: 5000}, time.Hour, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := th.Exceeds(tc.stats, tc.age, true)
			if got != tc.wantExceed {
				t.Fatalf("Exceeds = %v (%s), want %v", got, reason, tc.wantExceed)
			}
		})
	}
}

func TestDeltaThresholdsBoundaries(t *testing.T) {
	th := DefaultDeltaThresholds()

	if exceeds, reason := th.Exceeds(DeltaStats{Files: 1000, Lines: 400, Commits: 15}, 24*time.Hour, true); exceeds {
		t.Fatalf("at exact pass-through boundary: got exceeds=true (%s), want false", reason)
	}

	cases := []struct {
		name           string
		stats          DeltaStats
		age            time.Duration
		baseIsAncestor bool
		wantReason     string
	}{
		{
			name:           "lines_exceeded",
			stats:          DeltaStats{Files: 1, Lines: 401, Commits: 1},
			age:            time.Minute,
			baseIsAncestor: true,
			wantReason:     "lines_exceeded",
		},
		{
			name:           "commits_exceeded",
			stats:          DeltaStats{Files: 1, Lines: 10, Commits: 16},
			age:            time.Minute,
			baseIsAncestor: true,
			wantReason:     "commits_exceeded",
		},
		{
			name:           "age_exceeded",
			stats:          DeltaStats{Files: 1, Lines: 10, Commits: 1},
			age:            25 * time.Hour,
			baseIsAncestor: true,
			wantReason:     "age_exceeded",
		},
		{
			name:           "age_at_boundary_passes",
			stats:          DeltaStats{Files: 1, Lines: 10, Commits: 1},
			age:            24 * time.Hour,
			baseIsAncestor: true,
			wantReason:     "",
		},
		{
			name:           "history_rewrite",
			stats:          DeltaStats{},
			age:            time.Minute,
			baseIsAncestor: false,
			wantReason:     "history_rewrite",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exceeds, reason := th.Exceeds(tc.stats, tc.age, tc.baseIsAncestor)
			if tc.wantReason == "" {
				if exceeds {
					t.Fatalf("Exceeds = (true, %q), want (false, \"\")", reason)
				}
				return
			}
			if !exceeds || reason != tc.wantReason {
				t.Fatalf("Exceeds = (%v, %q), want (true, %q)", exceeds, reason, tc.wantReason)
			}
		})
	}
}

func TestDeltaPassThroughAndWatchPathFiltering(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	writeRepoFile(t, repoRoot, "tools/gate/gate.go", "package gate\n")
	writeRepoFile(t, repoRoot, "docs/other.md", "hello\n")
	c1 := commitRepo(t, repoRoot, "initial")

	seed, err := store.Put(Snapshot{
		NodeID:     "topic:gate",
		BaseSHA:    c1,
		WatchPaths: []string{"tools/gate/**"},
		Body:       "gate digest v1",
	})
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Unrelated commit must resolve as fresh with zero delta.
	writeRepoFile(t, repoRoot, "docs/other.md", "hello\nworld\n")
	c2 := commitRepo(t, repoRoot, "unrelated docs change")

	resolver := NewResolver(store, DefaultDeltaThresholds())
	res, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "topic:gate",
		Kind:    NodeKindLLMDigest,
		HeadSHA: c2,
		Compact: func(context.Context, Snapshot, GitDelta) (Snapshot, error) {
			t.Fatal("unexpected compaction on unrelated commit")
			return Snapshot{}, nil
		},
	})
	if err != nil {
		t.Fatalf("Resolve(c2) failed: %v", err)
	}
	if res.Mode != ResolveFresh {
		t.Fatalf("Resolve(c2) mode = %s, want %s", res.Mode, ResolveFresh)
	}

	// Small watched change (1 file, 2 lines, 1 commit) -> pass-through with zero rebuild wait.
	writeRepoFile(t, repoRoot, "tools/gate/gate.go", "package gate\n// line 2\n// line 3\n")
	c3 := commitRepo(t, repoRoot, "small gate update")

	var compactCalled atomic.Bool
	res, err = resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "topic:gate",
		Kind:    NodeKindLLMDigest,
		HeadSHA: c3,
		Compact: func(context.Context, Snapshot, GitDelta) (Snapshot, error) {
			compactCalled.Store(true)
			return Snapshot{}, nil
		},
	})
	if err != nil {
		t.Fatalf("Resolve(c3) failed: %v", err)
	}
	if res.Mode != ResolvePassThrough {
		t.Fatalf("Resolve(c3) mode = %s, want %s", res.Mode, ResolvePassThrough)
	}
	if compactCalled.Load() {
		t.Fatalf("compaction must not trigger within pass-through thresholds")
	}
	if res.Snapshot.Body != seed.Body || res.Snapshot.BaseSHA != c1 {
		t.Fatalf("expected cached snapshot at %s, got %+v", c1, res.Snapshot)
	}
	if res.Delta.Stats.Commits != 1 || res.Delta.Stats.Files != 1 || res.Delta.Stats.Lines != 2 {
		t.Fatalf("Delta.Stats = %+v, want commits=1 files=1 lines=2", res.Delta.Stats)
	}
	if !strings.Contains(res.Delta.Summary, "small gate update") {
		t.Fatalf("expected delta summary to include commit subject, got %q", res.Delta.Summary)
	}
}

func TestResolveStalenessStoreEvents(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	cache := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "init\n")
	headSHA := commitRepo(t, repoRoot, "initial")
	dbPath := filepath.Join(repoRoot, ".tillr", "state.db")
	db, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, kind := range []string{"run.contextdag-resolver", "item.contextdag-resolver"} {
		if err := event.Register(kind, "contextdag"); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent := func(kind string) int64 {
		t.Helper()
		var seq int64
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			seq, err = tx.Append(event.Event{Kind: kind, ObjectType: "item", Payload: []byte(`{}`), At: time.Now().UTC()})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}

	baseSeq := appendEvent("run.contextdag-resolver")
	if _, err := cache.Put(Snapshot{
		NodeID:       LeafOpenDefects,
		BaseSHA:      headSHA,
		BaseEventSeq: baseSeq,
		WatchPaths:   []string{},
		Body:         "open defects v1",
	}); err != nil {
		t.Fatal(err)
	}

	resolver := NewResolver(cache, DefaultDeltaThresholds())
	request := ResolveRequest{
		NodeID:  LeafOpenDefects,
		Kind:    NodeKindDeterministic,
		HeadSHA: headSHA,
		StalenessOptions: StalenessOptions{
			StorePath: dbPath,
		},
		DeterministicBuild: func(context.Context) (Snapshot, error) {
			return Snapshot{
				NodeID:       LeafOpenDefects,
				BaseSHA:      headSHA,
				BaseEventSeq: baseSeq + 1,
				WatchPaths:   []string{},
				Body:         "open defects v2",
			}, nil
		},
	}

	appendEvent("run.contextdag-resolver")
	fresh, err := resolver.Resolve(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Mode != ResolveFresh {
		t.Fatalf("irrelevant event mode = %s, want %s", fresh.Mode, ResolveFresh)
	}

	relevantSeq := appendEvent("item.contextdag-resolver")
	request.DeterministicBuild = func(context.Context) (Snapshot, error) {
		return Snapshot{
			NodeID:       LeafOpenDefects,
			BaseSHA:      headSHA,
			BaseEventSeq: relevantSeq,
			WatchPaths:   []string{},
			Body:         "open defects v2",
		}, nil
	}
	stale, err := resolver.Resolve(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if stale.Mode != ResolveDeterministicSync || stale.TriggerReason != "store_event" {
		t.Fatalf("relevant event result = %+v, want deterministic refresh for store_event", stale)
	}
}

func TestDeltaDeterministicSyncRefresh(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	writeRepoFile(t, repoRoot, "pkg/a.go", "package pkg\n")
	c1 := commitRepo(t, repoRoot, "init")

	if _, err := store.Put(Snapshot{
		NodeID:     "repo:tree-and-packages",
		BaseSHA:    c1,
		WatchPaths: []string{"pkg/**"},
		Body:       "tree v1",
	}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Exceeds MaxLines=2 (3 changed lines) -> deterministic leaf refreshes synchronously.
	for i := 0; i < 3; i++ {
		writeRepoFile(t, repoRoot, fmt.Sprintf("pkg/f%d.go", i), "package pkg\n")
	}
	c2 := commitRepo(t, repoRoot, "add 3 files")

	resolver := NewResolver(store, DeltaThresholds{MaxLines: 2, MaxCommits: 25})
	res, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "repo:tree-and-packages",
		Kind:    NodeKindDeterministic,
		HeadSHA: c2,
		DeterministicBuild: func(context.Context) (Snapshot, error) {
			return Snapshot{
				NodeID:     "repo:tree-and-packages",
				BaseSHA:    c2,
				WatchPaths: []string{"pkg/**"},
				Body:       "tree v2",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.Mode != ResolveDeterministicSync {
		t.Fatalf("Mode = %s, want %s", res.Mode, ResolveDeterministicSync)
	}
	if res.TriggerReason != "lines_exceeded" {
		t.Fatalf("TriggerReason = %q, want lines_exceeded", res.TriggerReason)
	}
	if res.Snapshot.Body != "tree v2" || res.Snapshot.BaseSHA != c2 {
		t.Fatalf("expected refreshed snapshot, got %+v", res.Snapshot)
	}

	// If deterministic build fails, caller still gets cached snapshot + delta + warning.
	writeRepoFile(t, repoRoot, "pkg/f3.go", "package pkg\n")
	writeRepoFile(t, repoRoot, "pkg/f4.go", "package pkg\n")
	writeRepoFile(t, repoRoot, "pkg/f5.go", "package pkg\n")
	c3 := commitRepo(t, repoRoot, "add 3 more files")

	resFail, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "repo:tree-and-packages",
		Kind:    NodeKindDeterministic,
		HeadSHA: c3,
		DeterministicBuild: func(context.Context) (Snapshot, error) {
			return Snapshot{}, errors.New("boom")
		},
	})
	if err != nil {
		t.Fatalf("Resolve on failed deterministic build returned error: %v", err)
	}
	if resFail.Mode != ResolvePassThrough || resFail.Warning == "" || resFail.Snapshot.Body != "tree v2" {
		t.Fatalf("expected fallback pass-through with warning, got %+v", resFail)
	}
}

func TestDeltaAsyncCompactionNonBlockingAndSingleWriter(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	writeRepoFile(t, repoRoot, "docs/design/a.md", "v1\n")
	c1 := commitRepo(t, repoRoot, "init")

	if _, err := store.Put(Snapshot{
		NodeID:     "topic:design",
		BaseSHA:    c1,
		WatchPaths: []string{"docs/design/**"},
		Body:       "digest v1",
	}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Exceeds MaxLines=5 in one commit.
	var big strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&big, "line %d\n", i)
	}
	writeRepoFile(t, repoRoot, "docs/design/a.md", big.String())
	c2 := commitRepo(t, repoRoot, "large design edit")

	resolver := NewResolver(store, DeltaThresholds{MaxLines: 5, MaxCommits: 25})

	started := make(chan struct{})
	release := make(chan struct{})
	var compactCalls atomic.Int32

	compactFn := func(ctx context.Context, prev Snapshot, delta GitDelta) (Snapshot, error) {
		if compactCalls.Add(1) == 1 {
			close(started)
			<-release
		}
		return Snapshot{
			NodeID:     prev.NodeID,
			BaseSHA:    delta.HeadSHA,
			WatchPaths: prev.WatchPaths,
			Body:       "digest v2 compacted",
		}, nil
	}

	// First caller must return immediately without waiting for release (which is closed only below).
	res1, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "topic:design",
		Kind:    NodeKindLLMDigest,
		HeadSHA: c2,
		Compact: compactFn,
	})
	if err != nil {
		t.Fatalf("first Resolve failed: %v", err)
	}
	if res1.Mode != ResolveAsyncCompacting || !res1.CompactionQueued || !res1.CompactionActive {
		t.Fatalf("unexpected first ResolveResult: %+v", res1)
	}
	if res1.TriggerReason != "lines_exceeded" {
		t.Fatalf("TriggerReason = %q, want lines_exceeded", res1.TriggerReason)
	}
	if res1.Snapshot.Body != "digest v1" {
		t.Fatalf("expected cached body while compacting, got %q", res1.Snapshot.Body)
	}

	<-started

	// Second concurrent caller must deduplicate against the single-writer lease.
	res2, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "topic:design",
		Kind:    NodeKindLLMDigest,
		HeadSHA: c2,
		Compact: compactFn,
	})
	if err != nil {
		t.Fatalf("second Resolve failed: %v", err)
	}
	if res2.CompactionQueued || !res2.CompactionActive {
		t.Fatalf("expected deduplicated active compaction, got %+v", res2)
	}

	close(release)
	resolver.Wait()

	if calls := compactCalls.Load(); calls != 1 {
		t.Fatalf("compactCalls = %d, want 1 (single-writer lease)", calls)
	}

	m := resolver.Metrics()
	if m.CompactionsQueued != 1 || m.CompactionsDeduplicated != 1 || m.CompactionsSucceeded != 1 {
		t.Fatalf("unexpected metrics: %+v", m)
	}

	// Subsequent resolve at c2 now sees the compacted fresh snapshot.
	res3, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "topic:design",
		Kind:    NodeKindLLMDigest,
		HeadSHA: c2,
	})
	if err != nil {
		t.Fatalf("third Resolve failed: %v", err)
	}
	if res3.Mode != ResolveFresh || res3.Snapshot.Body != "digest v2 compacted" {
		t.Fatalf("expected fresh compacted snapshot, got %+v", res3)
	}
}

func TestDeltaAsyncCompactionFailurePreservesPreviousSnapshot(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	writeRepoFile(t, repoRoot, "tools/x.go", "package x\n")
	c1 := commitRepo(t, repoRoot, "init")

	if _, err := store.Put(Snapshot{
		NodeID:     "topic:x",
		BaseSHA:    c1,
		WatchPaths: []string{"tools/**"},
		Body:       "previous valid digest",
	}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	writeRepoFile(t, repoRoot, "tools/x.go", "package x\n// a\n// b\n// c\n")
	c2 := commitRepo(t, repoRoot, "edit x")

	resolver := NewResolver(store, DeltaThresholds{MaxLines: 1, MaxCommits: 25})
	res, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:   "topic:x",
		Kind:     NodeKindLLMDigest,
		HeadSHA:  c2,
		MaxBytes: 10,
		Compact: func(context.Context, Snapshot, GitDelta) (Snapshot, error) {
			return Snapshot{
				NodeID:  "topic:x",
				BaseSHA: c2,
				Body:    "this body exceeds the 10-byte budget",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.Mode != ResolveAsyncCompacting {
		t.Fatalf("Mode = %s, want %s", res.Mode, ResolveAsyncCompacting)
	}

	resolver.Wait()

	m := resolver.Metrics()
	if m.CompactionsFailed != 1 || m.LastWarning == "" {
		t.Fatalf("expected failed compaction metric + warning, got %+v", m)
	}

	got, found, err := store.Get("topic:x", "")
	if err != nil || !found || got.Body != "previous valid digest" {
		t.Fatalf("expected previous snapshot preserved, got (%+v, %v, %v)", got, found, err)
	}
}

func TestDeltaHistoryRewriteAndStatOnly(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	writeRepoFile(t, repoRoot, "a.txt", "1\n")
	c1 := commitRepo(t, repoRoot, "c1")
	writeRepoFile(t, repoRoot, "a.txt", "2\n")
	c2 := commitRepo(t, repoRoot, "c2")
	writeRepoFile(t, repoRoot, "a.txt", "3\n")
	c3 := commitRepo(t, repoRoot, "c3")

	delta, err := ComputeDelta(ctx, repoRoot, c1, c3, []string{"a.txt"}, DeltaThresholds{StatOnlyAt: 1})
	if err != nil {
		t.Fatalf("ComputeDelta failed: %v", err)
	}
	if !delta.BaseIsAncestor || !delta.StatOnly || delta.Stats.Commits != 2 {
		t.Fatalf("expected StatOnly=true with 2 commits, got %+v", delta)
	}

	// Amend c3 so c2 is no longer an ancestor of amended c3.
	_ = c2
	runGit(t, repoRoot, "reset", "--hard", c1)
	writeRepoFile(t, repoRoot, "a.txt", "rewritten\n")
	cRewritten := commitRepo(t, repoRoot, "rewritten history")

	if _, err := store.Put(Snapshot{
		NodeID:     "topic:rewrite",
		BaseSHA:    c3,
		WatchPaths: []string{"a.txt"},
		Body:       "old",
	}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	resolver := NewResolver(store, DefaultDeltaThresholds())
	res, err := resolver.Resolve(ctx, ResolveRequest{
		NodeID:  "topic:rewrite",
		Kind:    NodeKindLLMDigest,
		HeadSHA: cRewritten,
		Compact: func(ctx context.Context, prev Snapshot, d GitDelta) (Snapshot, error) {
			return Snapshot{NodeID: prev.NodeID, BaseSHA: d.HeadSHA, Body: "rebuilt"}, nil
		},
	})
	if err != nil {
		t.Fatalf("Resolve on rewritten history failed: %v", err)
	}
	if res.Mode != ResolveAsyncCompacting || res.TriggerReason != "history_rewrite" {
		t.Fatalf("expected history_rewrite async compaction, got %+v", res)
	}
	resolver.Wait()
}
