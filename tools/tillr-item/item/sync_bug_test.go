package item_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

const canonicalBugRecord = `---
title: "Gate loses a diagnostic on retry"
status: accepted
stage: DECIDED
kind: bug
---

# Gate loses a diagnostic on retry

## Summary

A retry discards the first failing diagnostic.

## Evidence

Run the reproduction from the linked request and compare the retained diagnostic.

## Affected scope

` + "`tools/tillr-drain/drain/`" + `.

## Completion criteria

- **c1:** A retry retains the first failure diagnostic.
- **c2:** The final report cites the successful reproduction command.

## Dependencies

None.
`

const bugRoadmapLine = "- [Gate loses a diagnostic on retry](../bugs/gate-loses-diagnostic.md): retry retention for gate diagnostics.\n"

func hasBugID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func bugIndex() *vantage.VantageIndex {
	idx := docquestions.NewIndex(map[string]string{}, nil)
	return &idx
}

func syncBugInput(docs []item.SyncDocument, at time.Time) item.SyncInput {
	return item.SyncInput{Documents: docs, Roadmaps: []string{"docs/tillr/roadmap.md"}, Index: bugIndex(), At: at}
}

func bugDocs(roadmap string, bug string) []item.SyncDocument {
	return []item.SyncDocument{
		doc("docs/tillr/roadmap.md", roadmap),
		doc("docs/bugs/gate-loses-diagnostic.md", bug),
	}
}

func TestSyncBugRecordCreatesReplaysAndRanksWithRoadmapItems(t *testing.T) {
	s := syncStore(t)
	featureBlock := "## Feature after bug\n<!-- tillr: item id=\"item-feature-followup\" paths=\"tools/\" -->\n- **c1:** The feature is available.\n"
	firstDocs := bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine+"\n"+featureBlock, canonicalBugRecord)
	first := syncWithInput(t, s, syncBugInput(firstDocs, syncAt))
	if !hasBugID(first.Created, "item-bug-gate-loses-diagnostic") {
		t.Fatalf("created %v, missing canonical bug", first.Created)
	}
	if got := count(t, s, `SELECT count(*) FROM item_criteria WHERE item_id='item-bug-gate-loses-diagnostic'`); got != 2 {
		t.Fatalf("criteria count = %d, want 2", got)
	}
	if got := column(t, s, `SELECT title || '|' || state || '|' || seat || '|' || design_doc || '|' || body_ref || '|' || rank || '|' || roadmap_file FROM items WHERE item_id='item-bug-gate-loses-diagnostic'`); got != "Gate loses a diagnostic on retry|in-queue|build|docs/bugs/gate-loses-diagnostic.md|docs/bugs/gate-loses-diagnostic.md|r-00010|docs/tillr/roadmap.md" {
		t.Fatalf("stored bug item = %q", got)
	}
	if got := column(t, s, `SELECT task FROM items WHERE item_id='item-bug-gate-loses-diagnostic'`); !strings.Contains(got, "## Evidence") || !strings.Contains(got, "## Completion criteria") {
		t.Fatalf("stored task did not retain bug body: %q", got)
	}

	writes := count(t, s, `SELECT count(*) FROM events WHERE object_id='item-bug-gate-loses-diagnostic'`)
	replay := syncWithInput(t, s, syncBugInput(firstDocs, syncAt.Add(time.Minute)))
	if !hasBugID(replay.Unchanged, "item-bug-gate-loses-diagnostic") || count(t, s, `SELECT count(*) FROM events WHERE object_id='item-bug-gate-loses-diagnostic'`) != writes {
		t.Fatalf("identical replay wrote: report=%+v events=%d want=%d", replay, count(t, s, `SELECT count(*) FROM events WHERE object_id='item-bug-gate-loses-diagnostic'`), writes)
	}

	reordered := syncWithInput(t, s, syncBugInput(bugDocs("# Roadmap\n\n## Next\n\n"+featureBlock+"\n"+bugRoadmapLine, canonicalBugRecord), syncAt.Add(2*time.Minute)))
	if !hasBugID(reordered.Updated, "item-bug-gate-loses-diagnostic") {
		t.Fatalf("reorder did not update bug: %+v", reordered)
	}
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-bug-gate-loses-diagnostic'`); got != "r-00020" {
		t.Fatalf("bug rank after roadmap move = %q, want r-00020", got)
	}
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-feature-followup'`); got != "r-00010" {
		t.Fatalf("feature rank after bug move = %q, want r-00010", got)
	}
}

