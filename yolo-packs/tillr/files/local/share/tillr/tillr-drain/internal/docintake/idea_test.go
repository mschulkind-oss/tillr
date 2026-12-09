package docintake

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestIdeaTaskFallsBackToEmbeddedProseGuideAndHonorsOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	root := t.TempDir()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatalf("InitFixture: %v", err)
	}
	defer s.Close()

	words := "Build a compact widget.\n"
	intakePath := filepath.Join(t.TempDir(), "item-idea-1.txt")
	if err := os.WriteFile(intakePath, []byte(words), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-idea-1','Build a compact widget','in-queue',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO idea_intake(item_id,words_hash,words_size,words_path,intake_path) VALUES('item-idea-1',?,?,?,?)`,
			fmt.Sprintf("%x", sha256.Sum256([]byte(words))),
			len(words),
			"docs/ideas/item-idea-1.txt",
			intakePath,
		)
		return err
	}); err != nil {
		t.Fatalf("insert idea_intake: %v", err)
	}

	// Consumer repo without .agents/skills/tillr-prose-style/SKILL.md falls back to embedded guide.
	task, raw, err := IdeaTask(ctx, root, storePath, "item-idea-1")
	if err != nil {
		t.Fatalf("IdeaTask without repo-local prose guide failed: %v", err)
	}
	if string(raw) != words {
		t.Fatalf("IdeaTask raw = %q, want %q", string(raw), words)
	}
	if !strings.Contains(task, defaultProseStyleGuide) {
		t.Fatalf("IdeaTask without repo-local prose guide did not include embedded default guide")
	}

	// Repo-local .agents/skills/tillr-prose-style/SKILL.md overrides the embedded default.
	override := "Custom repo prose guide\nAlways use house style.\n"
	guidePath := filepath.Join(root, proseGuideRelPath)
	if err := os.MkdirAll(filepath.Dir(guidePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(guidePath, []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}

	task, raw, err = IdeaTask(ctx, root, storePath, "item-idea-1")
	if err != nil {
		t.Fatalf("IdeaTask with repo-local prose guide failed: %v", err)
	}
	if string(raw) != words {
		t.Fatalf("IdeaTask raw = %q, want %q", string(raw), words)
	}
	if !strings.Contains(task, override) {
		t.Fatalf("IdeaTask with repo-local prose guide did not include override")
	}
	if strings.Contains(task, "# Prose style guide for tillr items") {
		t.Fatalf("IdeaTask with repo-local prose guide unexpectedly included default guide")
	}
}

func TestProseRewriteTaskFallsBackToEmbeddedProseGuideAndHonorsOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	root := t.TempDir()
	docPath := filepath.Join(root, "docs", "roadmap.md")
	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docPath, []byte("# Roadmap\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	task, err := ProseRewriteTask(ctx, root, "rewrite-item-1", "docs/roadmap.md#item-1")
	if err != nil {
		t.Fatalf("ProseRewriteTask without repo-local prose guide failed: %v", err)
	}
	if !strings.Contains(task, defaultProseStyleGuide) {
		t.Fatalf("ProseRewriteTask without repo-local prose guide did not include embedded default guide")
	}

	override := "Custom rewrite prose guide\n"
	guidePath := filepath.Join(root, proseGuideRelPath)
	if err := os.MkdirAll(filepath.Dir(guidePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(guidePath, []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}

	task, err = ProseRewriteTask(ctx, root, "rewrite-item-1", "docs/roadmap.md#item-1")
	if err != nil {
		t.Fatalf("ProseRewriteTask with repo-local prose guide failed: %v", err)
	}
	if !strings.Contains(task, override) {
		t.Fatalf("ProseRewriteTask with repo-local prose guide did not include override")
	}
	if strings.Contains(task, "# Prose style guide for tillr items") {
		t.Fatalf("ProseRewriteTask with repo-local prose guide unexpectedly included default guide")
	}
}

func TestEmbeddedProseGuideMatchesRepoSkill(t *testing.T) {
	t.Parallel()
	skillPath := filepath.Join("..", "..", "..", "..", proseGuideRelPath)
	raw, err := os.ReadFile(skillPath)
	if err != nil {
		if os.IsNotExist(err) || os.IsPermission(err) {
			t.Skip("repo skill file not accessible in this checkout/sandbox")
		}
		t.Fatal(err)
	}
	if string(raw) != defaultProseStyleGuide {
		t.Fatalf("defaultProseStyleGuide drifted from %s", proseGuideRelPath)
	}
}
