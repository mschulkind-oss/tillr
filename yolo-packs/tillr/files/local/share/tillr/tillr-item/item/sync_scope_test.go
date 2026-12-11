package item_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPartialSyncParkingAndSourcePreviewMatchesWrite(t *testing.T) {
	s := fromFixture(t, "", strings.Repeat("a", 62))
	runSync(t, s, "", doc("docs/roadmap.md", "## Icebox\n[Park](park.md)\n"), doc("docs/park.md", fromBlock("item-park", "")))
	exec(t, s, `UPDATE items SET rank='' WHERE item_id='item-source'`)
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/roadmap.md"}, At: syncAt, Documents: []item.SyncDocument{
		doc("docs/roadmap.md", "## Active\n[Source](source.md)\n## Icebox 🧊\n[Park](park.md)\n"),
		doc("docs/source.md", fromBlock("item-source", "")+fromBlock("item-child", "item-source")),
		doc("docs/park.md", fromBlock("item-park", "")),
	}}
	var preview, written item.SyncReport
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		preview, err = item.Sync(context.Background(), r, nil, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		written, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantSkipped := []item.SyncSkippedBlock{{File: "docs/park.md", ItemID: "item-park"}}
	if len(written.Findings) != 0 || !reflect.DeepEqual(preview.Placed, written.Placed) || !reflect.DeepEqual(preview.SkippedBlocks, wantSkipped) || !reflect.DeepEqual(written.SkippedBlocks, wantSkipped) || written.SkippedCount != 1 {
		t.Fatalf("preview %+v, written %+v", preview, written)
	}
	if column(t, s, `SELECT rank FROM items WHERE item_id='item-park'`) != "" {
		t.Fatal("scoped sync keyed a skipped parked item")
	}
	if column(t, s, `SELECT rank FROM items WHERE item_id='item-next'`) != strings.Repeat("a", 62) {
		t.Fatal("placement changed unread rank")
	}
}

func TestPartialSyncParkingSkipsMissingKeysAndPreservesUnreadItems(t *testing.T) {
	s := syncStore(t)
	docs := []item.SyncDocument{doc("docs/roadmap.md", "## Active\n[Work](work.md)\n"), doc("docs/work.md", goodBlock)}
	runSync(t, s, "", docs...)
	exec(t, s, `UPDATE items SET rank='' WHERE item_id='item-build-thing'`)
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-unread','Unread','in-queue','',0)`)
	docs[0] = doc("docs/roadmap.md", "## Icebox 🧊\n[Work](work.md)\n")
	before := count(t, s, `SELECT count(*) FROM events`)
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Partial: true, Documents: docs, Roadmaps: []string{"docs/roadmap.md"}, At: syncAt,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	parkingLists(t, report, "", "")
	wantSkipped := []item.SyncSkippedBlock{{File: "docs/work.md", ItemID: "item-build-thing"}}
	if len(report.Findings) != 0 || report.SkippedCount != 1 || !reflect.DeepEqual(report.SkippedBlocks, wantSkipped) {
		t.Fatalf("scoped skip failed: %+v", report)
	}
	if column(t, s, `SELECT state||'|'||rank FROM items WHERE item_id='item-build-thing'`) != "in-queue|" || count(t, s, `SELECT count(*) FROM events`) != before {
		t.Fatal("scoped sync touched a skipped parked item")
	}
	if column(t, s, `SELECT title||'|'||state||'|'||rank FROM items WHERE item_id='item-unread'`) != "Unread|in-queue|" {
		t.Fatal("scoped sync changed an unread item")
	}
	// A whole sync (Roadmaps empty) still parks Icebox items as not-started.
	whole := runSync(t, s, "", docs...)
	parkingLists(t, whole, "item-build-thing", "")
	if column(t, s, `SELECT state||'|'||rank FROM items WHERE item_id='item-build-thing'`) != "not-started|" {
		t.Fatalf("whole sync parking failed: %+v", whole)
	}
}

