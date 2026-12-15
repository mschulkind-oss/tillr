package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/scopelock"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// scopeOwnsRepo commits a base trunk and one candidate branch that changes the given paths.
func scopeOwnsRepo(t *testing.T, changed ...string) (*Loop, Candidate) {
	t.Helper()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	writeForkFile(t, filepath.Join(root, "base.txt"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base trunk")
	base := runGit(t, root, "rev-parse", "HEAD")
	laneRoot := filepath.Join(root, ".tillr", "lanes")
	worktree := filepath.Join(laneRoot, "lane-1", "worktree")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("creating lane dir: %v", err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane-1", worktree, base)
	for _, path := range changed {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(worktree, path)), 0o755); err != nil {
			t.Fatalf("creating dir for %s: %v", path, err)
		}
		writeForkFile(t, filepath.Join(worktree, path), "change\n")
	}
	runGit(t, worktree, "add", ".")
	runGit(t, worktree, "commit", "-qm", "candidate")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}
	return loop, Candidate{ItemID: "item-a", LaneID: "lane-1", RunID: "run-1", Worktree: worktree, BaseSHA: base, HeadSHA: head}
}

func TestScopeOwnsFenceRefusesPathOutsideOwns(t *testing.T) {
	t.Parallel()
	loop, cand := scopeOwnsRepo(t, "tools/alpha/a.go", "other/x.txt")
	loop.cfg.PostLanding.Scope = settings.Scope{Owns: []string{"tools/alpha/**"}, OwnsSet: true}
	detail, err := loop.scopeOwnsViolation(context.Background(), cand)
	if err != nil {
		t.Fatalf("scopeOwnsViolation: %v", err)
	}
	if !strings.HasPrefix(detail, ScopeEscape) || !strings.Contains(detail, "other/x.txt") || strings.Contains(detail, "tools/alpha/a.go") {
		t.Fatalf("detail = %q, want ScopeEscape naming only other/x.txt", detail)
	}
	if !strings.Contains(detail, "tools/alpha/**") {
		t.Fatalf("detail %q does not name the active owns", detail)
	}
	escape, escaped, err := loop.changeFenceEscapeAt(context.Background(), cand, "", false)
	if err != nil {
		t.Fatalf("changeFenceEscapeAt: %v", err)
	}
	if !strings.HasPrefix(escape, ScopeEscape) || len(escaped) != 0 {
		t.Fatalf("changeFenceEscapeAt = %q %v, want ScopeEscape with no piece paths", escape, escaped)
	}
}

