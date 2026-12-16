// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

import (
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// roadmapLinkPair is one directed roadmap-to-roadmap Markdown link.
type roadmapLinkPair struct {
	parent string
	child  string
}

// extractRoadmapLinks returns the active parent-to-child links among the synced roadmaps,
// sorted and deduplicated. Parked, excluded, fenced, reference-titled, self, external,
// missing, escaping, and non-roadmap targets never become links.
func extractRoadmapLinks(in SyncInput) []roadmapLinkPair {
	known := map[string]bool{}
	if len(in.Roadmaps) > 0 {
		for _, rm := range in.Roadmaps {
			if clean := cleanRepoDocPath(rm); clean != "" {
				known[clean] = true
			}
		}
	} else if !in.Partial {
		for _, doc := range in.Documents {
			if isRoadmap(doc.Path) {
				known[doc.Path] = true
			}
		}
	}
	seen := map[roadmapLinkPair]bool{}
	var links []roadmapLinkPair
	for _, doc := range in.Documents {
		if !known[doc.Path] {
			continue
		}
		roadmapSections(doc, func(_ int, text string, parked, excluded bool) {
			if parked || excluded {
				return
			}
			for _, m := range linkWithTitle.FindAllStringSubmatch(text, -1) {
				if isReferenceLinkTitle(m) {
					continue
				}
				rawTarget, _, _ := strings.Cut(m[1], "?")
				target := roadmapLink(doc.Path, rawTarget)
				if target == "" || target == "." || target == ".." || strings.HasPrefix(target, "../") || target == doc.Path || !known[target] {
					continue
				}
				pair := roadmapLinkPair{parent: doc.Path, child: target}
				if !seen[pair] {
					seen[pair] = true
					links = append(links, pair)
				}
			}
		})
	}
	sort.Slice(links, func(i, j int) bool {
		if links[i].parent != links[j].parent {
			return links[i].parent < links[j].parent
		}
		return links[i].child < links[j].child
	})
	return links
}

// replaceRoadmapLinks runs in the caller's sync transaction. A partial sync without selected
// roadmaps leaves the stored links untouched, as it does for the other sync observations.
func replaceRoadmapLinks(tx *store.Tx, in SyncInput) error {
	if in.Partial && len(in.Roadmaps) == 0 {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM roadmap_links`); err != nil {
		return Internalf("clearing roadmap_links: %v", err)
	}
	for _, link := range extractRoadmapLinks(in) {
		if _, err := tx.Exec(`INSERT INTO roadmap_links (parent_roadmap, child_roadmap) VALUES (?, ?)`, link.parent, link.child); err != nil {
			return Internalf("storing roadmap link %s->%s: %v", link.parent, link.child, err)
		}
	}
	return nil
}

// ReadRoadmapLinks maps each parent roadmap to its sorted direct child roadmaps. A nil reader
// or a store without the roadmap_links table returns an empty map, so callers fall back to
// exact-match roadmap focus.
func ReadRoadmapLinks(r *store.Reader) (map[string][]string, error) {
	links := map[string][]string{}
	if r == nil {
		return links, nil
	}
	ok, err := tableExists(r, "roadmap_links")
	if err != nil || !ok {
		return links, err
	}
	rows, err := r.Query(`SELECT parent_roadmap, child_roadmap FROM roadmap_links ORDER BY parent_roadmap ASC, child_roadmap ASC`)
	if err != nil {
		return nil, Internalf("querying roadmap_links: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var parent, child string
		if err := rows.Scan(&parent, &child); err != nil {
			return nil, Internalf("scanning roadmap_links: %v", err)
		}
		links[parent] = append(links[parent], child)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("iterating roadmap_links: %v", err)
	}
	return links, nil
}
