package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPostGateReadersInjectFactCheckAndRulingsRoadmap(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-pc6-review")

	for _, fspec := range []struct{ rel, body string }{
		{"docs/reference/operating-rulings.md", "# Operating Rulings\n\n## Ruling One\n\nKeep changes scoped.\n"},
		{"docs/tillr/roadmap.md", "# Roadmap\n\n## Priority\n\n1. Land pc6\n"},
		{"docs/design/x.md", "# Design X\n\n## Decision\n\nSettled.\n"},
		{"docs/design/x-plan.md", "# Plan X\n\n### Task 1\n\nDo work.\n"},
	} {
		dst := filepath.Join(f.root, filepath.FromSlash(fspec.rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, dst, fspec.body)
	}
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base docs")
	baseSHA := runGit(t, f.root, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "docs", "design", "x-plan.md"), "# Plan X\n\n### Task 1\n\nSee `docs/reference/operating-rulings.md`.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "candidate change")
	headSHA := runGit(t, f.root, "rev-parse", "HEAD")

	cls := reviewrules.Classification{
		Rulebooks: []reviewrules.RulebookMatch{{
			Rulebook: reviewrules.Rulebook{ID: "design-document-style", Summary: "Style rules"},
			Files:    []string{"docs/design/x-plan.md"},
		}},
		Landing:       reviewrules.LandingReview{Trigger: reviewrules.Trigger{Triggered: true}, ProgramChanged: false},
		PlanReadiness: reviewrules.Trigger{Triggered: true, Files: []string{"docs/design/x-plan.md"}},
		DesignAudit:   reviewrules.Trigger{Triggered: true, Files: []string{"docs/design/x.md"}},
	}
	cand := reviewrules.Candidate{
		HeadSHA: headSHA,
		Files: []reviewrules.FileChange{
			{Path: "docs/design/x-plan.md", After: "# Plan X\n\n### Task 1\n\nSee `docs/reference/operating-rulings.md`.\n"},
			{Path: "docs/design/x.md", After: "# Design X\n\n## Decision\n\nSettled.\n"},
		},
	}

	readers, err := l.postGateReaders(ctx, Candidate{
		ItemID:   "item-pc6-review",
		Worktree: f.root,
		BaseSHA:  baseSHA,
		HeadSHA:  headSHA,
	}, cls, cand)
	if err != nil {
		t.Fatalf("postGateReaders: %v", err)
	}
	if len(readers) != 4 {
		t.Fatalf("readers count = %d, want 4", len(readers))
	}
	for _, r := range readers {
		for _, want := range []string{"## Fact-Check Preflight", "Paths checked:", "## Rulings & Roadmap Digest", "Ruling One", "Priority"} {
			if !strings.Contains(r.Brief, want) {
				t.Fatalf("reader %s brief missing %q:\n%s", r.Name, want, r.Brief)
			}
		}
	}
}

func TestScoutToDesignAndPlanBriefSliceInjection(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-pc6-scout")
	l.cfg.ItemWorktrees = true

	writeBlock(t, f.root, "item-pc6-scout", "Design item body")
	targetPath := filepath.Join(f.root, "tools", "tillr-drain", "drain", "target.go")
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, targetPath, "package drain\nfunc TargetFunc() {}\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "seed item-pc6-scout")
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref='briefs/item-pc6-scout.md', seat='design' WHERE item_id='item-pc6-scout'`)
		return err
	})

	scoutReport := "## Findings\n- Verified `tools/tillr-drain/drain/target.go:1-2` defining `TargetFunc`.\n"
	l.persistScoutSlice("item-pc6-scout", "run-scout-99", baseSHA, scoutReport)

	stager := &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	for _, seat := range []string{"design", "plan"} {
		laneID := "item-pc6-scout-" + seat
		if err := stager.Stage(ctx, StageSpec{
			LaneID:     laneID,
			ItemID:     "item-pc6-scout",
			RunID:      "run-" + seat + "-1",
			Backend:    "fixture",
			BaseSHA:    baseSHA,
			WorkingDir: WorktreeDir,
			TimeoutMS:  60000,
			Node:       &WorkflowStage{ID: seat, Kind: "agent", Seat: seat, Access: "write"},
		}); err != nil {
			t.Fatalf("Stage(%s): %v", seat, err)
		}
		briefBytes, err := os.ReadFile(filepath.Join(f.laneRoot, laneID, BriefFile))
		if err != nil {
			t.Fatalf("read brief(%s): %v", seat, err)
		}
		brief := string(briefBytes)
		for _, want := range []string{"Memoized scout slice", "tools/tillr-drain/drain/target.go", "`TargetFunc`", "L1-2"} {
			if !strings.Contains(brief, want) {
				t.Fatalf("%s brief missing %q:\n%s", seat, want, brief)
			}
		}
	}
}
