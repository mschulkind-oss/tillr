package item_test

import (
	"context"
	"crypto/sha1" //nolint:gosec // git's blob identity
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

var companionStages = map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}

const companionRoadmap = "# Roadmap\n- [Foo](design/foo.md)\n"

const companionTasks = `## Tasks

### Task t1: Build the independent part

Why paragraph.

- **After:** none
- **Verify:** ` + "`go test ./...`" + `
- **Criteria:**
  - **c1:** The independent part works.

### Task t2: Build the part that needs the ruling

- **After:** t1
- **Seat:** edit
- **Waits on questions:**
  - ` + "`docs/design/foo.md#OQ-F1`" + ` — picks the storage format
- **Claims:** c2=direction
- **Criteria:**
  - **c1:** The dependent part works.
  - **c2:** The owner agrees with the direction.

### Task t3: Build the part that waits on prose

- **Waits on questions:** ` + "`docs/design/foo.md#open-choice` (\"Which format do we use?\")" + ` — needs that choice
- **Criteria:**
  - **c1:** The prose-dependent part works.
`

func companionPlanDoc(stage, tasks string) string {
	return "---\nstatus: accepted\nstage: " + stage + "\nplanning-actions: none\ndepends-on:\n  - foo.md\n---\n# Foo plan\n\n" + tasks
}

const companionDesign = "---\nstage: DESIGN\n---\n# Foo\n\n## Open choice\n\nWhich format do we use?\n"

func companionIndex(stages map[string]string) *vantage.VantageIndex {
	return indexForStages(companionStages, stages)
}

