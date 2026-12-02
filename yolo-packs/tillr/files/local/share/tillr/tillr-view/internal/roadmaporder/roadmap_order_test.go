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
