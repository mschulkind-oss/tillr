package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkRepairBriefOmitsUnprovedBaseAndEmitsRule(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ordinary")
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	green := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, green)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "unproved tip")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	nowMS := l.cfg.Now().UnixMilli()
	fixerID := "fixer-main-" + shortSHA(tip)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,trunk_repair,updated_at) VALUES('item-repair','in-queue','fix red tests',1,?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES('item-repair','c1','fix failing tests','unverified')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES(?,'in-queue','fix red trunk',?)`, fixerID, nowMS); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green','checks: unit','unverified')`, fixerID)
		return err
	})

	stageAndRead := func(t *testing.T, lane, itemID, runID string) string {
		t.Helper()
		if err := l.cfg.Stage.Stage(ctx, StageSpec{
			LaneID:     lane,
			ItemID:     itemID,
			RunID:      runID,
			Backend:    "fixture",
			BaseSHA:    tip,
			WorkingDir: WorktreeDir,
		}); err != nil {
			t.Fatalf("Stage(%s): %v", itemID, err)
		}
		raw, err := os.ReadFile(filepath.Join(f.laneRoot, lane, BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	t.Run("trunk_repair_item_omits_unproved_base_and_emits_rule", func(t *testing.T) {
		brief := stageAndRead(t, "lane-1", "item-repair", "run-item-repair-a1")
		if strings.Contains(brief, "Base verification notice:") {
			t.Fatalf("trunk_repair brief unexpectedly contains Base verification notice:\n%s", brief)
		}
		if strings.Contains(brief, fixerID) {
			t.Fatalf("trunk_repair brief unexpectedly contains openTrunkRedNotice (%s):\n%s", fixerID, brief)
		}
		for _, want := range []string{
			"`OBSTACLE: trunk` is forbidden",
			"`OBSTACLE: definition` is allowed only as a last resort",
			"REMAINING-TESTS:",
		} {
			if !strings.Contains(brief, want) {
				t.Fatalf("trunk_repair brief missing %q:\n%s", want, brief)
			}
		}
	})

	t.Run("non_repair_item_unchanged", func(t *testing.T) {
		brief := stageAndRead(t, "lane-2", "item-ordinary", "run-item-ordinary-a1")
		for _, want := range []string{
			"Base verification notice:",
			fixerID,
			"None recorded: this item names no settled decision, so this brief settles nothing.",
		} {
			if !strings.Contains(brief, want) {
				t.Fatalf("ordinary brief missing %q:\n%s", want, brief)
			}
		}
		if strings.Contains(brief, "Trunk-repair task rule:") {
			t.Fatalf("ordinary brief unexpectedly contains trunk-repair rule:\n%s", brief)
		}
	})
}
