package stager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// TestBlockConflictPathsPermitsGoverningDocsAndCompanionPlans pins the conflict-answer
// fence: the item's design document, each design document conflict.json names (for any
// obstacle kind), and each governing document's companion plan are writable.
func TestBlockConflictPathsPermitsGoverningDocsAndCompanionPlans(t *testing.T) {
	t.Parallel()

	recorded := StagedItem{ItemID: "item-g", BodyRef: "briefs/item-g.md", DesignDoc: "docs/design/lineage.md"}
	c := item.Conflict{
		ConflictID: "c-g",
		ItemID:     "item-g",
		BodyRef:    "briefs/item-g.md",
		WaitingOn:  "design",
		Status:     "raised",
		Text:       "OBSTACLE: build\nCRITERIA: c1\nEVIDENCE: docs/design/governing.md names the decision\n",
	}
	got := BlockConflictPaths(recorded, c)
	want := []string{
		"briefs/item-g.md",
		"docs/design/lineage.md",
		"docs/design/governing.md",
		"docs/design/lineage-plan.md",
		"docs/design/governing-plan.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}

// TestBlockConflictPathsPermitsCitedDecisionSources pins that a cited decision's source
// document (its fragment dropped) is a governing document the answer may write, with its
// companion plan, under the nested docs/ prefix it names.
func TestBlockConflictPathsPermitsCitedDecisionSources(t *testing.T) {
	t.Parallel()

	c := item.Conflict{
		ConflictID: "c-cited",
		BodyRef:    "wharf/docs/design/item.md",
		WaitingOn:  "design",
		Status:     "raised",
		Text:       "OBSTACLE: build\nCRITERIA: c1\nEVIDENCE: nothing named\n",
		CitedDecisions: []item.CitedDecision{
			{ID: "D-X1", Authority: "designer", Source: "wharf/docs/reference/cited.md#decision-ledger"},
		},
	}
	got := BlockConflictPaths(StagedItem{}, c)
	want := []string{
		"wharf/docs/design/item.md",
		"wharf/docs/reference/cited.md",
		"wharf/docs/reference/cited-plan.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}

// writeLineageDocs writes each named Markdown document under root with its content.
func writeLineageDocs(t *testing.T, root string, docs map[string]string) {
	t.Helper()
	for doc, content := range docs {
		full := filepath.Join(root, filepath.FromSlash(doc))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("creating %s: %v", doc, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", doc, err)
		}
	}
}

// TestDesignLineageFromFrontmatterDirectTransitiveAndCyclic pins the frontmatter walk: a
// block list, a scalar and an inline list are all read; a #fragment is dropped; a transitive
// edge is followed; a cycle back to a visited document ends; a missing document is skipped.
func TestDesignLineageFromFrontmatterDirectTransitiveAndCyclic(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeLineageDocs(t, root, map[string]string{
		"docs/design/a.md": "---\nstatus: accepted\ndepends-on:\n  - docs/design/b.md\n  - \"docs/design/d.md#sec\"\n---\n# a\n",
		"docs/design/b.md": "---\ndepends-on: docs/design/c.md\n---\n# b\n",
		"docs/design/c.md": "---\ndepends-on: [docs/design/a.md, docs/design/gone.md]\n---\n# c\n",
		"docs/design/d.md": "# d has no frontmatter\n",
	})
	got := designLineage(root, []string{"docs/design/a.md"}, nil)
	want := []string{"docs/design/a.md", "docs/design/b.md", "docs/design/d.md", "docs/design/c.md", "docs/design/gone.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("designLineage = %v, want %v", got, want)
	}
}

// TestDesignLineageResolvesNestedAndRelativeTargets pins that a relative target resolves
// against the visited document's directory under its nested docs/ prefix, and that a target
// reaching outside a docs/ path or absolute is refused.
func TestDesignLineageResolvesNestedAndRelativeTargets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeLineageDocs(t, root, map[string]string{
		"wharf/docs/design/n.md":    "---\ndepends-on:\n  - ../reference/r.md#x\n  - ./m.md\n---\n",
		"wharf/docs/reference/r.md": "---\ndepends-on: [\"../../../escape.md\", /abs/docs/x.md, ../../src/y.md]\n---\n",
	})
	got := designLineage(root, []string{"wharf/docs/design/n.md"}, nil)
	want := []string{"wharf/docs/design/n.md", "wharf/docs/reference/r.md", "wharf/docs/design/m.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("designLineage = %v, want %v", got, want)
	}
}

// TestDesignLineageFromStoreDocumentDependencies pins that the store's projected rows are an
// edge source of their own: a dependency no file on disk holds is still lineage, and it is
// walked onward.
func TestDesignLineageFromStoreDocumentDependencies(t *testing.T) {
	t.Parallel()
	rows := []item.DocumentDependency{
		{DependentDoc: "docs/design/a.md", DependencyDoc: "docs/design/store-only.md"},
		{DependentDoc: "docs/design/store-only.md", DependencyDoc: "docs/design/store-two.md#frag"},
	}
	got := designLineage(t.TempDir(), []string{"docs/design/a.md", ""}, rows)
	want := []string{"docs/design/a.md", "docs/design/store-only.md", "docs/design/store-two.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("designLineage = %v, want %v", got, want)
	}
}

// TestBlockConflictPathsPermitsDependsOnLineageAndCompanionPlans pins the fence over the
// lineage: each lineage document is writable although neither the conflict text nor its cited
// decisions name it, and each one's companion plan travels with it.
func TestBlockConflictPathsPermitsDependsOnLineageAndCompanionPlans(t *testing.T) {
	t.Parallel()
	recorded := StagedItem{
		BodyRef:       "docs/design/x.md",
		DesignLineage: []string{"docs/design/a.md", "wharf/docs/reference/r.md"},
	}
	c := item.Conflict{
		ConflictID: "c-lineage",
		BodyRef:    "docs/design/x.md",
		WaitingOn:  "design",
		Status:     "raised",
		Text:       "OBSTACLE: build\nCRITERIA: c1\nEVIDENCE: nothing named\n",
	}
	got := BlockConflictPaths(recorded, c)
	want := []string{
		"docs/design/x.md",
		"docs/design/a.md",
		"wharf/docs/reference/r.md",
		"docs/design/a-plan.md",
		"wharf/docs/reference/r-plan.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}

// TestReadStagedItemPopulatesDependsOnLineage pins the wiring: ReadStagedItem walks the
// item's design document through its frontmatter and the store's document_dependencies rows
// into DesignLineage, and keeps the rows as DocumentDependencies.
func TestReadStagedItemPopulatesDependsOnLineage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	writeLineageDocs(t, root, map[string]string{
		"docs/design/item-e.md":          "---\ndepends-on: docs/design/frontmatter-dep.md\n---\n",
		"docs/design/frontmatter-dep.md": "# no edges\n",
	})
	storePath := filepath.Join(t.TempDir(), "store.db")
	payload, err := json.Marshal(map[string]any{
		"item_id":       "item-e",
		"title":         "the item item-e",
		"body_ref":      "docs/design/item-e.md",
		"design_doc":    "docs/design/item-e.md",
		"state":         "in-queue",
		"blocked_by":    []string{},
		"allowed_paths": []string{"docs/"},
	})
	if err != nil {
		t.Fatalf("encoding the item failed: %v", err)
	}
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatalf("creating the fixture store failed: %v", err)
	}
	defer s.Close()
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "item-item-e",
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
		CreatedAt:     time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		Payload:       payload,
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.Apply(ctx, tx, env); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO document_dependencies (dependent_doc, dependency_doc, last_seen_blob) VALUES ('docs/design/item-e.md', 'docs/design/store-dep.md', 'blob1')`)
		return err
	}); err != nil {
		t.Fatalf("seeding the lineage item failed: %v", err)
	}
	s.Close()
	got, err := ReadStagedItem(ctx, storePath, root, "item-e")
	if err != nil {
		t.Fatalf("ReadStagedItem failed: %v", err)
	}
	want := []string{"docs/design/item-e.md", "docs/design/store-dep.md", "docs/design/frontmatter-dep.md"}
	if !reflect.DeepEqual(got.DesignLineage, want) {
		t.Fatalf("DesignLineage = %v, want %v", got.DesignLineage, want)
	}
	if len(got.DocumentDependencies) != 1 || got.DocumentDependencies[0].DependencyDoc != "docs/design/store-dep.md" {
		t.Fatalf("DocumentDependencies = %+v, want the one store row", got.DocumentDependencies)
	}
}