func blobSHA(content string) string {
	h := sha1.New() //nolint:gosec
	fmt.Fprintf(h, "blob %d\x00%s", len(content), content)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestCompanionPlanSyncImportsTasksAndRecordsWaits(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", companionRoadmap),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
	}
	report := syncWithIndex(t, s, idx, syncAt, docs...)
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	for _, id := range []string{"item-design-design-foo", "item-foo-t1", "item-foo-t2", "item-foo-t3"} {
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id=?`, id); n != 1 {
			t.Fatalf("%s missing; created = %v", id, report.Created)
		}
	}
	if got := column(t, s, `SELECT design_doc || '|' || body_ref || '|' || seat || '|' || state FROM items WHERE item_id='item-foo-t1'`); got != "docs/design/foo.md|docs/design/foo-plan.md#task-t1-build-the-independent-part|build|in-queue" {
		t.Fatalf("t1 row = %q", got)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id='item-foo-t2'`); got != "edit" {
		t.Fatalf("t2 seat = %q", got)
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges WHERE item_id='item-foo-t2' AND blocked_by='item-foo-t1'`); n != 1 {
		t.Fatalf("t2 is not blocked by t1")
	}
	// The design item stays: companion pieces do not cover it.
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-foo'`); st != "in-queue" {
		t.Fatalf("design item state = %q", st)
	}

	var waits map[string]item.QuestionWaits
	read := func() {
		t.Helper()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			waits, err = item.ReadQuestionWaits(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if w, ok := waits["item-foo-t1"]; !ok || len(w.Refs) != 0 {
		t.Fatalf("t1 must be registered with no refs, got %+v present=%v", w, ok)
	}
	if w := waits["item-foo-t2"]; len(w.Refs) != 1 || w.Refs[0].Canonical() != "docs/design/foo.md#OQ-F1" || w.Refs[0].Reason != "picks the storage format" {
		t.Fatalf("t2 waits = %+v", w)
	}
	w3 := waits["item-foo-t3"]
	if len(w3.Refs) != 1 || w3.Refs[0].HeadingSlug != "open-choice" || w3.Refs[0].QuotedQuestion != "Which format do we use?" || w3.Refs[0].SectionSHA256 == "" || w3.Refs[0].Reason != "needs that choice" {
		t.Fatalf("t3 waits = %+v", w3)
	}

	// A worker-added wait and an override survive the next sync; plan rows are replaced.
	exec(t, s, `INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, reason, source) VALUES('item-foo-t1','docs/design/foo.md#OQ-F9','docs/design/foo.md','OQ-F9','worker','worker-obstacle')`)
	exec(t, s, `INSERT INTO item_question_overrides(item_id, ref_key, op, reason) VALUES('item-foo-t2','docs/design/foo.md#OQ-F1','drop','operator')`)
	changed := strings.Replace(companionTasks, "picks the storage format", "picks the on-disk format", 1)
	docs[2] = doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", changed))
	syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...)
	read()
	if w := waits["item-foo-t1"]; len(w.Refs) != 1 || w.Refs[0].Canonical() != "docs/design/foo.md#OQ-F9" {
		t.Fatalf("worker wait lost: %+v", w)
	}
	if w := waits["item-foo-t2"]; len(w.Refs) != 0 {
		t.Fatalf("drop override lost: %+v", w)
	}
	if got := column(t, s, `SELECT reason FROM item_question_waits WHERE item_id='item-foo-t2'`); got != "picks the on-disk format" {
		t.Fatalf("plan row not replaced: %q", got)
	}

	// Sharing: the plan declares its tasks, so none is private residue.
	var state item.SyncStoreState
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		state, err = item.ReadSyncStoreState(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, unshared, _, err := item.CheckDocumentSharing(state, "", docs)
	if err != nil {
		t.Fatal(err)
	}
	if len(unshared) != 0 {
		t.Fatalf("unshared_open = %v, want none", unshared)
	}
}

func TestCompanionPlanSyncIgnoresSketchAndBuiltPlans(t *testing.T) {
	for _, stage := range []string{"SKETCH", "BUILT"} {
		t.Run(stage, func(t *testing.T) {
			s := syncStore(t)
			idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": stage})
			report := syncWithIndex(t, s, idx, syncAt,
				doc("docs/roadmap.md", companionRoadmap),
				doc("docs/design/foo.md", companionDesign),
				doc("docs/design/foo-plan.md", companionPlanDoc(stage, companionTasks)))
			if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-foo-%'`); n != 0 {
				t.Fatalf("%s plan imported %d tasks", stage, n)
			}
			if len(report.Findings) != 0 {
				t.Fatalf("findings: %+v", report.Findings)
			}
		})
	}
}

func TestCompanionPlanSyncRefusesInvalidPlans(t *testing.T) {
	cases := map[string]struct{ rule, plan string }{
		"question directive":  {"plan-has-question", companionPlanDoc("DECIDED", companionTasks) + "\n<!-- vantage: question id=OQ-X1 -->\n"},
		"unknown seat":        {"plan-task-invalid", companionPlanDoc("DECIDED", strings.Replace(companionTasks, "**Seat:** edit", "**Seat:** Bad_Seat", 1))},
		"cycle":               {"plan-task-invalid", companionPlanDoc("DECIDED", strings.Replace(companionTasks, "- **After:** none", "- **After:** t2", 1))},
		"no criteria":         {"plan-task-invalid", companionPlanDoc("DECIDED", strings.Replace(companionTasks, "  - **c1:** The independent part works.\n", "", 1))},
		"unknown after":       {"plan-task-invalid", companionPlanDoc("DECIDED", strings.Replace(companionTasks, "**After:** t1", "**After:** t9", 1))},
		"bad wait":            {"plan-task-invalid", companionPlanDoc("DECIDED", strings.Replace(companionTasks, "docs/design/foo.md#open-choice", "docs/design/foo.md#no-such-heading", 1))},
		"no planning-actions": {"plan-task-invalid", strings.Replace(companionPlanDoc("DECIDED", companionTasks), "planning-actions: none\n", "", 1)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
			docs := []item.SyncDocument{
				doc("docs/roadmap.md", companionRoadmap),
				doc("docs/design/foo.md", companionDesign),
				doc("docs/design/foo-plan.md", c.plan),
			}
			s := syncStore(t)
			report := syncWithIndex(t, s, idx, syncAt, docs...)
			if c.rule == "plan-task-invalid" {
				if len(report.Findings) != 0 {
					t.Fatalf("plan-task-invalid must be non-fatal warning, got findings %+v", report.Findings)
				}
				found := false
				for _, w := range report.Warnings {
					if w.Rule == c.rule && w.File == "docs/design/foo-plan.md" {
						found = true
					}
				}
				if !found {
					t.Fatalf("want a %s warning, got %+v", c.rule, report.Warnings)
				}
			} else {
				found := false
				for _, f := range report.Findings {
					if f.Rule == c.rule && f.File == "docs/design/foo-plan.md" {
						found = true
					}
				}
				if !found {
					t.Fatalf("want a %s finding, got %+v", c.rule, report.Findings)
				}
			}
			if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-foo-%'`); n != 0 {
				t.Fatalf("invalid plan wrote %d pieces", n)
			}
			// A dry run reports the same findings/warnings and writes nothing.
			dry, err := item.Sync(context.Background(), nil, nil, item.SyncInput{Documents: docs, Index: idx, At: syncAt})
			if err != nil {
				t.Fatal(err)
			}
			if !dry.DryRun || len(dry.Findings) != len(report.Findings) || len(dry.Warnings) != len(report.Warnings) {
				t.Fatalf("dry run findings=%+v warnings=%+v, want findings=%+v warnings=%+v", dry.Findings, dry.Warnings, report.Findings, report.Warnings)
			}
		})
	}
}