func TestPartialSyncPreviewAndWriteUseTheSameRankAllocation(t *testing.T) {
	for _, tc := range []struct {
		name, next  string
		includeHeld bool
	}{{"sparse", "c", false}, {"crowded-all-read", "a0", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := fromFixture(t, "a", tc.next)
			content := fromBlock("item-first", "item-source") + fromBlock("item-second", "item-source")
			if tc.includeHeld {
				content = "[Seed](seed.md)\n" + content
			}
			docs := []item.SyncDocument{doc("docs/roadmap.md", content)}
			if tc.includeHeld {
				docs = append(docs, doc("docs/seed.md", fromBlock("item-source", "")+fromBlock("item-next", "")))
			}
			in := item.SyncInput{Partial: true, Documents: docs, Roadmaps: []string{"docs/roadmap.md"}, At: syncAt}
			var preview, written item.SyncReport
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				var err error
				preview, err = item.Sync(context.Background(), r, nil, in)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				var err error
				written, err = item.Sync(context.Background(), tx.Reader(), tx, in)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(preview.Placed, written.Placed) {
				t.Fatalf("preview %v, written %v", preview.Placed, written.Placed)
			}
			assertFromOrder(t, s, "item-source,item-first,item-second,item-next")
		})
	}
}

func TestReadRoadmapDocumentsOutsideDesignDirs(t *testing.T) {
	t.Run("follows-direct-links-and-companion-plan-outside-design-dirs", func(t *testing.T) {
		repo := disabledTestRepo(t, map[string]string{
			".tillr.toml": "[sync]\nroadmaps = [\"wharf/roadmap.md\"]\n",
			"wharf/roadmap.md": "# Wharf Roadmap\n\n" +
				"## Active\n" +
				"- [Foo design](docs/design/foo.md)\n" +
				"- [Foo plan](docs/design/foo-plan.md)\n" +
				"- [Bar design](docs/design/bar.md)\n",
			"wharf/docs/design/foo.md": "---\ntitle: Foo\nstage: DECIDED\n---\n# Foo\n",
			"wharf/docs/design/foo-plan.md": "---\ntitle: Foo Plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n# Foo Plan\n\n" +
				"## Tasks\n\n" +
				"### Task t1: Build foo\n" +
				"- **ID:** item-wharf-foo-t1\n" +
				"- **Paths:** wharf/\n" +
				"- **Criteria:**\n" +
				"  - **c1:** foo works\n",
			// Bar is linked without linking bar-plan.md directly; companion plan should still be discovered.
			"wharf/docs/design/bar.md": "---\ntitle: Bar\nstage: DECIDED\n---\n# Bar\n",
			"wharf/docs/design/bar-plan.md": "---\ntitle: Bar Plan\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - bar.md\n---\n# Bar Plan\n\n" +
				"## Tasks\n\n" +
				"### Task t1: Build bar\n" +
				"- **ID:** item-wharf-bar-t1\n" +
				"- **Paths:** wharf/\n" +
				"- **Criteria:**\n" +
				"  - **c1:** bar works\n",
			// Unlinked file outside docs/ must NOT be scanned.
			"wharf/docs/design/unlinked.md": "---\ntitle: Unlinked\nstage: DECIDED\n---\n# Unlinked\n",
		})

		docs, selected, err := item.ReadRoadmapDocuments(repo, nil)
		if err != nil {
			t.Fatalf("ReadRoadmapDocuments failed: %v", err)
		}
		if !reflect.DeepEqual(selected, []string{"wharf/roadmap.md"}) {
			t.Fatalf("selected = %v, want [wharf/roadmap.md]", selected)
		}
		gotPaths := make([]string, len(docs))
		for i, d := range docs {
			gotPaths[i] = d.Path
		}
		wantPaths := []string{
			"wharf/docs/design/bar-plan.md",
			"wharf/docs/design/bar.md",
			"wharf/docs/design/foo-plan.md",
			"wharf/docs/design/foo.md",
			"wharf/roadmap.md",
		}
		if !reflect.DeepEqual(gotPaths, wantPaths) {
			t.Fatalf("docs = %v, want %v", gotPaths, wantPaths)
		}

		s := syncStore(t)
		idx := indexForStages(
			map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
			map[string]string{
				"wharf/docs/design/foo.md":      "DECIDED",
				"wharf/docs/design/foo-plan.md": "DECIDED",
				"wharf/docs/design/bar.md":      "DECIDED",
				"wharf/docs/design/bar-plan.md": "DECIDED",
			},
		)
		var report item.SyncReport
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			var err error
			report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
				Root:      repo,
				Documents: docs,
				Roadmaps:  selected,
				Partial:   true,
				Index:     idx,
				At:        syncAt,
			})
			return err
		}); err != nil {
			t.Fatalf("Sync failed: %v", err)
		}
		if len(report.Findings) != 0 {
			t.Fatalf("unexpected findings: %+v", report.Findings)
		}
		if len(report.Warnings) != 0 {
			t.Fatalf("unexpected warnings: %+v", report.Warnings)
		}
		if report.CompanionPlansRead != 2 {
			t.Fatalf("CompanionPlansRead = %d, want 2 (report: %+v)", report.CompanionPlansRead, report)
		}
		gotCreated := map[string]bool{}
		for _, id := range report.Created {
			gotCreated[id] = true
		}
		for _, wantID := range []string{"item-wharf-foo-t1", "item-wharf-bar-t1"} {
			if !gotCreated[wantID] {
				t.Fatalf("created = %v, missing %q", report.Created, wantID)
			}
		}
	})

	t.Run("warns-when-configured-roadmap-link-is-skipped", func(t *testing.T) {
		repo := disabledTestRepo(t, map[string]string{
			".tillr.toml": "[sync]\nroadmaps = [\"wharf/roadmap.md\"]\n",
			"wharf/roadmap.md": "# Wharf Roadmap\n\n" +
				"## Active\n" +
				"- [Untracked](docs/design/untracked.md)\n" +
				"- [Missing](docs/design/missing.md)\n" +
				"- [Escapes](../../outside.md)\n",
		})
		// Create untracked file on disk without git add.
		untrackedPath := filepath.Join(repo, "wharf/docs/design/untracked.md")
		if err := os.MkdirAll(filepath.Dir(untrackedPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(untrackedPath, []byte("# Untracked\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		docs, selected, err := item.ReadRoadmapDocuments(repo, nil)
		if err != nil {
			t.Fatalf("ReadRoadmapDocuments failed: %v", err)
		}
		s := syncStore(t)
		var report item.SyncReport
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			var err error
			report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
				Root:      repo,
				Documents: docs,
				Roadmaps:  selected,
				Partial:   true,
				At:        syncAt,
			})
			return err
		}); err != nil {
			t.Fatalf("Sync failed: %v", err)
		}
		if len(report.Findings) != 0 {
			t.Fatalf("unexpected findings: %+v", report.Findings)
		}
		if len(report.Warnings) != 3 {
			t.Fatalf("warnings = %+v, want 3 roadmap-link-skipped warnings", report.Warnings)
		}
		wantPaths := []string{
			"wharf/docs/design/untracked.md",
			"wharf/docs/design/missing.md",
			"../outside.md",
		}
		for i, wantPath := range wantPaths {
			w := report.Warnings[i]
			if w.Rule != "roadmap-link-skipped" || w.File != "wharf/roadmap.md" || w.Path != wantPath || w.Line == 0 || w.Heading != "Active" {
				t.Fatalf("warning[%d] = %+v, want rule=roadmap-link-skipped file=wharf/roadmap.md heading=Active path=%s", i, w, wantPath)
			}
		}
	})
}
