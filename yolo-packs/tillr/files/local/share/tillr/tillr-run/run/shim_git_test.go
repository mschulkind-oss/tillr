package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsValidGitDirAndResolveGitCommonDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := canonicalPath(t.TempDir())
	repo := filepath.Join(base, "repo")
	mustMkdir(t, repo)
	gitIn(t, repo, "init", "-q", "-b", "main")
	mustWrite(t, filepath.Join(repo, "f.txt"), "hello\n", 0o644)
	gitIn(t, repo, "add", "f.txt")
	gitIn(t, repo, "commit", "-q", "-m", "init")

	common := filepath.Join(repo, ".git")
	if !isValidGitDir(common) {
		t.Fatalf("isValidGitDir(%q) = false, want true", common)
	}
	if got := resolveGitCommonDir(repo, "", nil); got != common {
		t.Fatalf("resolveGitCommonDir(repo) = %q, want %q", got, common)
	}

	// Linked worktree: .git is a file pointing to .git/worktrees/<name>, which holds HEAD and
	// commondir (no objects/ inside the worktree gitdir itself).
	wt := filepath.Join(base, "wt-linked")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "feat/wt", wt)
	wtGitDir := filepath.Join(common, "worktrees", "wt-linked")
	if !isValidGitDir(wtGitDir) {
		t.Fatalf("isValidGitDir(linked worktree gitdir %q) = false, want true", wtGitDir)
	}
	if got := resolveGitCommonDir(wt, "", nil); got != common {
		t.Fatalf("resolveGitCommonDir(linked worktree) = %q, want %q", got, common)
	}
	if got := resolveGitCommonDir(base, wtGitDir, nil); got != common {
		t.Fatalf("resolveGitCommonDir(explicit linked gitdir) = %q, want %q", got, common)
	}

	// Bare repository: HEAD + objects/ directly in dir.
	bare := filepath.Join(base, "bare.git")
	gitIn(t, base, "init", "-q", "--bare", bare)
	if !isValidGitDir(bare) {
		t.Fatalf("isValidGitDir(bare %q) = false, want true", bare)
	}
	if got := resolveGitCommonDir(bare, "", nil); got != bare {
		t.Fatalf("resolveGitCommonDir(bare) = %q, want %q", got, bare)
	}

	// Bogus directory with HEAD only (no objects/ or commondir).
	bogus := filepath.Join(base, "bogus")
	mustWrite(t, filepath.Join(bogus, "HEAD"), "ref: refs/heads/main\n", 0o644)
	if isValidGitDir(bogus) {
		t.Fatalf("isValidGitDir(bogus %q) = true, want false", bogus)
	}
	if got := resolveGitCommonDir(bogus, "", []string{"GIT_CEILING_DIRECTORIES=" + base}); got != "" {
		t.Fatalf("resolveGitCommonDir(bogus) = %q, want empty", got)
	}
}

func TestShimGitMultiCallSymlinkAndFastPath(t *testing.T) {
	r := newLaneRig(t)
	shimGit := filepath.Join(canonicalPath(r.scratch), "shims", "bin", "git")
	fi, err := os.Lstat(shimGit)
	if err != nil {
		t.Fatalf("Lstat(%q): %v", shimGit, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink to tillr-run (mode=%v)", shimGit, fi.Mode())
	}

	realGit, ok := shimResolveGit(filepath.Dir(shimGit))
	if !ok {
		t.Fatalf("shimResolveGit(%q) not found", filepath.Dir(shimGit))
	}

	const n = 20
	bareStart := time.Now()
	for i := 0; i < n; i++ {
		cmd := exec.Command(realGit, "--version")
		cmd.Env = r.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bare git --version #%d failed: %v\n%s", i, err, out)
		}
	}
	bareElapsed := time.Since(bareStart)

	shimStart := time.Now()
	for i := 0; i < n; i++ {
		cmd := exec.Command(shimGit, "--version")
		cmd.Env = r.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git --version #%d failed: %v\n%s", i, err, out)
		}
		if !strings.Contains(string(out), "git version") {
			t.Fatalf("unexpected git --version output: %q", out)
		}
	}
	shimElapsed := time.Since(shimStart)
	overheadPerCall := (shimElapsed - bareElapsed) / n
	t.Logf("bare=%v shim=%v overhead/call=%v", bareElapsed, shimElapsed, overheadPerCall)
	if overheadPerCall > 100*time.Millisecond {
		t.Fatalf("git shim overhead/call = %v (bare=%v, shim=%v), want <= 100ms", overheadPerCall, bareElapsed, shimElapsed)
	}
}

