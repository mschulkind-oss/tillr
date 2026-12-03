package roadmaporder

import (
	"testing"

	"github.com/mschulkind-oss/tillr-item/docshare"
)

func TestRoadmapDesignOrderFollowsSpineLinksAndSkipsTheIcebox(t *testing.T) {
	doc := func(p, c string) docshare.Document { return docshare.Document{Path: p, Content: []byte(c)} }
	docs := []docshare.Document{
		doc("docs/design/alpha.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/design/alpha-plan.md", "---\nstage: DECIDED\n---\n"),
		doc("docs/design/beta.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/design/shelf.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/tillr/roadmap.md", "# Roadmap\n\n1. [Beta](../design/beta.md)\n2. [Alpha](../design/alpha.md) and [plan](../design/alpha-plan.md)\n3. [Beta again](../design/beta.md#x)\n\n## Icebox\n\n- [Shelf](../design/shelf.md)\n"),
	}
	got := RoadmapDesignOrder(docs, nil)
	if len(got) != 2 || got[0] != "docs/design/beta.md" || got[1] != "docs/design/alpha.md" {
		t.Fatalf("order = %v", got)
	}
}

func TestRoadmapDesignOrderSkipsNonDesignsAndReferenceLinks(t *testing.T) {
	doc := func(p, c string) docshare.Document { return docshare.Document{Path: p, Content: []byte(c)} }
	docs := []docshare.Document{
		doc("docs/bugs/bug-1.md", "# Bug 1\n"),
		doc("docs/reference/page.md", "# Ref\n"),
		doc("docs/design/plain.md", "# Plain\n"),
		doc("docs/rfcs/plain.md", "# RFC\n"),
		doc("docs/tillr/review.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/design/bg.md", "# Background\n"),
		doc("docs/tillr/staged-ref.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/design/in-ref.md", "# In Ref\n"),
		doc("docs/design/resumed.md", "# Resumed\n"),
		doc("docs/tillr/roadmap.md", "# Roadmap\n\n"+
			"- [Bug](../bugs/bug-1.md)\n"+
			"- [Ref](../reference/page.md)\n"+
			"- [Plain](../design/plain.md)\n"+
			"- [RFC](../rfcs/plain.md)\n"+
			"- [Review](review.md)\n"+
			"- [BG Ref](../design/bg.md \"reference\")\n"+
			"- [Staged Ref](staged-ref.md 'Reference')\n"+
			"- [BG](../design/bg.md)\n\n"+
			"## Reference\n\n"+
			"- [In Ref](../design/in-ref.md)\n\n"+
			"## Later\n\n"+
			"- [Resumed](../design/resumed.md)\n"),
	}
	got := RoadmapDesignOrderWithDirs(docs, nil, []string{"docs/design/", "docs/rfcs"})
	want := []string{
		"docs/design/plain.md",
		"docs/rfcs/plain.md",
		"docs/tillr/review.md",
		"docs/design/bg.md",
		"docs/design/resumed.md",
	}
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}
