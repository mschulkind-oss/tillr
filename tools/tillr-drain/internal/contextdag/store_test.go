package contextdag

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSnapshotCachePutGet(t *testing.T) {
	repoRoot := t.TempDir()
	store := NewStore(repoRoot)

	// Cache miss on empty store.
	if _, found, err := store.Get("repo:map", ""); err != nil {
		t.Fatalf("Get on empty store returned error: %v", err)
	} else if found {
		t.Fatalf("expected cache miss on empty store")
	}

	want := Snapshot{
		NodeID:       "topic:overview",
		ParamsHash:   "p1",
		BaseSHA:      "abc1234",
		BaseEventSeq: 73,
		WatchPaths:   []string{"tools/statemap/", "docs/reference/statemap.md"},
		DepHashes:    map[string]string{"repo:map": "deadbeef"},
		Body:         "# Statemap Overview\n\nDeterministic state machines.\n",
	}

	written, err := store.Put(want)
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if written.ContentSHA256 == "" {
		t.Fatalf("expected ContentSHA256 to be populated")
	}
	if written.CreatedAt.IsZero() {
		t.Fatalf("expected CreatedAt to be populated")
	}

	// Verify files live under .tillr/context-cache/ and .tillr/state.db is untouched.
	cacheDir := filepath.Join(repoRoot, ".tillr", "context-cache")
	if store.CacheDir() != cacheDir {
		t.Fatalf("CacheDir = %q, want %q", store.CacheDir(), cacheDir)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf("expected .tillr/state.db not to exist, stat err=%v", err)
	}

	got, found, err := store.Get("topic:overview", "p1")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if !found {
		t.Fatalf("expected cache hit")
	}
	if got.NodeID != want.NodeID || got.BaseSHA != want.BaseSHA || got.Body != want.Body {
		t.Fatalf("got snapshot %+v, want %+v", got, want)
	}
	if got.ContentSHA256 != written.ContentSHA256 {
		t.Fatalf("ContentSHA256 = %q, want %q", got.ContentSHA256, written.ContentSHA256)
	}
	if got.BaseEventSeq != want.BaseEventSeq {
		t.Fatalf("BaseEventSeq = %d, want %d", got.BaseEventSeq, want.BaseEventSeq)
	}
	if len(got.WatchPaths) != 2 || got.WatchPaths[0] != want.WatchPaths[0] || got.WatchPaths[1] != want.WatchPaths[1] {
		t.Fatalf("WatchPaths = %v, want %v", got.WatchPaths, want.WatchPaths)
	}

	// Different paramsHash is a separate entry (cache miss).
	if _, found, err := store.Get("topic:overview", "p2"); err != nil {
		t.Fatalf("Get with different paramsHash failed: %v", err)
	} else if found {
		t.Fatalf("expected cache miss for distinct paramsHash")
	}
}

func TestSnapshotAtomicWriteConcurrency(t *testing.T) {
	repoRoot := t.TempDir()
	store := NewStore(repoRoot)

	// Seed initial snapshot so readers always see a valid version.
	if _, err := store.Put(Snapshot{
		NodeID:     "repo:build-contract",
		BaseSHA:    "base0",
		WatchPaths: []string{".justfile"},
		Body:       "seed",
	}); err != nil {
		t.Fatalf("seed Put failed: %v", err)
	}

	const writers = 4
	const readers = 4
	const iters = 25

	var wg sync.WaitGroup
	errCh := make(chan error, writers*iters+readers*iters)

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				body := fmt.Sprintf("writer-%d-iter-%d", id, i)
				if _, err := store.Put(Snapshot{
					NodeID:     "repo:build-contract",
					BaseSHA:    fmt.Sprintf("sha-%d-%d", id, i),
					WatchPaths: []string{".justfile"},
					Body:       body,
				}); err != nil {
					errCh <- fmt.Errorf("writer %d iter %d: %w", id, i, err)
					return
				}
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				snap, found, err := store.Get("repo:build-contract", "")
				if err != nil {
					errCh <- fmt.Errorf("reader %d iter %d: %w", id, i, err)
					return
				}
				if !found {
					errCh <- fmt.Errorf("reader %d iter %d: unexpected cache miss", id, i)
					return
				}
				if snap.Body == "" || snap.ContentSHA256 != sha256Hex([]byte(snap.Body)) {
					errCh <- fmt.Errorf("reader %d iter %d: torn snapshot %+v", id, i, snap)
					return
				}
			}
		}(r)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Verify no leftover temp files remain in nodes/ or objects/.
	for _, sub := range []string{nodesSubdir, objectsSubdir} {
		entries, err := os.ReadDir(filepath.Join(store.CacheDir(), sub))
		if err != nil {
			t.Fatalf("ReadDir %s failed: %v", sub, err)
		}
		for _, e := range entries {
			if len(e.Name()) >= 4 && e.Name()[:4] == ".tmp" {
				t.Fatalf("leftover temp file in %s: %s", sub, e.Name())
			}
		}
	}
}