func TestCompanionPlanSyncParksAndUnparksWithTheDesign(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	plan := doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks))
	design := doc("docs/design/foo.md", companionDesign)
	parked := []item.SyncDocument{doc("docs/roadmap.md", "# Roadmap\n## Icebox\n- [Foo](design/foo.md)\n"), design, plan}
	syncWithIndex(t, s, idx, syncAt, parked...)
	if got := column(t, s, `SELECT state || '|' || rank || '|' || waiting_on FROM items WHERE item_id='item-foo-t1'`); !strings.HasPrefix(got, "blocked||") || !strings.Contains(got, "icebox") {
		t.Fatalf("parked piece = %q", got)
	}
	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), doc("docs/roadmap.md", companionRoadmap), design, plan)
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t1'`); got != "in-queue" {
		t.Fatalf("unparked piece state = %q", got)
	}
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-foo-t1'`); got == "" {
		t.Fatalf("unparked piece has no rank; report %+v", report)
	}
	found := false
	for _, id := range report.Unparked {
		found = found || id == "item-foo-t1"
	}
	if !found {
		t.Fatalf("unparked = %v", report.Unparked)
	}
	syncWithIndex(t, s, idx, syncAt.Add(2*time.Minute), parked...)
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-foo-t3'`); got != "blocked" {
		t.Fatalf("re-parked piece state = %q", got)
	}
}

func TestSyncRoutesOnlyDesignsAndSkipsReferenceLinks(t *testing.T) {
	stages := map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
	idx := indexForStages(stages, map[string]string{
		"docs/tillr/review.md":     "DESIGN",
		"docs/tillr/staged-ref.md": "DESIGN",
	})

	roadmap := doc("docs/roadmap.md", strings.Join([]string{
		"# Roadmap",
		"- [Bug](bugs/bug-1.md)",
		"- [Packet](packets/p1.md)",
		"- [Packet Index](packets/index.md)",
		"- [Confirmed](confirmed-bugs.md)",
		"- [Ref](reference/page.md)",
		"- [Default Design](design/plain.md)",
		"- [RFC Design](rfcs/plain.md)",
		"- [Staged Design](tillr/review.md)",
		`- [Background](design/bg.md "reference")`,
		`- [Staged Ref](tillr/staged-ref.md 'reference')`,
		"- [Background Routed](design/bg.md)",
		"",
		"## Reference",
		"- [In Reference](design/in-ref.md)",
		"### Reference Subheading",
		"- [In Reference Sub](design/in-ref-sub.md)",
		"",
		"## References",
		"- [In References](design/in-refs.md)",
		"",
		"## What this page does not cover",
		"- [Not Covered Page](design/not-page.md)",
		"",
		"## What this file does not cover",
		"- [Not Covered File](design/not-file.md)",
		"",
		"## Later Spine",
		"- [Resumed](design/resumed.md)",
	}, "\n")+"\n")

	docs := []item.SyncDocument{
		roadmap,
		doc("docs/bugs/bug-1.md", "# Bug 1\n"),
		doc("docs/packets/p1.md", "# Packet 1\n"),
		doc("docs/packets/index.md", "# Packet Index\n"),
		doc("docs/confirmed-bugs.md", "# Confirmed Bugs\n"),
		doc("docs/reference/page.md", "# A reference page\n"),
		doc("docs/design/plain.md", "# A plain design in docs/design\n"),
		doc("docs/rfcs/plain.md", "# A plain RFC in docs/rfcs\n"),
		doc("docs/tillr/review.md", "---\nstage: DESIGN\n---\n# Review\n"),
		doc("docs/design/bg.md", "# Background\n"),
		doc("docs/tillr/staged-ref.md", "---\nstage: DESIGN\n---\n# Staged Ref\n"),
		doc("docs/design/in-ref.md", "# In Reference\n"),
		doc("docs/design/in-ref-sub.md", "# In Reference Sub\n"),
		doc("docs/design/in-refs.md", "# In References\n"),
		doc("docs/design/not-page.md", "# Not Covered Page\n"),
		doc("docs/design/not-file.md", "# Not Covered File\n"),
		doc("docs/design/resumed.md", "# Resumed\n"),
	}

	rootDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rootDir, ".tillr.toml"), []byte("[sync]\ndesign_dirs = [\"docs/design/\", \"docs/rfcs\"]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	s := syncStore(t)
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Root:      rootDir,
			Documents: docs,
			Index:     idx,
			At:        syncAt,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wantRouted := map[string]bool{
		"item-design-design-plain":   true,
		"item-design-rfcs-plain":     true,
		"item-design-tillr-review":   true,
		"item-design-design-bg":      true,
		"item-design-design-resumed": true,
	}
	for id := range wantRouted {
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id=?`, id); n != 1 {
			t.Errorf("expected %s to be routed (count=%d); created=%v", id, n, report.Created)
		}
	}
	if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-design-%'`); n != len(wantRouted) {
		t.Errorf("routed design count = %d, want %d; created=%v", n, len(wantRouted), report.Created)
	}
}

