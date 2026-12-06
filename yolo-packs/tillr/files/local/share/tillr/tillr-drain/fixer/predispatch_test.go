package fixer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFixerNamedChecksAndSelectors(t *testing.T) {
	text := `the full gate is green at abcdef1 (red: go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestA, tillr-docs), and the next heavy run advances refs/tillr/green.
Disabled test: go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestA
Disabled test: go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestB`
	got := FixerNamedChecksAndSelectors(text)
	want := []string{
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestA",
		"tillr-docs",
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestB",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("FixerNamedChecksAndSelectors = %v, want %v", got, want)
	}
}

func TestNarrowFixerCriteriaRed(t *testing.T) {
	in := "the full gate is green at abc1234 (red: TestA, TestB, TestC), and the next heavy run advances refs/tillr/green"
	got := NarrowFixerCriteriaRed(in, []string{"TestB"})
	want := "the full gate is green at abc1234 (red: TestB), and the next heavy run advances refs/tillr/green"
	if got != want {
		t.Fatalf("NarrowFixerCriteriaRed = %q, want %q", got, want)
	}
}

func TestExtractShortSHAFromFixer(t *testing.T) {
	if got := ExtractShortSHAFromFixer("fixer-main-0123456789ab-abcdef", ""); got != "0123456789ab" {
		t.Fatalf("ExtractShortSHAFromFixer scoped = %q", got)
	}
	if got := ExtractShortSHAFromFixer("repair-disabled-fedcba987654", ""); got != "fedcba987654" {
		t.Fatalf("ExtractShortSHAFromFixer disabled = %q", got)
	}
	if got := ExtractShortSHAFromFixer("other", "the full gate is green at deadbee (red: unit)"); got != "deadbee" {
		t.Fatalf("ExtractShortSHAFromFixer text = %q", got)
	}
}

func TestIsGoCompileError(t *testing.T) {
	if !IsGoCompileError("# example.com/pkg\nfoo.go:10:2: undefined: bar\nFAIL\texample.com/pkg [build failed]", nil) {
		t.Fatal("expected build failed to be classified as compile error")
	}
	if IsGoCompileError("", errors.New("context deadline exceeded")) {
		t.Fatal("expected context deadline exceeded NOT to be classified as compile error")
	}
	if IsGoCompileError("", errors.New("watchdog: command stalled")) {
		t.Fatal("expected watchdog stall NOT to be classified as compile error")
	}
}

func TestNonGoReadsDisjointAndTouchingCommits(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		out, err := RawGit(ctx, root, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")

	if err := os.MkdirAll(filepath.Join(root, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain", "drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "gate", "checks", "tillr-docs.json"), []byte(`{"id":"tillr-docs","reads":["docs/"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-drain", "drain", "x.go"), []byte("package drain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	sha1 := runGit("rev-parse", "HEAD")

	// Commit 2 touches only tools/tillr-drain/drain/x.go (disjoint from docs/)
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-drain", "drain", "x.go"), []byte("package drain\n// v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "tools/tillr-drain/drain/x.go")
	runGit("commit", "-m", "fix(drain): update x")
	sha2 := runGit("rev-parse", "HEAD")

	disjoint, err := NonGoReadsDisjoint(ctx, root, sha1, sha2, "tillr-docs")
	if err != nil {
		t.Fatalf("NonGoReadsDisjoint(sha1..sha2): %v", err)
	}
	if !disjoint {
		t.Fatal("expected sha1..sha2 to be disjoint from tillr-docs reads=[docs/]")
	}

	touching := TouchingCommitsInRange(ctx, root, sha1, sha2, []string{"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestX"})
	if len(touching) != 1 || !strings.Contains(touching[0], "fix(drain): update x") {
		t.Fatalf("TouchingCommitsInRange = %v, want commit touching drain", touching)
	}

	// Commit 3 touches docs/a.md (overlaps docs/)
	if err := os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte("hello v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "docs/a.md")
	runGit("commit", "-m", "docs: update a")
	sha3 := runGit("rev-parse", "HEAD")

	disjoint, err = NonGoReadsDisjoint(ctx, root, sha1, sha3, "tillr-docs")
	if err != nil {
		t.Fatalf("NonGoReadsDisjoint(sha1..sha3): %v", err)
	}
	if disjoint {
		t.Fatal("expected sha1..sha3 NOT to be disjoint from tillr-docs reads=[docs/]")
	}
}
