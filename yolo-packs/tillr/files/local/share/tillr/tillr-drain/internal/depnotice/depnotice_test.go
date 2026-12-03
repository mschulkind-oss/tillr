package depnotice_test

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/depnotice"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func initRepoAndStore(t *testing.T, files map[string]string) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := osexec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")

	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", abs, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	head := runGit("rev-parse", "HEAD")

	storePath := filepath.Join(t.TempDir(), "tillr.db")
	db, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	db.Close()
	return root, storePath, head
}

func commitFiles(t *testing.T, root string, files map[string]string, msg string) string {
	t.Helper()
	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", abs, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", msg}} {
		cmd := osexec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	out, err := osexec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func blobSHA(t *testing.T, root, rev, rel string) string {
	t.Helper()
	out, err := osexec.Command("git", "-C", root, "rev-parse", rev+":"+rel).Output()
	if err != nil {
		t.Fatalf("git rev-parse %s:%s: %v", rev, rel, err)
	}
	return strings.TrimSpace(string(out))
}

func TestTrunkDiffEmitsNoticesOnlyForChangedDependencyDocs(t *testing.T) {
	ctx := context.Background()
	depDocV1 := "---\ntitle: \"Dep\"\nstage: DESIGN\nupdated: 2026-12-01\n---\n# Dep\n\n## 1. Existing\nInitial rule.\n"
	dependentDoc := "---\ntitle: \"Dependent\"\nstage: DESIGN\ndepends-on:\n  - dep.md\n---\n# Dependent\n"
	unrelatedDoc := "---\ntitle: \"Unrelated\"\nstage: DESIGN\n---\n# Unrelated\n"

	root, storePath, sha0 := initRepoAndStore(t, map[string]string{
		"docs/design/dep.md":       depDocV1,
		"docs/design/dependent.md": dependentDoc,
		"docs/design/unrelated.md": unrelatedDoc,
	})

	db, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		_, syncErr := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{
			Root: root,
			Documents: []item.SyncDocument{
				{Path: "docs/design/dep.md", Content: []byte(depDocV1)},
				{Path: "docs/design/dependent.md", Content: []byte(dependentDoc)},
				{Path: "docs/design/unrelated.md", Content: []byte(unrelatedDoc)},
			},
			At: time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC),
		})
		return syncErr
	})
	if err != nil {
		t.Fatalf("item.Sync: %v", err)
	}
	db.Close()

	blobV1 := blobSHA(t, root, sha0, "docs/design/dep.md")

	// 1. Unrelated file changes on trunk -> zero notices, last_seen_blob unchanged.
	sha1 := commitFiles(t, root, map[string]string{
		"docs/design/unrelated.md": unrelatedDoc + "\n## 2. Extra\nChanged unrelated.\n",
	}, "change unrelated")
	n, err := depnotice.HandleTrunkAdvance(ctx, root, storePath, sha0, sha1, time.Date(2026, 12, 3, 1, 5, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("HandleTrunkAdvance(unrelated): %v", err)
	}
	if n != 0 {
		t.Fatalf("unrelated change emitted %d notices, want 0", n)
	}

	// 2. Non-substantive (whitespace + updated stamp) change to dep.md -> advances last_seen_blob, zero notices.
	depDocV2 := "---\ntitle: \"Dep\"\nstage: DESIGN\nupdated: 2026-12-03\n---\n# Dep\n\n## 1. Existing\nInitial rule.   \n\n"
	sha2 := commitFiles(t, root, map[string]string{
		"docs/design/dep.md": depDocV2,
	}, "stamp and whitespace only")
	blobV2 := blobSHA(t, root, sha2, "docs/design/dep.md")
	if blobV2 == blobV1 {
		t.Fatal("expected blob SHA to change on whitespace/stamp edit")
	}

	n, err = depnotice.HandleTrunkAdvance(ctx, root, storePath, sha1, sha2, time.Date(2026, 12, 3, 1, 10, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("HandleTrunkAdvance(non-substantive): %v", err)
	}
	if n != 0 {
		t.Fatalf("non-substantive change emitted %d notices, want 0", n)
	}

	db, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	var deps []item.DocumentDependency
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		deps, err = item.ListDocumentDependencies(r)
		return err
	}); err != nil {
		t.Fatalf("ListDocumentDependencies: %v", err)
	}
	db.Close()
	if len(deps) != 1 || deps[0].LastSeenBlob != blobV2 {
		t.Fatalf("last_seen_blob after non-substantive change = %+v, want %q", deps, blobV2)
	}

	// 3. Substantive change to dep.md -> advances last_seen_blob and inserts one notice with heading & ID.
	depDocV3 := depDocV2 + "\n## 2. New Rule\nAdded `D-DEP1` and `OQ-DEP2`.\n"
	sha3 := commitFiles(t, root, map[string]string{
		"docs/design/dep.md": depDocV3,
	}, "substantive change")
	blobV3 := blobSHA(t, root, sha3, "docs/design/dep.md")

	n, err = depnotice.HandleTrunkAdvance(ctx, root, storePath, sha2, sha3, time.Date(2026, 12, 3, 1, 15, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("HandleTrunkAdvance(substantive): %v", err)
	}
	if n != 1 {
		t.Fatalf("substantive change emitted %d notices, want 1", n)
	}

	// 4. Re-running HandleTrunkAdvance on the same transition or same newBlob deduplicates cleanly.
	nDup, err := depnotice.HandleTrunkAdvance(ctx, root, storePath, sha2, sha3, time.Date(2026, 12, 3, 1, 16, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("HandleTrunkAdvance(duplicate): %v", err)
	}
	if nDup != 0 {
		t.Fatalf("duplicate HandleTrunkAdvance emitted %d notices, want 0", nDup)
	}

	db, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer db.Close()
	var notices []item.DocumentChangeNotice
	var eventCount int
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		deps, err = item.ListDocumentDependencies(r)
		if err != nil {
			return err
		}
		notices, err = item.UnacknowledgedNotices(r, "docs/design/dependent.md")
		if err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, item.DependencyNoticeKind).Scan(&eventCount)
	}); err != nil {
		t.Fatalf("read store: %v", err)
	}
	if len(deps) != 1 || deps[0].LastSeenBlob != blobV3 {
		t.Fatalf("last_seen_blob after substantive change = %+v, want %q", deps, blobV3)
	}
	if len(notices) != 1 {
		t.Fatalf("len(notices) = %d, want 1", len(notices))
	}
	got := notices[0]
	if got.TrunkSHA != sha3 || got.OldBlob != blobV2 || got.NewBlob != blobV3 {
		t.Fatalf("notice metadata = %+v, want trunk=%s old=%s new=%s", got, sha3, blobV2, blobV3)
	}
	for _, want := range []string{"diffstat:", "## 2. New Rule", "D-DEP1", "OQ-DEP2"} {
		if !strings.Contains(got.Summary, want) {
			t.Fatalf("notice summary %q missing %q", got.Summary, want)
		}
	}
	if eventCount != 1 {
		t.Fatalf("item.dependency-notice event count = %d, want 1", eventCount)
	}
}