func TestSyncFrontmatterFreeDesignFinishesWhenItsPlanIsBuilt(t *testing.T) {
	design := "# Plain design\n\nNo frontmatter here.\n"
	plan := companionPlanDoc("BUILT", companionTasks)
	idx := companionIndex(map[string]string{"docs/design/foo-plan.md": "BUILT"})
	roadmap := doc("docs/roadmap.md", companionRoadmap)

	// Outstanding first: no plan yet, so the design item exists.
	s := syncStore(t)
	syncWithIndex(t, s, idx, syncAt, roadmap, doc("docs/design/foo.md", design))
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-foo'`); st != "in-queue" {
		t.Fatalf("design item state = %q", st)
	}
	// A BUILT plan finishes it without requiring a Design stamped at blob SHA.
	syncWithIndex(t, s, idx, syncAt.Add(time.Minute), roadmap, doc("docs/design/foo.md", design), doc("docs/design/foo-plan.md", plan))
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-foo'`); st != "resolved-elsewhere" {
		t.Fatalf("design item state = %q, want resolved-elsewhere", st)
	}

	// Editing the design doc (e.g. link rewrite or prose edit) does not reopen item-design-* when the plan is BUILT.
	s2 := syncStore(t)
	syncWithIndex(t, s2, idx, syncAt, roadmap, doc("docs/design/foo.md", design+"changed\n"), doc("docs/design/foo-plan.md", plan))
	var count int
	if err := s2.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id='item-design-design-foo'`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("edited design with BUILT plan created %d item-design-design-foo rows, want 0", count)
	}
}

func TestSyncReportsSkippedOpenRoadmapEntries(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{
		"docs/design/foo.md":      "DECIDED",
		"docs/design/foo-plan.md": "DECIDED",
	})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n\n## Next\n\n- Unlinked build: Fix the consumer drain.\n- [Foo plan](design/foo-plan.md)\n1. [Generate packet](../tools/generate-packet.mjs)\n"),
		doc("docs/design/foo.md", "---\nstage: DECIDED\n---\n# Foo\n"),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", "")),
	}

	report := syncWithIndex(t, s, idx, syncAt, docs...)
	if report.SkippedRoadmapEntriesCount != 3 || len(report.SkippedRoadmapEntries) != 3 {
		t.Fatalf("skipped roadmap entries = %d %+v, want 3", report.SkippedRoadmapEntriesCount, report.SkippedRoadmapEntries)
	}
	if report.SkippedRoadmapEntries[1].Title != "Foo plan" {
		t.Fatalf("linked entry title = %q, want Foo plan", report.SkippedRoadmapEntries[1].Title)
	}
	unsupported := report.SkippedRoadmapEntries[2]
	if unsupported.Title != "Generate packet" || unsupported.Path != "tools/generate-packet.mjs" || unsupported.Reason != "unsupported-target" {
		t.Fatalf("unsupported target entry = %+v", unsupported)
	}
	dry, err := item.Sync(context.Background(), nil, nil, item.SyncInput{Documents: docs, Index: idx, At: syncAt})
	if err != nil {
		t.Fatal(err)
	}
	if !dry.DryRun || dry.SkippedRoadmapEntriesCount != 3 || len(dry.SkippedRoadmapEntries) != 3 || dry.SkippedRoadmapEntries[2] != unsupported {
		t.Fatalf("dry run skipped roadmap entries = %+v", dry.SkippedRoadmapEntries)
	}
	assertPersisted := func() {
		t.Helper()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			entries, err := item.ReadSyncSkippedRoadmapEntries(r)
			if err != nil {
				return err
			}
			if len(entries) != 3 {
				t.Fatalf("persisted skipped roadmap entries = %+v", entries)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertPersisted()
	exec(t, s, `DELETE FROM item_sync_skipped_roadmap_entries`)
	syncWithInput(t, s, item.SyncInput{Partial: true, Roadmaps: []string{"docs/roadmap.md"}, Documents: docs, Index: idx, At: syncAt.Add(time.Minute)})
	assertPersisted()
	got := item.SyncText(report, syncAt)
	for _, want := range []string{
		"skipped_roadmap_entries: 3",
		"skipped-roadmap-entry: docs/roadmap.md:5 (Next): Unlinked build: Fix the consumer drain.",
		"planning-actions-none: docs/roadmap.md:6 (Next): docs/design/foo-plan.md",
		"unsupported-target: docs/roadmap.md:7 (Next): tools/generate-packet.mjs",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("SyncText missing %q:\n%s", want, got)
		}
	}
}

func TestSyncSkippedRoadmapEntriesIgnoresTillrItemBlocks(t *testing.T) {
	s := syncStore(t)
	stages := map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
	idx := indexForStages(stages, nil)
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n\n## Active\n\n### My Item\n<!-- tillr: item id=\"item-my-item\" seat=\"build\" -->\n- **c1:** First criterion.\n- **c2:** Second criterion.\n<!-- /tillr: item -->\n\n- Unlinked note\n"),
	}
	report := syncWithInput(t, s, item.SyncInput{Partial: true, Roadmaps: []string{"docs/roadmap.md"}, Documents: docs, Index: idx, At: syncAt})
	if len(report.SkippedRoadmapEntries) != 1 || report.SkippedRoadmapEntries[0].Title != "Unlinked note" {
		t.Fatalf("SkippedRoadmapEntries = %+v, want only Unlinked note (no c1/c2 from tillr block)", report.SkippedRoadmapEntries)
	}
}

func TestCompanionPlanSyncSkipsWhenRequestItemReferencesPlanBodyRef(t *testing.T) {
	s := syncStore(t)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, body_ref, intake_source, updated_at) VALUES ('item-request-u1', 'Manual u1', 'in-queue', 'build', 'docs/design/foo-plan.md#task-1', 'request', ?)`, syncAt.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stages := map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
	idx := indexForStages(stages, map[string]string{
		"docs/design/foo.md":      "DECIDED",
		"docs/design/foo-plan.md": "DECIDED",
	})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Foo](design/foo.md)\n"),
		doc("docs/design/foo.md", strings.Replace(companionDesign, "stage: DESIGN", "stage: DECIDED", 1)),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
	}
	report := syncWithInput(t, s, item.SyncInput{Documents: docs, Index: idx, At: syncAt})
	for _, id := range report.Created {
		if strings.HasPrefix(id, "item-foo-") {
			t.Fatalf("created duplicate companion task %q alongside open request item; warnings=%+v", id, report.Warnings)
		}
	}
	foundWarn := false
	for _, w := range report.Warnings {
		if w.Rule == "companion-overlap" && strings.Contains(w.Message, "item-request-u1") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected companion-overlap warning naming item-request-u1, got %+v", report.Warnings)
	}
}

