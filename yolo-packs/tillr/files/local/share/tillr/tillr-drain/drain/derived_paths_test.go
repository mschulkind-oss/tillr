package drain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr/packmirror"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const mirrorRegenerator = "[[land.regenerators]]\nid = \"mirror\"\ncommand = [\"true\"]\nderived_paths = [\"gen/**\"]\ntimeout = \"1m\"\n"

// derivedPathsFixture is a loop with two lanes and three queued items. The first two share
// only a generated file, so which pair is dispatched says whether that file was compared.
func derivedPathsFixture(t *testing.T) (*Loop, func(string) string) {
	t.Helper()
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for id, paths := range map[string][]string{
			"item-a": {"src/a.go", "gen/out.go"},
			"item-b": {"src/b.go", "gen/out.go"},
			"item-c": {"src/c.go"},
		} {
			raw, err := json.Marshal(paths)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET allowed_paths = ? WHERE item_id = ?`, string(raw), id); err != nil {
				return err
			}
		}
		return nil
	})
	git := func(args ...string) string { return runGit(t, f.root, args...) }
	return l, func(content string) string {
		return commitSettingsFile(t, f.root, git, content, "change settings")
	}
}

func assertDispatched(t *testing.T, l *Loop, want ...string) {
	t.Helper()
	var got []string
	for _, p := range mustPlan(t, l) {
		if p.decision.Action == ActionDispatch {
			got = append(got, p.decision.ItemID)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("dispatched %v, want %v", got, want)
	}
}

func TestRepositorySettingsLoadPackSyncRegenerator(t *testing.T) {
	cfg, err := settings.Read(filepath.Clean("../../.."))
	if err != nil {
		t.Fatalf("settings.Read: %v", err)
	}
	if len(cfg.Land.Regenerators) != 1 {
		t.Fatalf("regenerators = %+v", cfg.Land.Regenerators)
	}
	got := cfg.Land.Regenerators[0]
	if got.ID != "pack-sync" || !slices.Equal(got.Command, []string{"just", "pack-sync"}) {
		t.Fatalf("pack-sync regenerator = %+v", got)
	}
	// The lander refuses a tree when the command writes a path the entry does not declare,
	// so the entry must cover every output of packmirror.Sync and none of its sources.
	for path, want := range map[string]bool{
		packmirror.MirrorRoot + "/tillr-land/main.go":    true,
		packmirror.StatemapMirrorRoot + "/spec/model.go": true,
		packmirror.TillrStatemapSkillDst:                 true,
		packmirror.SupportRevisionRelPath:                true,
		packmirror.SupportArchiveRelPath:                 true,
		packmirror.StatemapSkillSrc:                      false,
		"tools/tillr/buildstamp/support.go":              false,
	} {
		if covered := settings.MatchAnyScopePath(got.DerivedPaths, path); covered != want {
			t.Errorf("derived_paths %q covers %s = %t, want %t", got.DerivedPaths, path, covered, want)
		}
	}
	if got.Timeout.String() != "10m0s" {
		t.Fatalf("timeout = %s", got.Timeout)
	}
}

func TestPassIgnoresDerivedPathsTheTrunkDeclares(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		running, trunk string
		wantSecond     string
	}{
		{"no regenerator is declared", "", "", "item-c"},
		{"the running settings and the trunk agree", mirrorRegenerator, mirrorRegenerator, "item-b"},
		{"the trunk does not declare it", mirrorRegenerator, "[prose]\n", "item-c"},
		{"the trunk's settings cannot be read", mirrorRegenerator, "[land]\nregenerators = 1\n", "item-c"},
	} {
		for _, actors := range []bool{false, true} {
			name := tc.name + "/inline"
			if actors {
				name = tc.name + "/actors"
			}
			t.Run(name, func(t *testing.T) {
				l, commit := derivedPathsFixture(t)
				if tc.running != "" {
					commit(tc.running)
					running, err := settings.Read(l.cfg.Root)
					if err != nil {
						t.Fatal(err)
					}
					l.cfg.PostLanding.Land = running.Land
				}
				if tc.trunk != tc.running {
					commit(tc.trunk)
				}
				if actors {
					if _, err := l.refreshTrunkCache(ctx, ""); err != nil {
						t.Fatal(err)
					}
					l.actors.Active.Store(true)
				}
				assertDispatched(t, l, "item-a", tc.wantSecond)
			})
		}
	}
}

func TestLandedRegeneratorReachesTheRunningPlanner(t *testing.T) {
	ctx := context.Background()
	l, commit := derivedPathsFixture(t)
	if _, err := l.refreshTrunkCache(ctx, ""); err != nil {
		t.Fatal(err)
	}
	l.actors.Active.Store(true)
	assertDispatched(t, l, "item-a", "item-c")

	tip := commit(mirrorRegenerator)
	l.reloadSettingsOnLanding(ctx, tip)
	// The landing is noted before the trunk-proof actor reads the new commit. Until it does,
	// the lander's contract is unknown and nothing is excluded.
	l.actors.NoteTrunkLanding(tip)
	assertDispatched(t, l, "item-a", "item-c")
	if changed, err := l.refreshTrunkCache(ctx, ""); err != nil || !changed {
		t.Fatalf("refreshTrunkCache = %t, %v; want a change that wakes the pass", changed, err)
	}
	assertDispatched(t, l, "item-a", "item-b")

	// Removing the declaration gives the files back to the workers.
	tip = commit("[prose]\n")
	l.reloadSettingsOnLanding(ctx, tip)
	if _, err := l.refreshTrunkCache(ctx, ""); err != nil {
		t.Fatal(err)
	}
	assertDispatched(t, l, "item-a", "item-c")
}