// seedSharedPathsStore opens a store whose item-a row holds shared_paths ["go.mod"] and
// answers its path.
func seedSharedPathsStore(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,shared_paths) VALUES('item-a','Work','in-queue',1,?)`, `["go.mod"]`)
		return err
	}); err != nil {
		t.Fatalf("seeding item-a: %v", err)
	}
	return storePath
}

func TestScopeOwnsFenceAcceptsSharedPathsFromStore(t *testing.T) {
	t.Parallel()
	loop, cand := scopeOwnsRepo(t, "tools/alpha/a.go", "go.mod", "other/x.txt")
	loop.cfg.PostLanding.Scope = settings.Scope{Owns: []string{"tools/alpha/**"}, OwnsSet: true}
	loop.cfg.Store = seedSharedPathsStore(t)
	detail, err := loop.scopeOwnsViolation(context.Background(), cand)
	if err != nil {
		t.Fatalf("scopeOwnsViolation: %v", err)
	}
	if !strings.Contains(detail, "other/x.txt") || strings.Contains(detail, "go.mod") {
		t.Fatalf("detail = %q, want only other/x.txt escaped; go.mod is an item shared_path", detail)
	}
}

func TestScopeOwnsFenceAcceptsPathsInsideOwns(t *testing.T) {
	t.Parallel()
	loop, cand := scopeOwnsRepo(t, "tools/alpha/a.go", "tools/alpha/sub/b.go")
	loop.cfg.PostLanding.Scope = settings.Scope{Owns: []string{"tools/alpha/**"}, OwnsSet: true}
	detail, err := loop.scopeOwnsViolation(context.Background(), cand)
	if err != nil || detail != "" {
		t.Fatalf("in-scope candidate: detail=%q err=%v", detail, err)
	}
}

func TestScopeOwnsFenceUnscopedDrainHasNoBoundary(t *testing.T) {
	t.Parallel()
	loop, cand := scopeOwnsRepo(t, "other/x.txt")
	detail, err := loop.scopeOwnsViolation(context.Background(), cand)
	if err != nil || detail != "" {
		t.Fatalf("unscoped candidate: detail=%q err=%v", detail, err)
	}
}

func TestScopeOwnsLandArgsForwardsOwnsAndSharedPaths(t *testing.T) {
	t.Parallel()
	steps := &ProcessSteps{ScopeOwns: []string{"tools/alpha/**", "docs/alpha/"}}
	args, err := steps.landArgs(context.Background(), Candidate{ItemID: "item-a", BaseRef: "refs/heads/main"})
	if err != nil {
		t.Fatalf("landArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--scope-owns tools/alpha/** --scope-owns docs/alpha/") {
		t.Fatalf("landArgs = %q, want both --scope-owns forwarded", joined)
	}
	if strings.Contains(joined, "--shared-path") {
		t.Fatalf("landArgs = %q, want no shared paths without a store", joined)
	}
	steps.Store = seedSharedPathsStore(t)
	args, err = steps.landArgs(context.Background(), Candidate{ItemID: "item-a", BaseRef: "refs/heads/main"})
	if err != nil {
		t.Fatalf("landArgs with store: %v", err)
	}
	joined = strings.Join(args, " ")
	if !strings.Contains(joined, "--shared-path go.mod") || !strings.Contains(joined, "--scope-owns tools/alpha/**") {
		t.Fatalf("landArgs = %q, want --shared-path go.mod from the seeded store", joined)
	}
}

func TestScopeOwnsLandArgsUnscopedForwardsNothing(t *testing.T) {
	t.Parallel()
	steps := &ProcessSteps{}
	args, err := steps.landArgs(context.Background(), Candidate{ItemID: "item-a", BaseRef: "refs/heads/main"})
	if err != nil {
		t.Fatalf("landArgs: %v", err)
	}
	if strings.Contains(strings.Join(args, " "), "--scope-owns") {
		t.Fatalf("unscoped landArgs = %q", args)
	}
}

func TestScopeOwnsSetScopeOwnsReplacesOwns(t *testing.T) {
	t.Parallel()
	steps := &ProcessSteps{}
	steps.SetScopeOwns([]string{"tools/beta/**"})
	if got := steps.scopeOwns(); len(got) != 1 || got[0] != "tools/beta/**" {
		t.Fatalf("scopeOwns = %v", got)
	}
	steps.SetScopeOwns(nil)
	if got := steps.scopeOwns(); len(got) != 0 {
		t.Fatalf("cleared scopeOwns = %v", got)
	}
}

func TestScopeOwnsSharedPathsReadsItemRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,shared_paths) VALUES('item-a','Work','in-queue',1,?)`, `["go.mod"]`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-b','Plain','in-queue',1)`)
		return err
	}); err != nil {
		t.Fatalf("seeding items: %v", err)
	}
	if paths, err := itemSharedPaths(ctx, storePath, "item-a"); err != nil || len(paths) != 1 || paths[0] != "go.mod" {
		t.Fatalf("item-a shared_paths = %v err=%v, want [go.mod]", paths, err)
	}
	if paths, err := itemSharedPaths(ctx, storePath, "item-b"); err != nil || paths != nil {
		t.Fatalf("item-b shared_paths = %v err=%v, want none", paths, err)
	}
	if paths, err := itemSharedPaths(ctx, storePath, "absent"); err != nil || paths != nil {
		t.Fatalf("absent item shared_paths = %v err=%v, want none", paths, err)
	}
	if _, err := itemSharedPaths(ctx, filepath.Join(t.TempDir(), "missing.db"), "item-a"); err == nil {
		t.Fatal("a missing store answered shared_paths without an error")
	}
}

