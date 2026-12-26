package stager

import (
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// A conflict-answer write fence for a nested companion plan keeps the plan's subdirectory
// prefix on its governing design document, instead of dropping or re-rooting it under docs/.
func TestBlockConflictPathsKeepsNestedCompanionDesignDoc(t *testing.T) {
	t.Parallel()
	definition := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: nothing named\n"
	cases := []struct {
		name   string
		staged StagedItem
		c      item.Conflict
		want   []string
	}{
		{
			name:   "companion design doc derived from the plan file",
			staged: StagedItem{},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: definition},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md"},
		},
		{
			name:   "relative recorded design doc resolves against the plan directory",
			staged: StagedItem{DesignDoc: "foo.md"},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: definition},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md"},
		},
		{
			name:   "parent-relative recorded design doc stays under the nested docs tree",
			staged: StagedItem{DesignDoc: "../reference/bar.md"},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: definition},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/reference/bar.md", "wharf/docs/reference/bar-plan.md"},
		},
		{
			name:   "obstacle text keeps a nested document prefix",
			staged: StagedItem{},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: wharf/docs/design/other.md D-X1 contradicts it\n"},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md", "wharf/docs/design/other.md", "wharf/docs/design/other-plan.md"},
		},
		{
			name:   "subdirectory relative recorded design doc resolves against the plan directory",
			staged: StagedItem{DesignDoc: "reference/bar.md"},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: definition},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/reference/bar.md", "wharf/docs/design/reference/bar-plan.md"},
		},
		{
			name:   "a missing recorded design doc falls back to the plan's companion",
			staged: StagedItem{},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: definition},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md"},
		},
		{
			name:   "traversal in an obstacle match is refused, not normalized",
			staged: StagedItem{},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: see wharf/../docs/design/foo.md\n"},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md"},
		},
		{
			name:   "traversal in a recorded design doc is refused",
			staged: StagedItem{DesignDoc: "wharf/../docs/x.md"},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: definition},
			want:   []string{"wharf/docs/design/foo-plan.md"},
		},
		{
			name:   "a match that is a prefix of a longer path is refused",
			staged: StagedItem{},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: see wharf/docs/design/foo.md/other and wharf/docs/design/bar.mdx\n"},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md"},
		},
		{
			name:   "a non-docs path is not a design document",
			staged: StagedItem{DesignDoc: "../../src/foo.md"},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: see mydocs/design/x.md\n"},
			want:   []string{"wharf/docs/design/foo-plan.md"},
		},
		{
			name:   "a sentence period after a nested match is not part of the path",
			staged: StagedItem{},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: see wharf/docs/design/other.md.\n"},
			want:   []string{"wharf/docs/design/foo-plan.md", "wharf/docs/design/foo.md", "wharf/docs/design/other.md", "wharf/docs/design/other-plan.md"},
		},
		{
			name:   "absolute and URL matches are not repository paths",
			staged: StagedItem{DesignDoc: "/etc/docs/x.md"},
			c:      item.Conflict{BodyRef: "wharf/docs/design/foo-plan.md", Text: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: see https://example.com/docs/a.md and /tmp/docs/b.md\n"},
			want:   []string{"wharf/docs/design/foo-plan.md"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BlockConflictPaths(tc.staged, tc.c)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BlockConflictPaths = %v, want %v", got, tc.want)
			}
		})
	}
}

// When the conflict's body ref is the item's own design document, that document's companion
// plan is writable with it, so the conflict answer can update both in one commit.
func TestBlockConflictPathsPermitsOwnDesignDocCompanionPlan(t *testing.T) {
	t.Parallel()
	const doc = "docs/design/tillr-charter-kinds-moves-and-owner-handoff.md"
	recorded := StagedItem{BodyRef: "briefs/item.md", DesignDoc: doc}
	c := item.Conflict{BodyRef: doc, Text: "OBSTACLE: build\nCRITERIA: c1\nEVIDENCE: nothing named\n"}
	got := BlockConflictPaths(recorded, c)
	want := []string{
		doc,
		"docs/design/tillr-charter-kinds-moves-and-owner-handoff-plan.md",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}

// A filed request has no item block, so its design run's fence is docs/. An item whose design
// document sits under a nested docs tree must still be able to edit that document, because the
// conflict answer always covers the item's own design_doc.
func TestBlockConflictPathsFiledRequestPermitsNestedOwnDesignDoc(t *testing.T) {
	t.Parallel()
	recorded := StagedItem{DesignDoc: "wharf/docs/design/x.md"}
	c := item.Conflict{Text: "OBSTACLE: owner\nQUESTION: which option\n"}
	got := BlockConflictPaths(recorded, c)
	want := []string{"docs/", "wharf/docs/design/x.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockConflictPaths = %v, want %v", got, want)
	}
}
