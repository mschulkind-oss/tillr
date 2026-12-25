package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/store"
)

func seedSeatTopicDigest(t *testing.T, repoRoot, baseSHA, marker string, route contextdag.RouteInput) {
	t.Helper()
	route.RepoRoot = repoRoot
	for _, node := range contextdag.PlanNodes(route, contextdag.DefaultConfig()) {
		if node.NodeID != "topic-overview" || node.ParamsHash == "" {
			continue
		}
		if _, err := contextdag.NewStore(repoRoot).Put(contextdag.Snapshot{
			NodeID: node.NodeID, ParamsHash: node.ParamsHash, BaseSHA: baseSHA, Body: marker,
		}); err != nil {
			t.Fatalf("seed topic digest: %v", err)
		}
		return
	}
	t.Fatalf("route did not select a topic digest: %+v", route)
}

func TestPostGateReviewBriefsGateContextDAGWithoutSkippingFactChecks(t *testing.T) {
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
	candidateRoot := filepath.Join(t.TempDir(), "candidate")
	runGit(t, f.root, "worktree", "add", "--detach", candidateRoot, baseSHA)

	writeForkFile(t, filepath.Join(candidateRoot, "docs", "design", "x-plan.md"), "# Plan X\n\n### Task 1\n\nSee `docs/reference/operating-rulings.md`.\n")
	runGit(t, candidateRoot, "add", ".")
	runGit(t, candidateRoot, "commit", "-qm", "candidate change")
	headSHA := runGit(t, candidateRoot, "rev-parse", "HEAD")

	cls := reviewrules.Classification{
		Rulebooks: []reviewrules.RulebookMatch{{
			Rulebook: reviewrules.Rulebook{ID: "design-document-style", Summary: "Style rules"},
			Files:    []string{"docs/design/x-plan.md"},
		}},
		Landing:       reviewrules.LandingReview{Trigger: reviewrules.Trigger{Triggered: true}, ProgramChanged: false},
		PlanReadiness: reviewrules.Trigger{Triggered: true, Files: []string{"docs/design/x-plan.md"}},
		DesignAudit:   reviewrules.Trigger{Triggered: true, Files: []string{"docs/design/x.md"}},
	}
	const topicMarker = "cached review topic digest marker"
	cand := reviewrules.Candidate{
		HeadSHA: headSHA,
		Files: []reviewrules.FileChange{
			{Path: "docs/design/x-plan.md", After: "# Plan X\n\n### Task 1\n\nSee `docs/reference/operating-rulings.md`.\n"},
			{Path: "docs/design/x.md", After: "# Design X\n\n## Decision\n\nSettled.\n"},
		},
	}

	candidate := Candidate{
		ItemID:   "item-pc6-review",
		Worktree: candidateRoot,
		BaseSHA:  baseSHA,
		HeadSHA:  headSHA,
	}
	t.Run("off by default", func(t *testing.T) {
		readers, err := l.postGateReaders(ctx, candidate, cls, cand)
		if err != nil || len(readers) != 4 {
			t.Fatalf("postGateReaders: got %d readers, want 4; err=%v", len(readers), err)
		}
		for _, r := range readers {
			for _, want := range []string{"## Fact-Check Preflight", "Paths checked:"} {
				if !strings.Contains(r.Brief, want) {
					t.Errorf("reader %s missing %q", r.Name, want)
				}
			}
			for _, unwanted := range []string{"Rulings & Roadmap Digest", "Linked context digests", "tillr-drain context query"} {
				if strings.Contains(r.Brief, unwanted) {
					t.Errorf("reader %s contains %q with context DAG off", r.Name, unwanted)
				}
			}
		}
		for _, root := range []string{f.root, candidateRoot} {
			if _, err := os.Stat(filepath.Join(root, contextdag.DefaultCacheDir)); !os.IsNotExist(err) {
				t.Errorf("post-gate readers touched the disabled cache in %s: %v", root, err)
			}
		}
	})

	l.cfg.ContextDAG = true
	seedSeatTopicDigest(t, f.root, baseSHA, topicMarker, contextdag.RouteInput{
		TouchedPaths: []string{"docs/design/x-plan.md"},
	})
	readers, err := l.postGateReaders(ctx, candidate, cls, cand)
	if err != nil {
		t.Fatalf("postGateReaders: %v", err)
	}
	if len(readers) != 4 {
		t.Fatalf("readers count = %d, want 4", len(readers))
	}
	for _, r := range readers {
		for _, want := range []string{"## Fact-Check Preflight", "Paths checked:", "## Rulings & Roadmap Digest", "Ruling One", "Priority", topicMarker} {
			if !strings.Contains(r.Brief, want) {
				t.Fatalf("reader %s brief missing %q:\n%s", r.Name, want, r.Brief)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(candidateRoot, contextdag.DefaultCacheDir)); !os.IsNotExist(err) {
		t.Fatalf("post-gate context dirtied candidate worktree cache: %v", err)
	}
	if snap, found, err := contextdag.NewStore(f.root).Get(contextdag.LeafRulingsRoadmap, ""); err != nil || !found {
		t.Fatalf("trunk rulings snapshot missing: found=%v err=%v", found, err)
	} else if snap.BaseSHA != baseSHA {
		t.Fatalf("trunk rulings snapshot BaseSHA = %q, want trunk base %q (candidate %q)", snap.BaseSHA, baseSHA, headSHA)
	}
	if dirty := strings.TrimSpace(runGit(t, candidateRoot, "status", "--porcelain")); dirty != "" {
		t.Fatalf("candidate worktree is dirty:\n%s", dirty)
	}
}

// A topic stored on the candidate's item reaches the compliance and review briefs, even when the
// touched paths name no such topic.
func TestPostGateReviewBriefsCarryItemTopicDigest(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-pc10-topic")
	l.cfg.ContextDAG = true

	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "x-plan.md"), "# Plan X\n\n### Task 1\n\nDo work.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base docs")
	baseSHA := runGit(t, f.root, "rev-parse", "HEAD")
	candidateRoot := filepath.Join(t.TempDir(), "candidate")
	runGit(t, f.root, "worktree", "add", "--detach", candidateRoot, baseSHA)

	writeForkFile(t, filepath.Join(candidateRoot, "docs", "design", "x-plan.md"), "# Plan X\n\n### Task 1\n\nDo more work.\n")
	runGit(t, candidateRoot, "add", ".")
	runGit(t, candidateRoot, "commit", "-qm", "candidate change")
	headSHA := runGit(t, candidateRoot, "rev-parse", "HEAD")

	cls := reviewrules.Classification{
		Rulebooks: []reviewrules.RulebookMatch{{
			Rulebook: reviewrules.Rulebook{ID: "design-document-style", Summary: "Style rules"},
			Files:    []string{"docs/design/x-plan.md"},
		}},
		Landing:       reviewrules.LandingReview{Trigger: reviewrules.Trigger{Triggered: true}, ProgramChanged: false},
		PlanReadiness: reviewrules.Trigger{Triggered: true, Files: []string{"docs/design/x-plan.md"}},
	}
	cand := reviewrules.Candidate{
		HeadSHA: headSHA,
		Files: []reviewrules.FileChange{
			{Path: "docs/design/x-plan.md", After: "# Plan X\n\n### Task 1\n\nDo more work.\n"},
		},
	}
	const itemTopic = "docs:design-pair:item-only"
	const topicMarker = "item topic digest marker"
	seedSeatTopicDigest(t, f.root, baseSHA, topicMarker, contextdag.RouteInput{ExplicitTags: []string{itemTopic}})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordItemTopics(ctx, tx, "item-pc10-topic", item.TopicSourceExplicit, []string{itemTopic})
	})

	readers, err := l.postGateReaders(ctx, Candidate{
		ItemID:   "item-pc10-topic",
		Worktree: candidateRoot,
		BaseSHA:  baseSHA,
		HeadSHA:  headSHA,
	}, cls, cand)
	if err != nil {
		t.Fatalf("postGateReaders: %v", err)
	}
	if len(readers) == 0 {
		t.Fatal("postGateReaders built no readers")
	}
	for _, r := range readers {
		if !strings.Contains(r.Brief, topicMarker) {
			t.Fatalf("reader %s brief lacks the item's topic digest:\n%s", r.Name, r.Brief)
		}
	}
}

func TestScoutToDesignAndPlanBriefSliceInjection(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-pc6-scout")
	l.cfg.ContextDAG = true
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

	stager := &LaneStager{ContextDAG: true,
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