// scopeOwnsReloadFixture commits a repository whose [tools.alpha] profile owns tools/alpha/**,
// and a running loop that holds alpha's live lease under lockDir.
func scopeOwnsReloadFixture(t *testing.T) (l *Loop, git func(...string) string, lockDir string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	git = func(args ...string) string {
		t.Helper()
		out, err := actionCommand(ctx, root, "git", args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-b", TrunkRef)
	commitSettingsFile(t, root, git, "[tools.alpha]\nowns = [\"tools/alpha/**\"]\nroadmaps = [\"docs/alpha/roadmap.md\"]\n", "initial")
	l = &Loop{cfg: LoopConfig{Root: root, Store: filepath.Join(t.TempDir(), "store.db"), ToolName: "alpha", Now: time.Now, Report: &strings.Builder{}}}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	resolved, err := settings.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err = resolved.ResolveTool(l.cfg.ToolName); err != nil {
		t.Fatal(err)
	}
	l.cfg.PostLanding = resolved
	lockDir = t.TempDir()
	lock, err := scopelock.Acquire(lockDir, root, l.cfg.ToolName, resolved.Scope.Owns)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	l.cfg.ScopeLock = lock
	return l, git, lockDir
}

func TestScopeOwnsReloadKeepsToolAndReleasesNewOwns(t *testing.T) {
	ctx := context.Background()
	l, git, lockDir := scopeOwnsReloadFixture(t)
	tip := commitSettingsFile(t, l.cfg.Root, git,
		"[tools.alpha]\nowns = [\"tools/alpha/**\", \"docs/alpha/\"]\nroadmaps = [\"docs/alpha/roadmap-v2.md\"]\n",
		"widen alpha owns")

	l.reloadSettingsOnLanding(ctx, tip)

	wantOwns := []string{"tools/alpha/**", "docs/alpha/"}
	if got := l.scopeOwnsSettings(); !slices.Equal(got, wantOwns) {
		t.Fatalf("reloaded owns = %v, want %v", got, wantOwns)
	}
	if got := l.cfg.PostLanding.Sync.Roadmaps; !slices.Equal(got, []string{"docs/alpha/roadmap-v2.md"}) {
		t.Fatalf("reloaded roadmaps = %v: the reload did not resolve --tool alpha again", got)
	}
	body, err := os.ReadFile(scopelock.LeasePath(lockDir, l.cfg.Root, l.cfg.ToolName))
	if err != nil {
		t.Fatalf("reading the re-leased owns: %v", err)
	}
	var lease scopelock.Lease
	if err := json.Unmarshal(body, &lease); err != nil {
		t.Fatalf("lease payload is not JSON: %v", err)
	}
	if !slices.Equal(lease.Owns, wantOwns) || !l.cfg.ScopeLock.Held() {
		t.Fatalf("lease owns = %v held=%v, want %v held", lease.Owns, l.cfg.ScopeLock.Held(), wantOwns)
	}
	if reported := l.reported(); strings.Contains(reported, "conflicting lease") || strings.Contains(reported, "restart required") {
		t.Fatalf("clean scope reload reported a refusal:\n%s", reported)
	}
}

func TestScopeOwnsReloadOverlappingLeaseKeepsRunningLease(t *testing.T) {
	ctx := context.Background()
	l, git, lockDir := scopeOwnsReloadFixture(t)
	// A live drain of another tool holds docs/shared/**, which the landed owns would also claim.
	beta, err := scopelock.Acquire(lockDir, "/work/beta", "beta", []string{"docs/shared/**"})
	if err != nil {
		t.Fatal(err)
	}
	defer beta.Close()
	tip := commitSettingsFile(t, l.cfg.Root, git,
		"[tools.alpha]\nowns = [\"tools/alpha/**\", \"docs/shared/**\"]\nroadmaps = [\"docs/alpha/roadmap-v2.md\"]\n",
		"claim beta's shared docs")

	l.reloadSettingsOnLanding(ctx, tip)

	wantOwns := []string{"tools/alpha/**"}
	if got := l.scopeOwnsSettings(); !slices.Equal(got, wantOwns) {
		t.Fatalf("refused reload changed running owns to %v, want %v", got, wantOwns)
	}
	if got := l.cfg.PostLanding.Sync.Roadmaps; !slices.Equal(got, []string{"docs/alpha/roadmap.md"}) {
		t.Fatalf("refused reload changed running roadmaps to %v", got)
	}
	body, err := os.ReadFile(scopelock.LeasePath(lockDir, l.cfg.Root, l.cfg.ToolName))
	if err != nil {
		t.Fatalf("the running lease was dropped: %v", err)
	}
	var lease scopelock.Lease
	if err := json.Unmarshal(body, &lease); err != nil {
		t.Fatalf("lease payload is not JSON: %v", err)
	}
	if !slices.Equal(lease.Owns, wantOwns) || !l.cfg.ScopeLock.Held() {
		t.Fatalf("running lease owns = %v held=%v, want %v held", lease.Owns, l.cfg.ScopeLock.Held(), wantOwns)
	}
	if _, err := os.Stat(scopelock.LeasePath(lockDir, "/work/beta", "beta")); err != nil {
		t.Fatalf("the other drain's lease was reclaimed: %v", err)
	}
	reported := l.reported()
	if !strings.Contains(reported, "conflicting lease") || !strings.Contains(reported, "keeping running settings") {
		t.Fatalf("refused reload did not report the conflict:\n%s", reported)
	}
	if whyOut := readSettingsAlarms(t, l.cfg.Store); !strings.Contains(whyOut, alarms.SettingsDrift) || !strings.Contains(whyOut, "/work/beta") {
		t.Fatalf("refused reload raised no settings-drift alarm naming the conflicting lease:\n%s", whyOut)
	}
}
