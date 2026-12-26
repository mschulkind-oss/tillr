package drain

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	coreheavy "github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

var milestoneNumberRun = regexp.MustCompile(`[0-9]+`)

// seedMilestoneIDs gives each milestone heading the store's items name an ID and a place in
// docs/roadmap.md, as a roadmap sync does for headings with ms- anchors. Headings are placed in
// their numbered order. It is setup for a test whose cutoff names a milestone by heading.
func seedMilestoneIDs(t testing.TB, storePath string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Reader().Query(`SELECT DISTINCT roadmap_milestone FROM items WHERE roadmap_milestone != ''`)
		if err != nil {
			return err
		}
		var headings []string
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return err
			}
			headings = append(headings, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		sort.SliceStable(headings, func(i, j int) bool { return headingOrder(headings[i]) < headingOrder(headings[j]) })
		var milestones []coreheavy.RoadmapMilestone
		for i, h := range headings {
			milestones = append(milestones, coreheavy.RoadmapMilestone{
				Position: i + 1, Heading: h, ID: "ms-" + milestoneSlug(h), Line: 10 * (i + 1),
			})
		}
		var hasFile int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_file'`).Scan(&hasFile); err != nil {
			return err
		}
		if hasFile == 0 {
			if _, err := tx.Exec(`ALTER TABLE items ADD COLUMN roadmap_file TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
		const file = "docs/roadmap.md"
		if _, err := tx.Exec(`UPDATE items SET roadmap_file = ? WHERE roadmap_file = '' AND roadmap_milestone != ''`, file); err != nil {
			return err
		}
		for i := range milestones {
			milestones[i].RoadmapFile = file
		}
		return coreheavy.ReplaceRoadmapMilestones(tx, []string{file}, milestones)
	}); err != nil {
		t.Fatal(err)
	}
}

// headingOrder sorts a heading by its first number, then by text; a heading with no number goes last.
func headingOrder(h string) string {
	n := 1 << 30
	if m := milestoneNumberRun.FindString(h); m != "" {
		n, _ = strconv.Atoi(m)
	}
	return strings.Repeat("0", 12-len(strconv.Itoa(n))) + strconv.Itoa(n) + "\x00" + h
}

func milestoneSlug(h string) string {
	return strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(h), "-"), "-")
}