func TestResolveShimTillrRunBinRejectsAmbientAndShebang(t *testing.T) {
	dir := t.TempDir()
	shebang := filepath.Join(dir, "tillr-run")
	mustWrite(t, shebang, "#!/bin/sh\necho wrapper\n", 0o755)

	// Ambient TILLR_RUN_BIN must not leak when explicit and env omit it.
	t.Setenv("TILLR_RUN_BIN", internalTillrRunBin.Path(t))
	if got := resolveShimTillrRunBin("", []string{"PATH=/usr/bin:/bin"}); got != "" {
		t.Fatalf("resolveShimTillrRunBin leaked ambient TILLR_RUN_BIN: got %q, want empty", got)
	}

	// Shebang launchers must be rejected even when passed via env or PATH.
	if got := resolveShimTillrRunBin(shebang, []string{"PATH=" + dir}); got != "" {
		t.Fatalf("resolveShimTillrRunBin accepted explicit shebang %q: got %q", shebang, got)
	}
	if got := resolveShimTillrRunBin("", []string{"TILLR_RUN_BIN=" + shebang, "PATH=" + dir}); got != "" {
		t.Fatalf("resolveShimTillrRunBin accepted env shebang %q: got %q", shebang, got)
	}
	if got := resolveShimTillrRunBin("", []string{"PATH=" + dir}); got != "" {
		t.Fatalf("resolveShimTillrRunBin accepted PATH shebang %q: got %q", shebang, got)
	}

	// Compiled multi-call binary is accepted when explicitly passed, via TILLR_RUN_BIN, or via PATH.
	bin := internalTillrRunBin.Path(t)
	if got := resolveShimTillrRunBin(bin, []string{"PATH=/usr/bin:/bin"}); got != bin {
		t.Fatalf("resolveShimTillrRunBin(compiled) = %q, want %q", got, bin)
	}
	if got := resolveShimTillrRunBin("", []string{"TILLR_RUN_BIN=" + bin, "PATH=/usr/bin:/bin"}); got != bin {
		t.Fatalf("resolveShimTillrRunBin(env compiled) = %q, want %q", got, bin)
	}
	binDir := t.TempDir()
	pathBin := filepath.Join(binDir, "tillr-run")
	if err := os.Symlink(bin, pathBin); err != nil {
		t.Fatal(err)
	}
	if got := resolveShimTillrRunBin("", []string{"PATH=" + binDir + ":/usr/bin:/bin"}); got != pathBin {
		t.Fatalf("resolveShimTillrRunBin(PATH compiled) = %q, want %q", got, pathBin)
	}

	// Compiled non-multicall binary (e.g. a stub or older tillr-run without git dispatch)
	// must be rejected via explicit, TILLR_RUN_BIN, and PATH.
	nonMulticall, err := exec.LookPath("true")
	if err != nil {
		t.Fatalf("look up non-multicall binary: %v", err)
	}
	if isShebangScript(nonMulticall) {
		t.Fatalf("expected compiled non-multicall binary, got shebang script %q", nonMulticall)
	}
	if got := resolveShimTillrRunBin(nonMulticall, []string{"PATH=/usr/bin:/bin"}); got != "" {
		t.Fatalf("resolveShimTillrRunBin(explicit non-multicall) = %q, want empty", got)
	}
	if got := resolveShimTillrRunBin("", []string{"TILLR_RUN_BIN=" + nonMulticall, "PATH=/usr/bin:/bin"}); got != "" {
		t.Fatalf("resolveShimTillrRunBin(env non-multicall) = %q, want empty", got)
	}
	badPathDir := t.TempDir()
	badPathBin := filepath.Join(badPathDir, "tillr-run")
	if err := os.Symlink(nonMulticall, badPathBin); err != nil {
		t.Fatal(err)
	}
	if got := resolveShimTillrRunBin("", []string{"PATH=" + badPathDir + ":/usr/bin:/bin"}); got != "" {
		t.Fatalf("resolveShimTillrRunBin(PATH non-multicall) = %q, want empty", got)
	}
}

