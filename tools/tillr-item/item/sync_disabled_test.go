package item_test

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func disabledTestRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitIn := func(args ...string) {
		t.Helper()
		cmd := osexec.Command("git", append([]string{"-C", dir, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn("init", "-q", "-b", "main")
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn("add", "-A")
	gitIn("commit", "-q", "-m", "fixture")
	return dir
}

func TestSyncQueuesOneRepairForUncoveredDisabledTestsAtHead(t *testing.T) {
	selA := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestAlpha"
	selB := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestBeta/sub"
	selUncommitted := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestUncommitted"

	repo := disabledTestRepo(t, map[string]string{
		".tillr.toml": "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n",
		"tools/gate/disabled-tests.json": `{
  "version": 1,
  "disabled": [
    {"selector": "` + selA + `", "source": "trunk-proof", "failed_on": "abc1234", "first_line": "alpha_test.go:12: boom"},
    {"selector": "` + selB + `", "source": "hand"}
  ]
}
`,
		"docs/roadmap.md": "### Keep\n<!-- tillr: item id=\"item-keep\" paths=\"docs/\" -->\n- **c1:** stays\n",
	})
	// Uncommitted working-tree edit must not be read by sync (sync reads HEAD).
	if err := os.WriteFile(filepath.Join(repo, "tools/gate/disabled-tests.json"), []byte(`{
  "version": 1,
  "disabled": [
    {"selector": "`+selA+`", "source": "trunk-proof"},
    {"selector": "`+selB+`", "source": "hand"},
    {"selector": "`+selUncommitted+`", "source": "hand"}
  ]
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	docs, err := item.ReadSyncDocuments(repo)
	if err != nil {
		t.Fatal(err)
	}
	in := item.SyncInput{Root: repo, Documents: docs, At: syncAt}

	var dry item.SyncReport
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		dry, err = item.Sync(context.Background(), r, nil, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var repairID string
	for _, id := range dry.Created {
		if item.IsDisabledRepairID(id) {
			repairID = id
		}
	}
	if repairID == "" {
		t.Fatalf("dry-run created = %v, want a %s* item", dry.Created, item.DisabledRepairPrefix)
	}

	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var wroteID string
	for _, id := range report.Created {
		if item.IsDisabledRepairID(id) {
			if wroteID != "" {
				t.Fatalf("expected one repair job per sync, got %v", report.Created)
			}
			wroteID = id
		}
	}
	if wroteID != repairID {
		t.Fatalf("wrote %q, dry-run previewed %q", wroteID, repairID)
	}

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var state, rank, seat, text string
		if err := r.QueryRow(`SELECT i.state, i.rank, i.seat, c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id=? AND c.criterion_id='trunk-green'`, wroteID).Scan(&state, &rank, &seat, &text); err != nil {
			return err
		}
		if state != "in-queue" || rank != "000" || seat != item.SeatBuild {
			t.Fatalf("got state=%q rank=%q seat=%q, want in-queue/000/build", state, rank, seat)
		}
		if !strings.Contains(text, "Disabled test: "+selA+"\n") || !strings.Contains(text, "Disabled test: "+selB) {
			t.Fatalf("criteria text missing selectors:\n%s", text)
		}
		if strings.Contains(text, selUncommitted) {
			t.Fatalf("criteria text must not include uncommitted selector %s:\n%s", selUncommitted, text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Second sync with nothing new uncovered files nothing and reports no unshared residue.
	var second item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		second, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if second.CreatedCount != 0 || second.UnsharedOpen != 0 {
		t.Fatalf("second sync created=%v unshared_open=%d (%v), want 0 and 0", second.Created, second.UnsharedOpen, second.UnsharedOpenIDs)
	}
}

func TestSyncSkipsSelectorsCoveredByOpenItemsAndQueuesAfterClose(t *testing.T) {
	selFixer := "go-test:tools/tillr:github.com/mschulkind-oss/tillr/store:TestCoveredByFixer"
	selNamed := "go-test:tools/tillr:github.com/mschulkind-oss/tillr/store:TestCoveredByRequest/sub"
	selUncovered := "go-test:tools/tillr:github.com/mschulkind-oss/tillr/store:TestUncovered"

	repo := disabledTestRepo(t, map[string]string{
		"tillr-disabled-tests.json": `{
  "version": 1,
  "disabled": [
    {"selector": "` + selFixer + `", "source": "trunk-proof"},
    {"selector": "` + selNamed + `", "source": "hand"},
    {"selector": "` + selUncovered + `", "source": "hand"}
  ]
}
`,
	})

	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES
			('fixer-main-111111111111','fix the broken trunk at 1111111','in-queue','000',1),
			('item-req-1','Fix TestCoveredByRequest','in-queue','a',1),
			('item-old-closed','Fix TestUncovered','in-queue','b',1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-old-closed'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES
			('fixer-main-111111111111','trunk-green','Disabled test: ` + selFixer + `','not-done'),
			('item-req-1','c1','TestCoveredByRequest passes','not-done'),
			('item-old-closed','c1','Disabled test: ` + selUncovered + `','not-done')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	in := item.SyncInput{Root: repo, At: syncAt}
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(report.Created) != 1 || !item.IsDisabledRepairID(report.Created[0]) {
		t.Fatalf("created = %v, want one repair job", report.Created)
	}
	firstID := report.Created[0]
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var text string
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, firstID).Scan(&text); err != nil {
			return err
		}
		if strings.Contains(text, selFixer) || strings.Contains(text, selNamed) {
			t.Fatalf("already-covered selectors should not be queued:\n%s", text)
		}
		if !strings.Contains(text, "Disabled test: "+selUncovered) {
			t.Fatalf("missing uncovered selector:\n%s", text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Closing the job without removing the entry from HEAD makes it uncovered again.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, firstID, "closed without fix", "operator", syncAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var third item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		third, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(third.Created) != 1 || !item.IsDisabledRepairID(third.Created[0]) || third.Created[0] == firstID {
		t.Fatalf("third sync created = %v, want a new repair job distinct from %q", third.Created, firstID)
	}
}

func TestSyncRefusesMalformedDisabledTestsAtHead(t *testing.T) {
	repo := disabledTestRepo(t, map[string]string{
		"tillr-disabled-tests.json": `{"version": 99, "disabled": []}`,
	})
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{Root: repo, At: syncAt})
		return err
	}); err == nil {
		t.Fatal("expected error for malformed disabled-tests list at HEAD")
	}
}

func TestSyncPartialRoadmapDoesNotQueueDisabledRepairs(t *testing.T) {
	repo := disabledTestRepo(t, map[string]string{
		"tillr-disabled-tests.json": `{"version": 1, "disabled": [{"selector": "go-test-tillr", "source": "hand"}]}`,
		"docs/roadmap.md":           "### Keep\n<!-- tillr: item id=\"item-keep\" paths=\"docs/\" -->\n- **c1:** stays\n",
	})
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	docs, selected, err := item.ReadRoadmapDocuments(repo, []string{"docs/roadmap.md"})
	if err != nil {
		t.Fatal(err)
	}
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Root: repo, Documents: docs, Roadmaps: selected, Partial: true, At: syncAt,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range report.Created {
		if item.IsDisabledRepairID(id) {
			t.Fatalf("partial roadmap sync must not queue disabled-test repair %q", id)
		}
	}
}
