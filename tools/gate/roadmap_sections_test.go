package main

import (
	"testing"
)

func TestPrepareRoadmapSectionsPreservesUnrelatedSectionKeysOnHeadingChange(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	initial := "---\ntitle: \"Roadmap\"\n---\n\n# Roadmap\n\n## Alpha\n\nAlpha body.\n\n## Beta\n\nSee [Alpha](#alpha).\n\n## Gamma\n\nGamma body.\n\n"
	f.roadmap(initial)

	keysMap1 := map[string]string{}
	paths1, locs1, tmp1, err := prepareRoadmapSections(f.repo, "HEAD", []string{roadmapPath}, keysMap1, map[string][]string{}, nil)
	defer cleanupRoadmapSections(tmp1)
	if err != nil {
		t.Fatalf("prepareRoadmapSections initial: %v", err)
	}
	if len(paths1) != 4 {
		t.Fatalf("expected 4 sections, got %d (%v)", len(paths1), paths1)
	}
	keysByLine := map[int]string{}
	for _, p := range paths1 {
		keysByLine[locs1[p].startLine] = keysMap1[p]
	}
	cleanupRoadmapSections(tmp1)

	// Add a new heading in a new section Delta: Alpha, Beta (links #alpha), and Gamma must keep their keys.
	updated := initial + "## Delta\n\nDelta body.\n"
	f.roadmap(updated)

	keysMap2 := map[string]string{}
	paths2, locs2, tmp2, err := prepareRoadmapSections(f.repo, "HEAD", []string{roadmapPath}, keysMap2, map[string][]string{}, nil)
	if err != nil {
		cleanupRoadmapSections(tmp2)
		t.Fatalf("prepareRoadmapSections updated: %v", err)
	}
	if len(paths2) != 5 {
		cleanupRoadmapSections(tmp2)
		t.Fatalf("expected 5 sections, got %d", len(paths2))
	}
	for _, p := range paths2[:4] {
		k1 := keysByLine[locs2[p].startLine]
		k2 := keysMap2[p]
		if k1 == "" || k1 != k2 {
			cleanupRoadmapSections(tmp2)
			t.Fatalf("section at line %d changed key on unrelated heading addition: %q != %q", locs2[p].startLine, k1, k2)
		}
	}
	betaKey2 := keysMap2[paths2[2]]
	gammaKey2 := keysMap2[paths2[3]]
	cleanupRoadmapSections(tmp2)

	// Rename Alpha -> Alpha Two: Beta (links #alpha) MUST change its key, while Gamma keeps its key.
	renamed := "---\ntitle: \"Roadmap\"\n---\n\n# Roadmap\n\n## Alpha Two\n\nAlpha body.\n\n## Beta\n\nSee [Alpha](#alpha).\n\n## Gamma\n\nGamma body.\n\n## Delta\n\nDelta body.\n"
	f.roadmap(renamed)

	keysMap3 := map[string]string{}
	paths3, _, tmp3, err := prepareRoadmapSections(f.repo, "HEAD", []string{roadmapPath}, keysMap3, map[string][]string{}, nil)
	defer cleanupRoadmapSections(tmp3)
	if err != nil {
		t.Fatalf("prepareRoadmapSections renamed: %v", err)
	}
	// paths3[2] is Beta, paths3[3] is Gamma.
	if keysMap3[paths3[2]] == betaKey2 {
		t.Fatalf("Beta section linking to #alpha should invalidate when Alpha is renamed")
	}
	if keysMap3[paths3[3]] != gammaKey2 {
		t.Fatalf("Gamma section without links should keep key when Alpha is renamed")
	}
}
