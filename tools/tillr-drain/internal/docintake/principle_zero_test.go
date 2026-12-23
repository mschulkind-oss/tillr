package docintake

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRequestTaskForStagedAndValidateRoadmapAttachment(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "user.email", "test@example.com")

	if err := os.MkdirAll(filepath.Join(dir, "docs/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[sync]\nroadmaps = [\"docs/tillr/roadmap.md\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs/tillr/roadmap.md"), []byte("# Roadmap\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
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
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Add feature X.\n"),
			Title:       "Add feature X",
			Seat:        "build",
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
		}); err != nil {
			return err
		}
		_, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:         []byte("Repair build.\n"),
			Title:         "Repair build",
			Seat:          "design",
			MechanicRunID: "run-mech-1",
			Destination:   item.Destination{To: "last"},
			At:            time.Date(2026, 12, 7, 0, 1, 0, 0, time.UTC),
			By:            "mechanic",
			Via:           "cli",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var featID, mechID string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT item_id FROM items WHERE title = 'Add feature X'`).Scan(&featID)
		_ = r.QueryRow(`SELECT item_id FROM items WHERE title = 'Repair build'`).Scan(&mechID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Task selection: promoted feature request on design seat gets PromotedFeatureRequestTask.
	task := RequestTaskForStaged(dir, featID, "Add feature X", "feature", "design", "single-worker@v1", "request", "", false, "owner", nil)
	if !strings.Contains(task, "promoted by Principle Zero") || !strings.Contains(task, "docs/tillr/roadmap.md") {
		t.Fatalf("expected PromotedFeatureRequestTask, got:\n%s", task)
	}
	// Mechanic filing on design seat is exempted and gets standard RequestTask.
	mechTask := RequestTaskForStaged(dir, mechID, "Repair build", "feature", "design", "single-worker@v1", "request", "", false, "mechanic", nil)
	if strings.Contains(mechTask, "promoted by Principle Zero") {
		t.Fatalf("expected mechanic filing to be exempted from PromotedFeatureRequestTask, got:\n%s", mechTask)
	}
	// Doc-only WritePaths stored as category=feature at filing time is exempted.
	docTask := RequestTaskForStaged(dir, featID, "Update doc", "feature", "design", "single-worker@v1", "request", "", false, "owner", []string{"docs/design/existing.md"})
	if strings.Contains(docTask, "promoted by Principle Zero") {
		t.Fatalf("expected doc-only WritePaths to be exempted from PromotedFeatureRequestTask, got:\n%s", docTask)
	}

	// Candidate that only edits main.go without touching docs/tillr/roadmap.md is refused.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc x() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "main.go")
	runGit(t, dir, "commit", "-m", "feat: code only")
	codeOnlySHA := runGit(t, dir, "rev-parse", "HEAD")

	gitFn := func(ctx context.Context, d string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", d}, args...)...)
		out, err := cmd.Output()
		return string(out), err
	}
	refusal, err := ValidateRequestForCandidate(ctx, dir, storePath, featID, "design", dir, baseSHA, codeOnlySHA, gitFn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(refusal, RequestRoadmapRefusal) {
		t.Fatalf("expected %s refusal, got %q", RequestRoadmapRefusal, refusal)
	}

	// Candidate that attaches to docs/tillr/roadmap.md passes.
	if err := os.WriteFile(filepath.Join(dir, "docs/tillr/roadmap.md"), []byte("# Roadmap\n\n## M1: Core\n- Feature X\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "docs/tillr/roadmap.md")
	runGit(t, dir, "commit", "-m", "docs: attach feature X to roadmap")
	withRoadmapSHA := runGit(t, dir, "rev-parse", "HEAD")

	refusal, err = ValidateRequestForCandidate(ctx, dir, storePath, featID, "design", dir, baseSHA, withRoadmapSHA, gitFn)
	if err != nil {
		t.Fatal(err)
	}
	if refusal != "" {
		t.Fatalf("expected no refusal when roadmap touched, got %q", refusal)
	}

	// If classify recorded doc-only WritePaths, ValidateRequestForCandidate does not require roadmap.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		payload, _ := json.Marshal(boundary.DeliveryDecision{
			Kind:       "repo",
			WritePaths: []string{"docs/design/existing.md"},
		})
		_, err := tx.Append(event.Event{
			At:         time.Now(),
			Kind:       boundary.DeliveryDecisionKind,
			ObjectType: "item",
			ObjectID:   &featID,
			Payload:    payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refusal, err = ValidateRequestForCandidate(ctx, dir, storePath, featID, "design", dir, baseSHA, codeOnlySHA, gitFn)
	if err != nil {
		t.Fatal(err)
	}
	if refusal != "" {
		t.Fatalf("expected no refusal for doc-only write_paths, got %q", refusal)
	}

	// RequestLandingContext for a promoted request returns Principle-Zero promotion context
	// and saved request words, while a non-promoted request returns only the words suffix.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		payload, _ := json.Marshal(boundary.DeliveryDecision{
			Kind:       "repo",
			WritePaths: []string{"tools/gate/checks/go-shard-helpers-test.json"},
		})
		_, err := tx.Append(event.Event{
			At:         time.Now(),
			Kind:       boundary.DeliveryDecisionKind,
			ObjectType: "item",
			ObjectID:   &featID,
			Payload:    payload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	itemText, suffix, err := RequestLandingContext(ctx, dir, storePath, featID, "design")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(itemText, "Principle Zero") || !strings.Contains(itemText, "docs/tillr/roadmap.md") {
		t.Fatalf("expected Principle-Zero landing context, got %q", itemText)
	}
	if !strings.Contains(suffix, "## Saved request words (verbatim;") {
		t.Fatalf("expected saved request words suffix, got %q", suffix)
	}

	mechItemText, mechSuffix, err := RequestLandingContext(ctx, dir, storePath, mechID, "design")
	if err != nil {
		t.Fatal(err)
	}
	if mechItemText != "" {
		t.Fatalf("expected empty itemText for non-promoted request, got %q", mechItemText)
	}
	if !strings.Contains(mechSuffix, "## Saved request words (verbatim;") {
		t.Fatalf("expected saved request words suffix for mechanic request, got %q", mechSuffix)
	}

	nonReqText, nonReqSuffix, err := RequestLandingContext(ctx, dir, storePath, "item-nonexistent", "design")
	if err != nil {
		t.Fatal(err)
	}
	if nonReqText != "" || nonReqSuffix != "" {
		t.Fatalf("expected empty context for non-request item, got (%q, %q)", nonReqText, nonReqSuffix)
	}

	// Empty seat falls back to items.seat consistently for both ValidateRequestForCandidate
	// and RequestLandingContext.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat = 'design' WHERE item_id = ?`, featID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refusal, err = ValidateRequestForCandidate(ctx, dir, storePath, featID, "", dir, baseSHA, codeOnlySHA, gitFn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(refusal, RequestRoadmapRefusal) {
		t.Fatalf("expected %s refusal with empty seat fallback, got %q", RequestRoadmapRefusal, refusal)
	}
	emptySeatText, emptySeatSuffix, err := RequestLandingContext(ctx, dir, storePath, featID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(emptySeatText, "Principle Zero") || !strings.Contains(emptySeatSuffix, "## Saved request words (verbatim;") {
		t.Fatalf("expected Principle-Zero landing context with empty seat fallback, got (%q, %q)", emptySeatText, emptySeatSuffix)
	}
}

func TestScopePromotedRequestCriteria(t *testing.T) {
	fixed := []Criterion{
		{CriterionID: "c1", Text: "Fixed 1"},
		{CriterionID: "c2", Text: "Fixed 2"},
		{CriterionID: "c3", Text: "Fixed 3"},
		{CriterionID: "c4", Text: "Fixed 4"},
	}
	active, deferred := ScopePromotedRequestCriteria(fixed)
	if len(active) != 4 || len(deferred) != 0 {
		t.Fatalf("fixed only: active=%d deferred=%d, want 4, 0", len(active), len(deferred))
	}
	if note := FormatDeferredRequestCriteria(deferred); note != "" {
		t.Fatalf("expected empty note for no deferred criteria, got %q", note)
	}

	withCustom := append(append([]Criterion(nil), fixed...),
		Criterion{CriterionID: "c5", Text: "CLI supports --json flag"},
		Criterion{CriterionID: "c6", Text: "Unit tests cover --json output"},
		Criterion{CriterionID: "c7", Text: "goldfish check passes"},
	)
	active, deferred = ScopePromotedRequestCriteria(withCustom)
	if len(active) != 4 || len(deferred) != 3 {
		t.Fatalf("with custom: active=%d deferred=%d, want 4, 3", len(active), len(deferred))
	}
	for i, wantID := range []string{"c1", "c2", "c3", "c4"} {
		if active[i].CriterionID != wantID {
			t.Fatalf("active[%d].CriterionID = %q, want %q", i, active[i].CriterionID, wantID)
		}
	}
	for i, wantID := range []string{"c5", "c6", "c7"} {
		if deferred[i].CriterionID != wantID {
			t.Fatalf("deferred[%d].CriterionID = %q, want %q", i, deferred[i].CriterionID, wantID)
		}
	}
	note := FormatDeferredRequestCriteria(deferred)
	for _, want := range []string{
		"Deferred implementation criteria",
		"follow-on implementation slices",
		"cannot-judge",
		"- **c5:** CLI supports --json flag",
		"- **c6:** Unit tests cover --json output",
		"- **c7:** goldfish check passes",
	} {
		if !strings.Contains(note, want) {
			t.Fatalf("deferred note missing %q:\n%s", want, note)
		}
	}
}

// TestValidateRequestRoadmapMatchesExistingMilestone covers the Principle-Zero roadmap
// attachment check: a code-only candidate passes when the base roadmap already names the
// request, and is still refused when no configured roadmap line names it.
func TestValidateRequestRoadmapMatchesExistingMilestone(t *testing.T) {
	ctx := context.Background()
	gitFn := func(ctx context.Context, d string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", d}, args...)...)
		out, err := cmd.Output()
		return string(out), err
	}
	cases := []struct {
		name        string
		roadmapBody string
		wantRefusal bool
	}{
		{
			name:        "base roadmap names the request title",
			roadmapBody: "# Roadmap\n\n## M1: Core\n- **Add feature Y** with `--json` output\n",
		},
		{
			name:        "base roadmap names only a different request",
			roadmapBody: "# Roadmap\n\n## M1: Core\n- Add feature Z\n",
			wantRefusal: true,
		},
		{
			name:        "base roadmap is empty",
			roadmapBody: "# Roadmap\n",
			wantRefusal: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runGit(t, dir, "init", "-b", "main")
			runGit(t, dir, "config", "user.name", "Test User")
			runGit(t, dir, "config", "user.email", "test@example.com")
			if err := os.MkdirAll(filepath.Join(dir, "docs/tillr"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[sync]\nroadmaps = [\"docs/tillr/roadmap.md\"]\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "docs/tillr/roadmap.md"), []byte(tc.roadmapBody), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, dir, "add", ".")
			runGit(t, dir, "commit", "-m", "init")
			baseSHA := runGit(t, dir, "rev-parse", "HEAD")

			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc y() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, dir, "add", "main.go")
			runGit(t, dir, "commit", "-m", "feat: code only")
			codeOnlySHA := runGit(t, dir, "rev-parse", "HEAD")

			storePath := filepath.Join(t.TempDir(), "state.db")
			s, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte("Add feature Y.\n"),
					Title:       "Add feature Y",
					Seat:        "build",
					Destination: item.Destination{To: "last"},
					At:          time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
					By:          "owner",
					Via:         "cli",
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var itemID string
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT item_id FROM items WHERE title = 'Add feature Y'`).Scan(&itemID)
			}); err != nil {
				t.Fatal(err)
			}

			refusal, err := ValidateRequestForCandidate(ctx, dir, storePath, itemID, "design", dir, baseSHA, codeOnlySHA, gitFn)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantRefusal {
				if !strings.HasPrefix(refusal, RequestRoadmapRefusal) {
					t.Fatalf("expected %s refusal, got %q", RequestRoadmapRefusal, refusal)
				}
				return
			}
			if refusal != "" {
				t.Fatalf("expected no refusal when base roadmap names the request, got %q", refusal)
			}
		})
	}
}

func TestRoadmapTokens(t *testing.T) {
	got := roadmapTokens("- **Principle-Zero `request-roadmap-missing`   false refusal**")
	want := []string{"principle", "zero", "request", "roadmap", "missing", "false", "refusal"}
	if !slices.Equal(got, want) {
		t.Fatalf("roadmapTokens() = %q, want %q", got, want)
	}
	if got := roadmapTokens("- [Add feature Y](../design/y.md)"); !slices.Equal(got, []string{"add", "feature", "y"}) {
		t.Fatalf("roadmapTokens(link) = %q, want [add feature y]", got)
	}
}

// TestRoadmapAttachesTitleMatching covers which roadmap lines attach a Principle-Zero request
// title: whole-token matches on roadmap entry lines only, and never weak or prefix-only titles.
func TestRoadmapAttachesTitleMatching(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		title   string
		roadmap string
		want    bool
	}{
		{name: "short punctuation title", title: "-", roadmap: "# Roadmap\n- -\n"},
		{name: "short one-word title UI", title: "UI", roadmap: "# Roadmap\n- UI\n"},
		{name: "short one-word title Add", title: "Add", roadmap: "# Roadmap\n- Add\n"},
		{name: "mid-word prefix collision", title: "Add feature Y", roadmap: "# Roadmap\n- Add feature Year-round support\n"},
		{name: "title only in YAML frontmatter", title: "Add feature Y", roadmap: "---\ntitle: Add feature Y\n---\n# Roadmap\n"},
		{name: "title only in intro prose", title: "Add feature Y", roadmap: "# Roadmap\n\nWe will Add feature Y soon.\n"},
		{name: "title only in fenced code block", title: "Add feature Y", roadmap: "# Roadmap\n```\n- Add feature Y\n```\n"},
		{name: "table row names the title", title: "Add feature Y", roadmap: "| Milestone | Item |\n| --- | --- |\n| **Add feature Y** | ship it |\n", want: true},
		{name: "linked list item names the title", title: "Add feature Y", roadmap: "# Roadmap\n- [Add feature Y](../design/y.md)\n", want: true},
		{name: "numbered list item names the title", title: "Add feature Y", roadmap: "# Roadmap\n1. Add feature Y with `--json`\n", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gitFn := func(ctx context.Context, dir string, args ...string) (string, error) {
				if args[0] == "ls-tree" {
					return "listing", nil
				}
				return tc.roadmap, nil
			}
			got, err := roadmapAttachesTitle(ctx, gitFn, "", "base", []string{"docs/tillr/roadmap.md"}, tc.title)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("roadmapAttachesTitle(%q) = %v, want %v", tc.title, got, tc.want)
			}
		})
	}
}
