package item

import (
	"strings"
	"testing"
)

// A companion plan task whose parent design is absent from designMirrorPlan.entries still
// re-derives its top-to-bottom r-NNNNN rank: the parent design moved to a later milestone
// behind the v0.24 item, so its tasks must rank strictly after that item.
func TestPlanRoadmapRanksRanksCompanionTasksWithoutDesignEntry(t *testing.T) {
	const roadmapPath = "docs/roadmap.md"
	roadmap := SyncDocument{Path: roadmapPath, Content: []byte(
		"# Roadmap\n## v0.24: Mid\n" +
			"### item-m1\n<!-- tillr: item id=\"item-m1\" paths=\"tools/thing/\" -->\n- **c1:** works\n\n" +
			"## v0.26.0/Later: Later\n- [Foo](design/foo.md)\n")}
	blocks, _ := parseItemBlocks(roadmap.Path, roadmap.Content)
	in := SyncInput{Roadmaps: []string{roadmapPath}}
	dm := designMirrorPlan{companion: companionResult{tasksByParent: map[string][]string{
		"docs/design/foo.md": {"item-foo-t1", "item-foo-t2"},
	}}}
	payloadStates := map[string]string{"item-m1": "in-queue", "item-foo-t1": "in-queue", "item-foo-t2": "in-queue"}

	out := planRoadmapRanks(in, []SyncDocument{roadmap}, blocks, dm, nil, nil, payloadStates)

	cutoff := out.ranks["item-m1"]
	if cutoff == "" {
		t.Fatalf("item-m1 has no rank: %+v", out.ranks)
	}
	for _, id := range []string{"item-foo-t1", "item-foo-t2"} {
		got := out.ranks[id]
		if !strings.HasPrefix(got, "r-") || got <= cutoff {
			t.Fatalf("%s rank=%q, want a rank behind the v0.24 cutoff %q (ranks %+v)", id, got, cutoff, out.ranks)
		}
		if out.governingFile[id] != roadmapPath {
			t.Fatalf("%s governing file=%q, want %s", id, out.governingFile[id], roadmapPath)
		}
	}
}