func TestSyncRetiresSyncDesignAndSyncPlanItemsWhenSourceDocDeleted(t *testing.T) {
	s := syncStore(t)
	stages := map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
	idx := indexForStages(stages, map[string]string{
		"docs/design/foo.md":      "DECIDED",
		"docs/design/foo-plan.md": "DECIDED",
	})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Foo](design/foo.md)\n"),
		doc("docs/design/foo.md", strings.Replace(companionDesign, "stage: DESIGN", "stage: DECIDED", 1)),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
	}
	syncWithInput(t, s, item.SyncInput{Documents: docs, Index: idx, At: syncAt})

	// Now graduate & delete docs/design/foo.md and docs/design/foo-plan.md on full sync.
	emptyIdx := indexForStages(stages, nil)
	docsAfterDelete := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n"),
	}
	syncWithInput(t, s, item.SyncInput{Documents: docsAfterDelete, Index: emptyIdx, At: syncAt.Add(time.Minute)})

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, id := range []string{"item-foo-t1", "item-foo-t2"} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state); err != nil {
				return err
			}
			if state != "closed" {
				t.Fatalf("%s state after source doc deletion = %q, want closed", id, state)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionPlanSyncReportsRoadmapsAndPlanCounts(t *testing.T) {
	s := syncStore(t)
	stages := map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
	idx := indexForStages(stages, map[string]string{
		"docs/design/foo.md":      "DESIGN",
		"docs/design/foo-plan.md": "DECIDED",
		"docs/design/bar.md":      "DESIGN",
		"docs/design/bar-plan.md": "SKETCH",
	})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Foo](design/foo.md)\n- [Bar](design/bar.md)\n"),
		doc("docs/design/foo.md", companionDesign),
		doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
		doc("docs/design/bar.md", "---\nstage: DESIGN\n---\n# Bar\n"),
		doc("docs/design/bar-plan.md", companionPlanDoc("SKETCH", "")),
	}
	report := syncWithIndex(t, s, idx, syncAt, docs...)
	if len(report.MirroredRoadmaps) != 1 || report.MirroredRoadmaps[0] != "docs/roadmap.md" {
		t.Fatalf("MirroredRoadmaps = %v, want [docs/roadmap.md]", report.MirroredRoadmaps)
	}
	if report.CompanionPlansRead != 1 || report.CompanionPlansSkipped != 1 {
		t.Fatalf("CompanionPlans read=%d skipped=%d, want 1/1", report.CompanionPlansRead, report.CompanionPlansSkipped)
	}
	text := item.SyncText(report, syncAt)
	if !strings.Contains(text, "roadmaps: 1 (docs/roadmap.md)") {
		t.Fatalf("SyncText missing roadmaps line:\n%s", text)
	}
	if !strings.Contains(text, "companion_plans: 1 DECIDED read, 1 SKETCH skipped") {
		t.Fatalf("SyncText missing companion_plans line:\n%s", text)
	}
}

