package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr/definition"
)

// ownerQuestionScopeRepo builds a throwaway repository whose .tillr.toml configures the
// given [sync] block, and returns its root.
func ownerQuestionScopeRepo(t *testing.T, syncBlock string) string {
	t.Helper()
	root := t.TempDir()
	gitIn := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(clearGitRepoEnv(os.Environ()),
			"GIT_AUTHOR_NAME=tillr", "GIT_AUTHOR_EMAIL=tillr@example.invalid",
			"GIT_COMMITTER_NAME=tillr", "GIT_COMMITTER_EMAIL=tillr@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitIn("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(syncBlock), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn("add", ".tillr.toml")
	gitIn("commit", "-qm", "chore: config")
	return root
}

// A monorepo's configured design_dirs and roadmaps are document paths under the built-in
// git-lean charter, so an owner-question commit inside them is not a non-document change.
func TestConfiguredDefinitionAcceptsDesignDirsAndRoadmaps(t *testing.T) {
	root := ownerQuestionScopeRepo(t, "[sync]\ndesign_dirs = [\"wharf/docs/design/\"]\nroadmaps = [\"wharf/docs/roadmap.md\"]\n")
	l := &Loop{cfg: LoopConfig{Root: root}}
	def, err := l.configuredDefinition(context.Background())
	if err != nil {
		t.Fatalf("configuredDefinition: %v", err)
	}
	if def.Name != definition.GitLeanName {
		t.Fatalf("name = %q, want git-lean", def.Name)
	}
	for _, p := range []string{"wharf/docs/design/owner-q.md", "wharf/docs/design/nested/q.md", "wharf/docs/roadmap.md"} {
		if !def.MatchesDocumentPath(p) {
			t.Errorf("%s not a document path: %v", p, def.DocumentPaths)
		}
	}
	for _, p := range []string{"wharf/src/main.go", "wharf/docs/design/q.txt", "wharf/docs/other.md"} {
		if def.MatchesDocumentPath(p) {
			t.Errorf("%s wrongly a document path: %v", p, def.DocumentPaths)
		}
	}
}

// A conflict-answer split in a configured monorepo design directory must have an early
// cut even when the embedded charter itself does not name that nested document prefix.
func TestConflictAnswerEarlyCutUsesConfiguredDesignDirs(t *testing.T) {
	root := ownerQuestionScopeRepo(t, "[sync]\ndesign_dirs = [\"mangle/docs/design/\"]\n")
	laneRoot := t.TempDir()
	l := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}
	lane := "lane-conflict-answer"
	target := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn := func(dir string, args ...string) string {
		t.Helper()
		full := append([]string{"-C", dir, "-c", "user.name=tillr", "-c", "user.email=tillr@example.invalid"}, args...)
		out, err := exec.Command("git", full...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	base := gitIn(root, "rev-parse", "HEAD")
	gitIn(root, "worktree", "add", "--detach", target, base)
	t.Cleanup(func() { _ = exec.Command("git", "-C", root, "worktree", "remove", "--force", target).Run() })
	for _, rel := range []string{
		"mangle/docs/design/database-engines.md",
		"mangle/docs/design/database-engines-plan.md",
	} {
		path := filepath.Join(target, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# Split design\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(target, "add", "mangle/docs/design/database-engines.md", "mangle/docs/design/database-engines-plan.md")
	gitIn(target, "commit", "-qm", "docs: split database engines work")
	head := gitIn(target, "rev-parse", "HEAD")

	paths, ok := l.earlyCutPaths(context.Background(), bgactors.EarlyCutRequest{
		ItemID: "item-database-engines", LaneID: lane, BranchHead: head, TriggerBase: base,
	})
	if !ok {
		t.Fatal("configured design split did not produce an early cut")
	}
	want := "mangle/docs/design/database-engines-plan.md,mangle/docs/design/database-engines.md"
	if got := strings.Join(paths, ","); got != want {
		t.Fatalf("early cut paths = %q, want %q", got, want)
	}
}

// A custom declaration named git-lean keeps its own narrower document_paths: the configured
// sync paths are added only to the built-in charter.
func TestCustomGitLeanDeclarationKeepsItsDocumentBoundary(t *testing.T) {
	root := ownerQuestionScopeRepo(t, "[sync]\ndesign_dirs = [\"wharf/docs/design/\"]\nroadmaps = [\"wharf/docs/roadmap.md\"]\n")
	l := &Loop{cfg: LoopConfig{Root: root}}
	custom, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	custom.DocumentPaths = []string{"docs/**/*.md"}
	if isBuiltinGitLean(custom) {
		t.Fatal("custom git-lean declaration classified as built-in")
	}
	def, err := l.withSyncDocumentPaths(custom)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.DocumentPaths) != 1 || def.DocumentPaths[0] != "docs/**/*.md" {
		t.Fatalf("custom document_paths widened to %v", def.DocumentPaths)
	}
	for _, p := range []string{"wharf/docs/design/owner-q.md", "wharf/docs/roadmap.md"} {
		if def.MatchesDocumentPath(p) {
			t.Errorf("%s wrongly a document path of the custom charter: %v", p, def.DocumentPaths)
		}
	}
}

// The production owner-question check (ownerQuestionDefinition then findCommittedOwnerQuestion)
// accepts a question committed inside a configured design directory or roadmap, and still
// names a non-document change made in the same range.
func TestOwnerQuestionCommitInConfiguredPathsIsDocumentPath(t *testing.T) {
	root := ownerQuestionScopeRepo(t, "[sync]\ndesign_dirs = [\"wharf/docs/design/\"]\nroadmaps = [\"wharf/docs/roadmap.md\"]\n")
	l := &Loop{cfg: LoopConfig{Root: root}}
	ctx := context.Background()
	def, err := l.ownerQuestionDefinition(ctx, Decision{})
	if err != nil {
		t.Fatal(err)
	}
	gitIn := func(args ...string) string {
		t.Helper()
		full := append([]string{"-C", root, "-c", "user.name=tillr", "-c", "user.email=tillr@example.invalid"}, args...)
		out, err := exec.Command("git", full...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := gitIn("rev-parse", "HEAD")
	question := "# Q\n\n<!-- vantage: question id=\"OQ-W1\" -->\n"
	write("wharf/docs/design/owner-q.md", question)
	gitIn("add", "wharf/docs/design/owner-q.md")
	gitIn("commit", "-qm", "docs: owner question")
	head := gitIn("rev-parse", "HEAD")
	qFile, qID, _, nonDoc, err := l.findCommittedOwnerQuestion(ctx, root, base, head, def)
	if err != nil {
		t.Fatal(err)
	}
	if qFile != "wharf/docs/design/owner-q.md" || qID != "OQ-W1" || len(nonDoc) != 0 {
		t.Fatalf("design-dir question = file %q id %q non-doc %v; want no non-document change", qFile, qID, nonDoc)
	}

	roadmapBase := head
	write("wharf/docs/roadmap.md", "# Roadmap\n\n"+strings.TrimPrefix(question, "# Q\n\n"))
	gitIn("add", "wharf/docs/roadmap.md")
	gitIn("commit", "-qm", "docs: roadmap question")
	roadmapHead := gitIn("rev-parse", "HEAD")
	_, _, _, nonDoc, err = l.findCommittedOwnerQuestion(ctx, root, roadmapBase, roadmapHead, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(nonDoc) != 0 {
		t.Fatalf("roadmap question non-document change = %v, want none", nonDoc)
	}

	write("wharf/src/main.go", "package main\n")
	gitIn("add", "wharf/src/main.go")
	gitIn("commit", "-qm", "chore: code")
	_, _, _, nonDoc, err = l.findCommittedOwnerQuestion(ctx, root, roadmapHead, gitIn("rev-parse", "HEAD"), def)
	if err != nil {
		t.Fatal(err)
	}
	if len(nonDoc) != 1 || nonDoc[0] != "wharf/src/main.go" {
		t.Fatalf("non-document change = %v, want wharf/src/main.go", nonDoc)
	}
}

// A configured name with glob metacharacters matches itself literally: "wharf[1]" is a
// directory named wharf[1], not the character class matching "wharf1".
func TestConfiguredDefinitionEscapesGlobMetacharacters(t *testing.T) {
	root := ownerQuestionScopeRepo(t, "[sync]\ndesign_dirs = [\"wharf[1]/docs/design/\"]\nroadmaps = [\"wharf[1]/docs/roadmap.md\"]\n")
	l := &Loop{cfg: LoopConfig{Root: root}}
	def, err := l.configuredDefinition(context.Background())
	if err != nil {
		t.Fatalf("configuredDefinition: %v", err)
	}
	for _, p := range []string{"wharf[1]/docs/design/q.md", "wharf[1]/docs/roadmap.md"} {
		if !def.MatchesDocumentPath(p) {
			t.Errorf("%s not a document path: %v", p, def.DocumentPaths)
		}
	}
	for _, p := range []string{"wharf1/docs/design/q.md", "wharf1/docs/roadmap.md", "wharfa/docs/roadmap.md"} {
		if def.MatchesDocumentPath(p) {
			t.Errorf("%s wrongly a document path (glob matched): %v", p, def.DocumentPaths)
		}
	}
}