func TestSnapshotStalenessWatchPaths(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	writeRepoFile(t, repoRoot, "README.md", "init\n")
	writeRepoFile(t, repoRoot, "tools/statemap/spec.go", "package statemap\n")
	writeRepoFile(t, repoRoot, "docs/reference/statemap.md", "# Statemap\n")
	c1 := commitRepo(t, repoRoot, "initial")

	snap, err := store.Put(Snapshot{
		NodeID:     "topic:statemap",
		BaseSHA:    c1,
		WatchPaths: []string{"tools/statemap", "docs/reference/statemap.md"},
		Body:       "statemap digest",
	})
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Same SHA is fresh.
	res, err := store.CheckStaleness(ctx, snap, c1)
	if err != nil || res.Stale {
		t.Fatalf("same SHA: got (%+v, %v), want fresh", res, err)
	}

	// Unrelated file + similar-prefix directory must stay fresh.
	writeRepoFile(t, repoRoot, "unrelated/notes.txt", "hi\n")
	writeRepoFile(t, repoRoot, "tools/statemap-extra/other.go", "package other\n")
	c2 := commitRepo(t, repoRoot, "unrelated and sibling prefix")

	res, err = store.CheckStaleness(ctx, snap, c2)
	if err != nil {
		t.Fatalf("CheckStaleness(c2) failed: %v", err)
	}
	if res.Stale {
		t.Fatalf("expected fresh on unrelated change, got stale: %+v", res)
	}

	// Change inside watched directory prefix -> stale.
	writeRepoFile(t, repoRoot, "tools/statemap/spec.go", "package statemap\n// v2\n")
	c3 := commitRepo(t, repoRoot, "update statemap")

	res, err = store.CheckStaleness(ctx, snap, c3)
	if err != nil {
		t.Fatalf("CheckStaleness(c3) failed: %v", err)
	}
	if !res.Stale {
		t.Fatalf("expected stale when watched directory changed, got %+v", res)
	}
	if len(res.ChangedFiles) != 1 || res.ChangedFiles[0] != "tools/statemap/spec.go" {
		t.Fatalf("ChangedFiles = %v, want [tools/statemap/spec.go]", res.ChangedFiles)
	}

	// Refresh snapshot at c3, then change exact watched file -> stale.
	snap2, err := store.Put(Snapshot{
		NodeID:     "topic:statemap",
		BaseSHA:    c3,
		WatchPaths: []string{"tools/statemap", "docs/reference/statemap.md"},
		Body:       "statemap digest v2",
	})
	if err != nil {
		t.Fatalf("Put v2 failed: %v", err)
	}

	writeRepoFile(t, repoRoot, "docs/reference/statemap.md", "# Statemap v2\n")
	c4 := commitRepo(t, repoRoot, "update statemap doc")

	res, err = store.CheckStaleness(ctx, snap2, c4)
	if err != nil {
		t.Fatalf("CheckStaleness(c4) failed: %v", err)
	}
	if !res.Stale || len(res.ChangedFiles) != 1 || res.ChangedFiles[0] != "docs/reference/statemap.md" {
		t.Fatalf("expected stale on exact watched path, got %+v", res)
	}
}

func TestSnapshotStalenessUpstreamHashes(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	store := NewStore(repoRoot)
	ctx := context.Background()
	baseSnap := Snapshot{NodeID: "topic:overview", BaseSHA: "base", DepHashes: map[string]string{"repo:map": "old"}}

	for _, tc := range []struct {
		name string
		snap Snapshot
		deps map[string]Snapshot
		want bool
	}{
		{name: "changed upstream", snap: baseSnap, deps: map[string]Snapshot{"repo:map": {ContentSHA256: "new"}}, want: true},
		{name: "unchanged upstream", snap: baseSnap, deps: map[string]Snapshot{"repo:map": {ContentSHA256: "old"}}, want: false},
		{name: "missing upstream", snap: baseSnap, deps: map[string]Snapshot{}, want: true},
		{name: "extra direct dependency", snap: baseSnap, deps: map[string]Snapshot{"repo:map": {ContentSHA256: "old"}, "repo:extra": {ContentSHA256: "new"}}, want: true},
		{name: "empty dependency hash", snap: Snapshot{NodeID: "topic:overview", BaseSHA: "base", DepHashes: map[string]string{"repo:map": ""}}, deps: map[string]Snapshot{"repo:map": {ContentSHA256: ""}}, want: true},
		{name: "empty upstream hash", snap: baseSnap, deps: map[string]Snapshot{"repo:map": {}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := store.CheckStaleness(ctx, tc.snap, "base", StalenessOptions{Upstream: tc.deps})
			if err != nil {
				t.Fatal(err)
			}
			if res.Stale != tc.want {
				t.Fatalf("Stale = %v, want %v (%+v)", res.Stale, tc.want, res)
			}
			if tc.want && res.Reason != "dep_hash_mismatch" {
				t.Fatalf("Reason = %q, want dep_hash_mismatch", res.Reason)
			}
		})
	}
}

