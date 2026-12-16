package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// seedRoadmapLinks stores synced parent-to-child roadmap links the way tillr-item sync does.
func seedRoadmapLinks(t *testing.T, storePath string, links [][2]string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, link := range links {
			if _, err := tx.Exec(`INSERT INTO roadmap_links (parent_roadmap, child_roadmap) VALUES (?, ?)`, link[0], link[1]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchScopeFaceReportsLinkedChildRoadmaps(t *testing.T) {
	root, storePath := configFixture(t)
	const parent = "docs/program/roadmap.md"
	const child = "docs/mid/roadmap.md"
	const grandchild = "docs/leaf/roadmap.md"
	seedRoadmapLinks(t, storePath, [][2]string{{parent, child}, {child, grandchild}, {grandchild, parent}})

	code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--roadmap", parent, "--json")
	if code != 0 {
		t.Fatalf("--roadmap exit %d: %s", code, raw)
	}
	var st dispatchScopeOutput
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Roadmaps, []string{parent}) || !slices.Equal(st.LinkedRoadmaps, []string{grandchild, child}) {
		t.Fatalf("--roadmap output roadmaps=%v linked=%v, want roots [%s] and sorted linked [%s %s]", st.Roadmaps, st.LinkedRoadmaps, parent, grandchild, child)
	}

	code, text := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--status")
	if code != 0 || !strings.Contains(text, "dispatch-scope: linked child roadmaps: "+grandchild+", "+child) {
		t.Fatalf("--status text exit %d:\n%s", code, text)
	}
}

func TestDispatchScopeFaceOmitsLinkedRoadmapsWhenNoneReached(t *testing.T) {
	root, storePath := configFixture(t)
	const roadmap = "docs/tillr/roadmap.md"
	seedRoadmapLinks(t, storePath, [][2]string{{"docs/other/roadmap.md", "docs/leaf/roadmap.md"}})

	code, raw := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--roadmap", roadmap, "--json")
	if code != 0 {
		t.Fatalf("--roadmap exit %d: %s", code, raw)
	}
	if strings.Contains(raw, "linked_roadmaps") {
		t.Fatalf("unlinked roadmap output includes linked_roadmaps: %s", raw)
	}
	code, text := runDispatchScopeFace(t, "--root", root, "--store", storePath, "--status")
	if code != 0 || strings.Contains(text, "linked child roadmaps") {
		t.Fatalf("--status text exit %d:\n%s", code, text)
	}
}