func TestShimGitPathInvocationPinsConfigEnvWithoutShimVars(t *testing.T) {
	r := newLaneRig(t)
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir:  r.scratch,
		RepoRoot:    r.root,
		LaneRoot:    filepath.Join(r.root, ".tillr", "lanes"),
		TargetDir:   r.lane1,
		OutputDir:   r.outputs,
		StoreDir:    filepath.Dir(r.store),
		LaneBranch:  "tillr/lane-01",
		ExecID:      "exec-path-pin",
		WorkDir:     r.lane1,
		GitLanding:  true,
		Access:      AccessReadOnly,
		NodeID:      "classify",
		Seat:        "scout",
		TillrRunBin: internalTillrRunBin.Path(t),
	}, append(withoutEnv(r.env, "PATH"), "PATH="+filepath.Join(r.scratch, "base-bin")+":"+os.Getenv("PATH")))
	if err != nil {
		t.Fatal(err)
	}

	// Strip TILLR_SHIM_* and pass bare "git" as argv[0] so the shim must locate config.env from PATH.
	shimGit := filepath.Join(canonicalPath(r.scratch), "shims", "bin", "git")
	stripped := withoutEnv(withoutEnv(withoutEnv(env, "TILLR_SHIM_DIR"), "TILLR_SHIM_BIN"), "TILLR_SHIM_CONFIG")
	cmd := &exec.Cmd{
		Path: shimGit,
		Args: []string{"git", "commit", "--allow-empty", "-m", "nope"},
		Dir:  r.lane1,
		Env:  stripped,
	}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "read-only") || !strings.Contains(string(out), "classify") {
		t.Fatalf("expected read-only refusal via PATH without TILLR_SHIM_*, got err=%v out=%q", err, out)
	}
}

// With no live repository pinned, the hooks-bypass rule applies everywhere except a fixture repository
// under $TMPDIR: its cwd (or -C target) and any git directory it names must sit there. A read-only
// ls-remote is exempt either way; a --git-dir outside $TMPDIR keeps the rule in force.
func TestShimGitHooksScopeWithoutLiveRepoSparesTMPDIRFixtures(t *testing.T) {
	tmp := canonicalPath(t.TempDir())
	t.Setenv("TMPDIR", tmp)
	fixture := filepath.Join(tmp, "fx")
	mustMkdir(t, fixture)
	elsewhere := canonicalPath(t.TempDir())
	elsewhere = filepath.Join(elsewhere, "not-tmp")
	mustMkdir(t, elsewhere)
	cfg := shimGitConfig{}
	hookless := []string{"-c", "core.hooksPath=/dev/null"}
	cases := []struct {
		name string
		cwd  string
		args []string
		want bool
	}{
		{"fixture cwd status allowed", fixture, append(append([]string{}, hookless...), "status"), false},
		{"fixture -C from elsewhere allowed", elsewhere, append([]string{"-C", fixture}, append(append([]string{}, hookless...), "status")...), false},
		{"fixture ls-remote allowed", elsewhere, append(append([]string{}, hookless...), "ls-remote", fixture), false},
		{"elsewhere status refused", elsewhere, append(append([]string{}, hookless...), "status"), true},
		{"fixture cwd --git-dir outside TMPDIR refused", fixture, append([]string{"--git-dir=/workspace/repo/.git"}, append(append([]string{}, hookless...), "status")...), true},
		{"fixture cwd commit --no-verify allowed", fixture, []string{"commit", "-q", "--allow-empty", "--no-verify", "-m", "x"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.cwd)
			if got := cfg.hooksScope(tc.args); got != tc.want {
				t.Fatalf("hooksScope(%q) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}