func TestSnapshotStalenessStoreEvents(t *testing.T) {
	repoRoot := initTestGitRepo(t)
	dbPath := filepath.Join(repoRoot, ".tillr", "state.db")
	db, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, kind := range []string{
		"run.contextdag-baseline",
		"drain.system-cpu",
		"run.start",
		"item.contextdag-test",
		"watch.alert.contextdag-test",
	} {
		if err := event.Register(kind, "contextdag"); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent := func(kind string) int64 {
		t.Helper()
		var seq int64
		err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
			var err error
			seq, err = tx.Append(event.Event{Kind: kind, ObjectType: "item", Payload: []byte(`{}`), At: time.Now().UTC()})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}

	baseSeq := appendEvent("run.contextdag-baseline")
	st := NewStore(repoRoot)
	snap := Snapshot{NodeID: LeafOpenDefects, BaseSHA: "base", BaseEventSeq: baseSeq}
	assertFresh := func(name string, options StalenessOptions) {
		t.Helper()
		res, err := st.CheckStaleness(context.Background(), snap, "base", options)
		if err != nil {
			t.Fatal(err)
		}
		if res.Stale {
			t.Fatalf("%s should be fresh: %+v", name, res)
		}
	}
	assertStale := func(name string, options StalenessOptions) {
		t.Helper()
		res, err := st.CheckStaleness(context.Background(), snap, "base", options)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Stale || res.Reason != "store_event" {
			t.Fatalf("%s should be stale for store_event: %+v", name, res)
		}
	}

	assertFresh("no post-watermark events", StalenessOptions{StorePath: dbPath})
	appendEvent("drain.system-cpu")
	appendEvent("run.start")
	assertFresh("irrelevant post-watermark events", StalenessOptions{StorePath: dbPath})

	appendEvent("item.contextdag-test")
	assertStale("item event", StalenessOptions{StorePath: dbPath})
	appendEvent("watch.alert.contextdag-test")
	assertStale("alert episode event", StalenessOptions{StorePath: dbPath})
	assertFresh("head-event ceiling", StalenessOptions{StorePath: dbPath, HeadEventSeq: baseSeq})
}

func TestStalenessWatchPathMatching(t *testing.T) {
	cases := []struct {
		file    string
		watch   []string
		matches bool
	}{
		{"tools/statemap/a.go", []string{"tools/statemap"}, true},
		{"tools/statemap/sub/b.go", []string{"tools/statemap/"}, true},
		{"tools/statemap/sub/b.go", []string{"tools/statemap/**"}, true},
		{"tools/statemap-extra/a.go", []string{"tools/statemap"}, false},
		{"docs/design/foo-statemap-bar.md", []string{"docs/design/*statemap*.md"}, true},
		{"docs/other/foo-statemap-bar.md", []string{"docs/design/*statemap*.md"}, false},
		{"a/b/c.go", []string{"a/**/*.go"}, true},
		{"a/c.go", []string{"a/**/*.go"}, true},
		{"go.mod", []string{"go.mod"}, true},
		{"tools/go.mod", []string{"go.mod"}, false},
	}

	for _, tc := range cases {
		got := MatchesWatchPaths(tc.file, tc.watch)
		if got != tc.matches {
			t.Errorf("MatchesWatchPaths(%q, %v) = %v, want %v", tc.file, tc.watch, got, tc.matches)
		}
	}
}

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "user.email", "test@example.com")
	return dir
}

func writeRepoFile(t *testing.T, repoRoot, rel, content string) {
	t.Helper()
	full := filepath.Join(repoRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", full, err)
	}
}

func commitRepo(t *testing.T, repoRoot, msg string) string {
	t.Helper()
	runGit(t, repoRoot, "add", "-A")
	runGit(t, repoRoot, "commit", "-m", msg)
	return runGit(t, repoRoot, "rev-parse", "HEAD")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
