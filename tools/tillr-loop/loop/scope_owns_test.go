package loop

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseArgsKeepsEveryScopeOwnsAndSharedPath(t *testing.T) {
	t.Parallel()
	var out, errBuf strings.Builder
	parsed, handled, code := parseArgs("land", []string{
		"--item", "item-a", "--lane", "lane-1", "--run", "run-1", "--worktree", "/wt",
		"--base", "1111", "--head", "2222",
		"--scope-owns", "tools/alpha/**", "--scope-owns=docs/alpha/",
		"--shared-path", "go.mod",
	}, &out, &errBuf)
	if handled || code != ExitPass {
		t.Fatalf("parseArgs handled=%v code=%d stderr=%q", handled, code, errBuf.String())
	}
	if !slices.Equal(parsed.scopeOwns, []string{"tools/alpha/**", "docs/alpha/"}) {
		t.Fatalf("scopeOwns = %q, want both globs in order", parsed.scopeOwns)
	}
	if !slices.Equal(parsed.sharedPaths, []string{"go.mod"}) {
		t.Fatalf("sharedPaths = %q, want [go.mod]", parsed.sharedPaths)
	}
}

func TestLandForwardsScopeOwnsAndSharedPathsToTillrLandPass(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	ctx := Ctx{
		Item: "item-a", Run: "run-1", Store: "/s/state.db", Root: "/repo",
		Base: "1111", Head: "2222", Now: "2026-01-01T00:00:00Z",
		WorkDir: workDir, BaseRef: "main", LandBin: "/bin/tillr-land",
		ScopeOwns:   []string{"tools/alpha/**", "docs/alpha/"},
		SharedPaths: []string{"go.mod"},
	}
	if err := os.MkdirAll(ctx.runDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctx.verdictRecord(), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps, err := composeLand(ctx, true)
	if err != nil {
		t.Fatalf("composeLand: %v", err)
	}
	if len(steps) != 1 {
		t.Fatalf("composeLand steps = %d, want 1", len(steps))
	}
	want := []string{"--scope-owns", "tools/alpha/**", "--scope-owns", "docs/alpha/", "--shared-path", "go.mod"}
	argv := steps[0].Argv
	if got := argv[len(argv)-len(want):]; !slices.Equal(got, want) {
		t.Fatalf("land argv tail = %q, want %q (argv %q)", got, want, argv)
	}
	if argv[1] != "pass" || filepath.Base(argv[0]) != "tillr-land" {
		t.Fatalf("land argv = %q, want tillr-land pass", argv)
	}
}

func TestLandWithoutScopeForwardsNoScopeFlags(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	ctx := Ctx{Item: "item-a", Run: "run-1", Store: "/s/state.db", Root: "/repo", Base: "1111", Head: "2222",
		Now: "2026-01-01T00:00:00Z", WorkDir: workDir, BaseRef: "main", LandBin: "/bin/tillr-land"}
	if err := os.MkdirAll(ctx.runDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctx.verdictRecord(), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps, err := composeLand(ctx, true)
	if err != nil {
		t.Fatalf("composeLand: %v", err)
	}
	if joined := strings.Join(steps[0].Argv, " "); strings.Contains(joined, "--scope-owns") || strings.Contains(joined, "--shared-path") {
		t.Fatalf("unscoped land argv forwards scope flags: %s", joined)
	}
}
