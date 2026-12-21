package lanepool

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

const donorItemID = "item-donor-a"

func donorFixtureRepo(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "init", "-q", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Test")
	runGitTest(t, root, "config", "user.email", "test@example.com")
	return root
}

// withDonorStore seeds one item carrying bodyRef and runs fn in a read transaction.
func withDonorStore(t *testing.T, bodyRef string, fn func(r *store.Reader) error) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,body_ref) VALUES(?,'Donor','in-queue',1,?)`, donorItemID, bodyRef)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, fn); err != nil {
		t.Fatal(err)
	}
}

func donorCommit(t *testing.T, root, file, content, msg string) string {
	t.Helper()
	writeTestFile(t, filepath.Join(root, file), content)
	runGitTest(t, root, "add", file)
	runGitTest(t, root, "commit", "-q", "-m", msg)
	return runGitTest(t, root, "rev-parse", "HEAD")
}

// block is a standalone item directive: the parser does not accept it inside a bullet.
func block(id string) string {
	return "<!-- tillr: item id=\"" + id + "\" paths=\"tools/\" -->\n\nDefinition of " + id + ".\n"
}

func TestTreeEntryAtIsStrict(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	base := donorCommit(t, root, "a.md", "x\n", "base")
	ctx := context.Background()

	if _, present, err := treeEntryAt(ctx, root, base, "missing.md"); err != nil || present {
		t.Fatalf("absent path: present=%v err=%v, want absent with nil error", present, err)
	}
	if oid, present, err := treeEntryAt(ctx, root, base, "a.md"); err != nil || !present || oid == "" {
		t.Fatalf("present path: oid=%q present=%v err=%v", oid, present, err)
	}
	if _, _, err := treeEntryAt(ctx, root, base, "*"); err == nil {
		t.Fatal("wildcard path must be an error, not a match")
	}
	if _, _, err := treeEntryAt(ctx, root, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "a.md"); err == nil {
		t.Fatal("unresolvable commit must be an error")
	}
}

func TestDonorNewBodySourceOnTrunkIsTrigger(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	base := donorCommit(t, root, "other.txt", "unrelated\n", "base")
	tip := donorCommit(t, root, "plan.md", block(donorItemID), "trunk adds the body source")
	withDonorStore(t, "plan.md", func(r *store.Reader) error {
		ok, err := DonorPredatesTrunkUpdate(context.Background(), r, root, base, base, tip, donorItemID)
		if err != nil || !ok {
			t.Errorf("new body source declaring the item: got (%v, %v), want (true, nil)", ok, err)
		}
		return nil
	})
}

func TestDonorSiblingOnlyBodySourceIsNotTrigger(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	base := donorCommit(t, root, "other.txt", "x\n", "base")
	tip := donorCommit(t, root, "plan.md", block("item-sibling"), "trunk adds a sibling only")
	withDonorStore(t, "plan.md", func(r *store.Reader) error {
		ok, err := DonorPredatesTrunkUpdate(context.Background(), r, root, base, base, tip, donorItemID)
		if err != nil || ok {
			t.Errorf("sibling-only file: got (%v, %v), want (false, nil)", ok, err)
		}
		return nil
	})
}

func TestDonorUnresolvableBaseIsError(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	tip := donorCommit(t, root, "plan.md", block(donorItemID), "tip")
	const bogus = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	withDonorStore(t, "plan.md", func(r *store.Reader) error {
		ctx := context.Background()
		if ok, err := DonorPredatesTrunkUpdate(ctx, r, root, bogus, bogus, tip, donorItemID); err == nil || ok {
			t.Errorf("unresolvable donor base: got (%v, %v), want error", ok, err)
		}
		if ok, err := DonorPredatesTrunkUpdate(ctx, r, root, bogus, bogus, bogus, donorItemID); err == nil || ok {
			t.Errorf("unresolvable equal inputs: got (%v, %v), want error", ok, err)
		}
		return nil
	})
}

func TestDonorTreeLookupFailureIsError(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	base := donorCommit(t, root, "other.txt", "x\n", "base")
	tip := donorCommit(t, root, "plan.md", block(donorItemID), "tip")
	tree := runGitTest(t, root, "rev-parse", base+"^{tree}")
	if err := os.Remove(filepath.Join(root, ".git", "objects", tree[:2], tree[2:])); err != nil {
		t.Fatalf("removing base tree object: %v", err)
	}
	withDonorStore(t, "plan.md", func(r *store.Reader) error {
		ok, err := DonorPredatesTrunkUpdate(context.Background(), r, root, base, base, tip, donorItemID)
		if err == nil || ok {
			t.Errorf("failed tree lookup: got (%v, %v), want error and false", ok, err)
		}
		if _, _, err := treeEntryAt(context.Background(), root, base, "plan.md"); err == nil {
			t.Error("treeEntryAt over a missing tree must be an error")
		}
		return nil
	})
}

// A design document that is a blob at the donor base but a directory at trunk is not a
// changed blob: the tree entry is not a blob, so the lookup is an error, never a change.
func TestDonorDesignDocBecomingDirectoryIsError(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	base := donorCommit(t, root, "design.md", "blob at base\n", "base")
	runGitTest(t, root, "rm", "-q", "design.md")
	tip := donorCommit(t, root, "design.md/inner.txt", "now a directory\n", "trunk turns it into a directory")
	ctx := context.Background()
	if _, _, err := treeEntryAt(ctx, root, tip, "design.md"); err == nil {
		t.Fatal("treeEntryAt over a directory must be an error, not its tree OID")
	}
	ctxBG := context.Background()
	s, err := store.Open(ctxBG, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctxBG, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,design_doc) VALUES(?,'Donor','in-queue',1,'design.md')`, donorItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctxBG, func(r *store.Reader) error {
		ok, err := DonorPredatesTrunkUpdate(ctxBG, r, root, base, base, tip, donorItemID)
		if err == nil || ok {
			t.Errorf("blob-to-directory design doc: got (%v, %v), want error and false", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