func TestSyncBugRecordUpdatesDefinitionAndPreservesExternalLineage(t *testing.T) {
	s := syncStore(t)
	docs := bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine, canonicalBugRecord)
	syncWithInput(t, s, syncBugInput(docs, syncAt))
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_links(link_id,item_id,bridge_name,direction,external_id,external_url,active,created_at,updated_at)
			VALUES('lnk-bug','item-bug-gate-loses-diagnostic','flapboard','inbound','BUG-7','private://BUG-7',1,1,1)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	titleOnly := strings.Replace(canonicalBugRecord, `title: "Gate loses a diagnostic on retry"`, `title: "Gate retains retry diagnostics"`, 1)
	titleOnly = strings.Replace(titleOnly, "# Gate loses a diagnostic on retry", "# Gate retains retry diagnostics", 1)
	report := syncWithInput(t, s, syncBugInput(bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine, titleOnly), syncAt.Add(time.Minute)))
	if !hasBugID(report.Updated, "item-bug-gate-loses-diagnostic") {
		t.Fatalf("title-only definition not updated: %+v", report)
	}
	if got := column(t, s, `SELECT title || '|' || external_id FROM items JOIN external_ticket_links USING(item_id) WHERE item_id='item-bug-gate-loses-diagnostic'`); got != "Gate retains retry diagnostics|BUG-7" {
		t.Fatalf("title update lineage = %q", got)
	}

	criteriaOnly := strings.Replace(titleOnly, "A retry retains the first failure diagnostic.", "A retry retains every failure diagnostic in order.", 1)
	report = syncWithInput(t, s, syncBugInput(bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine, criteriaOnly), syncAt.Add(2*time.Minute)))
	if !hasBugID(report.Updated, "item-bug-gate-loses-diagnostic") {
		t.Fatalf("criteria-only definition not updated: %+v", report)
	}
	if got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-bug-gate-loses-diagnostic' AND criterion_id='c1'`); got != "A retry retains every failure diagnostic in order." {
		t.Fatalf("updated criterion = %q", got)
	}
	if got := count(t, s, `SELECT count(*) FROM external_ticket_links WHERE item_id='item-bug-gate-loses-diagnostic' AND external_id='BUG-7'`); got != 1 {
		t.Fatalf("lineage count after definition updates = %d", got)
	}
}

func TestSyncBugRecordRejectsInvalidFieldsAndTrackerMetadata(t *testing.T) {
	cases := []struct {
		name, rule string
		mutate     func(string) string
	}{
		{"missing heading", "missing-bug-section", func(v string) string {
			return strings.Replace(v, "## Evidence\n\nRun the reproduction from the linked request and compare the retained diagnostic.\n\n", "", 1)
		}},
		{"external URL", "bug-record-external-url", func(v string) string { return strings.Replace(v, "linked request", "https://tickets.example/7", 1) }},
		{"bridge name", "bug-record-tracker-metadata", func(v string) string { return strings.Replace(v, "linked request", "Flapboard request", 1) }},
		{"scraper metadata", "bug-record-tracker-metadata", func(v string) string { return strings.Replace(v, "linked request", "scraper request cursor", 1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			report := syncWithInput(t, s, syncBugInput(bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine, tc.mutate(canonicalBugRecord)), syncAt))
			found := false
			for _, finding := range report.Findings {
				if finding.Rule == tc.rule {
					found = true
				}
			}
			if !found {
				t.Fatalf("findings %+v do not contain %q", report.Findings, tc.rule)
			}
			if got := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-bug-gate-loses-diagnostic'`); got != 0 {
				t.Fatalf("invalid bug created %d item(s)", got)
			}
		})
	}
}

func TestSyncBugRecordRetiresWhenRoadmapLinkOrRecordDisappears(t *testing.T) {
	for _, tc := range []struct {
		name string
		docs []item.SyncDocument
	}{
		{"roadmap link removed", bugDocs("# Roadmap\n\n## Next\n\nNo active bugs.\n", canonicalBugRecord)},
		{"record retired", []item.SyncDocument{doc("docs/tillr/roadmap.md", "# Roadmap\n\n## Next\n\nNo active bugs.\n")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			syncWithInput(t, s, syncBugInput(bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine, canonicalBugRecord), syncAt))
			report := syncWithInput(t, s, item.SyncInput{Documents: tc.docs, Index: bugIndex(), At: syncAt.Add(time.Minute)})
			if !hasBugID(report.Updated, "item-bug-gate-loses-diagnostic") {
				t.Fatalf("retirement did not update item: %+v", report)
			}
			if got := column(t, s, `SELECT state || '|' || resolves_via FROM items WHERE item_id='item-bug-gate-loses-diagnostic'`); got != "resolved-elsewhere|doc:docs/bugs/gate-loses-diagnostic.md" {
				t.Fatalf("retired item = %q", got)
			}
		})
	}
}

func TestSyncBugRecordFrontmatterIsStrict(t *testing.T) {
	for _, field := range []string{"kind: bug", "status: accepted", "stage: DECIDED"} {
		t.Run(strings.Split(field, ":")[0], func(t *testing.T) {
			s := syncStore(t)
			bad := strings.Replace(canonicalBugRecord, field, fmt.Sprintf("%s: wrong", strings.Split(field, ":")[0]), 1)
			report := syncWithInput(t, s, syncBugInput(bugDocs("# Roadmap\n\n## Next\n\n"+bugRoadmapLine, bad), syncAt))
			if len(report.Findings) == 0 || report.Findings[0].Rule != "invalid-bug-frontmatter" {
				t.Fatalf("wrong frontmatter was not refused: %+v", report.Findings)
			}
		})
	}
}
