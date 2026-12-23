package main_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A milestoned item carries roadmap_milestone on its why row in --json, in the human table
// label, and in the single-item detail; an unmilestoned item omits the key.
func TestWhyExposesRoadmapMilestoneOnRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := fixture(t,
		itemRecordRanked("milestoned-item", "in-queue", "001"),
		itemRecordRanked("plain-item", "in-queue", "002"),
	)
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET roadmap_milestone = ? WHERE item_id = ?`, "M1 Cutoff", "milestoned-item")
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "why", "--store", path, "--lanes", "lane-1", "--now", "2026-11-27T08:05:00Z", "--json")
	if code != 0 {
		t.Fatalf("why --json: %d %s", code, out)
	}
	var raw struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatalf("unmarshal raw why: %v\n%s", err, out)
	}
	byID := map[string]map[string]any{}
	for _, r := range raw.Rows {
		id, _ := r["item_id"].(string)
		byID[id] = r
	}
	if got := byID["milestoned-item"]["roadmap_milestone"]; got != "M1 Cutoff" {
		t.Errorf("milestoned row roadmap_milestone = %v, want %q", got, "M1 Cutoff")
	}
	if _, has := byID["plain-item"]["roadmap_milestone"]; has {
		t.Errorf("unmilestoned row carries roadmap_milestone: %v", byID["plain-item"])
	}

	code, tableOut := invoke(t, "why", "--store", path, "--lanes", "lane-1", "--now", "2026-11-27T08:05:00Z")
	if code != 0 {
		t.Fatalf("why table: %d %s", code, tableOut)
	}
	table := string(tableOut)
	if !strings.Contains(table, "milestoned-item (the item milestoned-item) [M1 Cutoff]") {
		t.Errorf("human table missing milestone label:\n%s", table)
	}
	if strings.Contains(table, "plain-item (the item plain-item) [") {
		t.Errorf("human table bracketed an unmilestoned label:\n%s", table)
	}
	for _, line := range strings.Split(strings.TrimSpace(table), "\n") {
		if strings.HasPrefix(line, "milestoned-item") || strings.Contains(line, "\tmilestoned-item") {
			if n := strings.Count(line, "\t"); n != 4 {
				t.Errorf("milestoned row has %d tabs, want 4 (five columns): %q", n, line)
			}
		}
	}

	code, detail := invoke(t, "why", "milestoned-item", "--store", path, "--lanes", "lane-1", "--now", "2026-11-27T08:05:00Z", "--json")
	if code != 0 {
		t.Fatalf("why item detail: %d %s", code, detail)
	}
	var single struct {
		ItemID           string `json:"item_id"`
		RoadmapMilestone string `json:"roadmap_milestone"`
	}
	if err := json.Unmarshal(detail, &single); err != nil {
		t.Fatalf("unmarshal detail: %v\n%s", err, detail)
	}
	if single.ItemID != "milestoned-item" || single.RoadmapMilestone != "M1 Cutoff" {
		t.Errorf("detail row = %+v, want milestoned-item with roadmap_milestone %q", single, "M1 Cutoff")
	}
}
