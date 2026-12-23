package docintake

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPromotedRequestUnconfiguredRoadmaps covers a repository with no [sync] roadmaps:
// the promoted prompts name no roadmap, a design-only candidate is accepted without a
// RequestRoadmapRefusal, and a candidate that moves an item block is still refused.
func TestPromotedRequestUnconfiguredRoadmaps(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "user.email", "test@example.com")
	if err := os.MkdirAll(filepath.Join(dir, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs/design/base.md"), []byte("# Base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	baseSHA := runGit(t, dir, "rev-parse", "HEAD")

	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var reqID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Add feature Q.\n"),
			Title:       "Add feature Q",
			Seat:        "design",
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
		})
		reqID = env.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}

	task := PromotedFeatureRequestTask("Add feature Q", nil)
	if strings.Contains(task, "docs/tillr/roadmap.md") || !strings.Contains(task, "docs/design/<slug>-plan.md") {
		t.Fatalf("unconfigured promoted task = \n%s", task)
	}
	landing := PromotedRequestLandingContext(nil)
	if strings.Contains(landing, "docs/tillr/roadmap.md") || !strings.Contains(landing, "docs/design/<slug>-plan.md") || strings.Contains(landing, "requires modifying a roadmap") {
		t.Fatalf("unconfigured landing context = \n%s", landing)
	}

	gitFn := func(ctx context.Context, d string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", d}, args...)...).Output()
		return string(out), err
	}
	if err := os.WriteFile(filepath.Join(dir, "docs/design/feature-q.md"), []byte("# Feature Q\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "docs: design feature Q")
	designSHA := runGit(t, dir, "rev-parse", "HEAD")

	refusal, err := ValidateRequestWithRoadmaps(ctx, storePath, reqID, dir, baseSHA, designSHA, true, "Add feature Q", nil, gitFn)
	if err != nil {
		t.Fatal(err)
	}
	if refusal != "" {
		t.Fatalf("design-only candidate refused: %q", refusal)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs/design/feature-q.md"), []byte("# Feature Q\n\n<!-- tillr: item id=\"item-q\" paths=\"docs/\" -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "docs: add item block")
	blockSHA := runGit(t, dir, "rev-parse", "HEAD")
	refusal, err = ValidateRequestWithRoadmaps(ctx, storePath, reqID, dir, baseSHA, blockSHA, true, "Add feature Q", nil, gitFn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(refusal, RequestBlockRefusal) {
		t.Fatalf("item-block change not refused: %q", refusal)
	}
}