// A landed conflict answer is synced as a partial sync of its own document, with no roadmap.
// A companion plan's task is declared by the plan, so that partial sync must declare it too:
// the drain read "does not declare item" for such an answer and held the item as settle-failed.
func TestPartialSyncWithoutRoadmapDeclaresACompanionPlansTasks(t *testing.T) {
	s := syncStore(t)
	idx := companionIndex(map[string]string{"docs/design/foo.md": "DESIGN", "docs/design/foo-plan.md": "DECIDED"})
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Partial: true,
			Index:   idx,
			At:      syncAt,
			Documents: []item.SyncDocument{
				doc("docs/design/foo-plan.md", companionPlanDoc("DECIDED", companionTasks)),
				doc("docs/design/foo.md", companionDesign),
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("findings: %+v", report.Findings)
	}
	declared := map[string]bool{}
	for _, ids := range [][]string{report.Created, report.Updated, report.Unchanged} {
		for _, id := range ids {
			declared[id] = true
		}
	}
	for _, id := range []string{"item-foo-t1", "item-foo-t2", "item-foo-t3"} {
		if !declared[id] {
			t.Errorf("%s not declared by the partial sync: %+v", id, report)
		}
	}
	if got := item.CompanionParentPath("docs/design/foo-plan.md"); got != "docs/design/foo.md" {
		t.Errorf("CompanionParentPath = %q", got)
	}
}
