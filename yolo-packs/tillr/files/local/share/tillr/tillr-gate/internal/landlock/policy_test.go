package landlock

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyGrantsTheReplaceGraphComputedFromGoMod(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	writeTestFile(t, filepath.Join(repo, "tools/a/go.mod"), "module a\n\nreplace b => ../b // sibling\n")
	writeTestFile(t, filepath.Join(repo, "tools/b/go.mod"), "module b\n\nreplace (\n\tc => ../c\n\tremote => example.com/remote v1.0.0\n)\n")
	writeTestFile(t, filepath.Join(repo, "tools/c/go.mod"), "module c\n")
	writeTestFile(t, filepath.Join(repo, "tools/unrelated/go.mod"), "module unrelated\n")

	pol := BuildPolicy(PolicyOptions{RepoRoot: repo, ModuleRoots: []string{"tools/a"}})
	for _, mod := range []string{"a", "b", "c"} {
		want := filepath.Join(repo, "tools", mod, "go.mod")
		if !slices.Contains(pol.ReadOnly, want) {
			t.Errorf("policy does not grant %s through the replace graph: %v", want, pol.ReadOnly)
		}
	}
	writeTestFile(t, filepath.Join(root, "outside/d/go.mod"), "module d\n")
	writeTestFile(t, filepath.Join(repo, "tools/unrelated/go.mod"), "module unrelated\n\nreplace d => ../../../outside/d\n")
	pol = BuildPolicy(PolicyOptions{RepoRoot: repo, ModuleRoots: []string{"tools/a"}})
	for _, want := range []string{filepath.Join(repo, "tools/unrelated/go.mod"), filepath.Join(root, "outside/d/go.mod")} {
		if !slices.Contains(pol.ReadOnly, want) {
			t.Errorf("policy does not grant module metadata %s: %v", want, pol.ReadOnly)
		}
	}
	for _, src := range []string{filepath.Join(repo, "tools/unrelated"), filepath.Join(repo, "tools/b")} {
		if slices.Contains(pol.ReadOnly, src) {
			t.Errorf("policy grants the module source tree %s, not just its metadata", src)
		}
	}
}

func TestPolicyGrantsToolchainConfigAboveTheRepoOnly(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	above := filepath.Join(root, "mise.toml")
	aboveEnv := filepath.Join(root, ".config/mise/config.toml")
	inside := filepath.Join(repo, "mise.toml")
	writeTestFile(t, above, "[tools]\n")
	writeTestFile(t, aboveEnv, "[tools]\n")
	writeTestFile(t, inside, "[tools]\n")
	writeTestFile(t, filepath.Join(root, "notes.toml"), "x\n")

	pol := BuildPolicy(PolicyOptions{RepoRoot: repo})
	if !slices.Contains(pol.ReadOnly, above) {
		t.Errorf("policy does not grant the toolchain config %s: %v", above, pol.ReadOnly)
	}
	if !slices.Contains(pol.ReadOnly, filepath.Join(root, ".config/mise")) {
		t.Errorf("policy does not grant the toolchain config directory holding %s: %v", aboveEnv, pol.ReadOnly)
	}
	for _, denied := range []string{inside, filepath.Join(root, "notes.toml"), repo} {
		if slices.Contains(pol.ReadOnly, denied) {
			t.Errorf("policy grants %s as a toolchain path", denied)
		}
	}
}

func TestPolicyGrantsTheUsersMiseConfigReadOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("MISE_CONFIG_DIR", "")
	t.Setenv("MISE_GLOBAL_CONFIG_FILE", "")
	userMise := filepath.Join(home, ".config", "mise")
	writeTestFile(t, filepath.Join(userMise, "config.toml"), "[tools]\n")
	pol := BuildPolicy(PolicyOptions{RepoRoot: filepath.Join(t.TempDir(), "repo")})
	if !slices.Contains(pol.ReadOnly, userMise) {
		t.Fatalf("policy does not grant the user's mise config %s: %v", userMise, pol.ReadOnly)
	}
	if slices.Contains(pol.ReadWrite, userMise) || slices.Contains(pol.ReadOnly, filepath.Join(home, ".config")) {
		t.Fatalf("policy grants more of the user's config than mise's")
	}
	explicit := filepath.Join(t.TempDir(), "mise-dir")
	writeTestFile(t, filepath.Join(explicit, "config.toml"), "[tools]\n")
	t.Setenv("MISE_CONFIG_DIR", explicit)
	if pol := BuildPolicy(PolicyOptions{RepoRoot: filepath.Join(t.TempDir(), "repo")}); !slices.Contains(pol.ReadOnly, explicit) {
		t.Fatalf("policy does not grant MISE_CONFIG_DIR %s: %v", explicit, pol.ReadOnly)
	}
}

func TestApplySandboxEnvMovesToolchainCachesIntoScratch(t *testing.T) {
	scratch := t.TempDir()
	hostXDG := filepath.Join(t.TempDir(), "host-xdg")
	env := map[string]string{
		"MISE_CACHE_DIR":      "/shared/mise-cache",
		"NPM_CONFIG_CACHE":    "/shared/npm",
		"XDG_CACHE_HOME":      hostXDG,
		"NODE_EXTRA_CA_CERTS": "/home/someone/ca.pem",
		"SSL_CERT_FILE":       "/home/someone/ca.pem",
		"CURL_CA_BUNDLE":      "/home/someone/ca.pem",
		"REQUESTS_CA_BUNDLE":  "/home/someone/ca.pem",
	}
	ApplySandboxEnv(env, scratch)
	for name, dir := range map[string]string{
		"MISE_CACHE_DIR":    "mise-cache",
		"NPM_CONFIG_CACHE":  "npm-cache",
		"YARN_CACHE_FOLDER": "yarn-cache",
		"UV_TOOL_DIR":       "uv-tools",
		"XDG_DATA_HOME":     "xdg-data",
		"XDG_CACHE_HOME":    "xdg-cache",
	} {
		want := filepath.Join(scratch, dir)
		if env[name] != want {
			t.Fatalf("%s = %q, want %q", name, env[name], want)
		}
		if info, err := os.Stat(want); err != nil || !info.IsDir() {
			t.Fatalf("cache directory %s not created: %v", want, err)
		}
	}
	if wantUV := filepath.Join(hostXDG, "uv"); env["UV_CACHE_DIR"] != wantUV {
		t.Fatalf("UV_CACHE_DIR = %q, want %q (resolved before XDG_CACHE_HOME overwrite)", env["UV_CACHE_DIR"], wantUV)
	}
	if env["UV_OFFLINE"] != "1" {
		t.Fatalf("UV_OFFLINE = %q, want \"1\"", env["UV_OFFLINE"])
	}
	for _, caVar := range []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE"} {
		if _, ok := env[caVar]; ok {
			t.Fatalf("%s survives under the sandbox", caVar)
		}
	}
	if env["GIT_CEILING_DIRECTORIES"] != scratch {
		t.Fatalf("GIT_CEILING_DIRECTORIES = %q, want the scratch %q", env["GIT_CEILING_DIRECTORIES"], scratch)
	}
	env = map[string]string{"GIT_CEILING_DIRECTORIES": "/a"}
	ApplySandboxEnv(env, scratch)
	if want := "/a" + string(os.PathListSeparator) + scratch; env["GIT_CEILING_DIRECTORIES"] != want {
		t.Fatalf("GIT_CEILING_DIRECTORIES = %q, want %q", env["GIT_CEILING_DIRECTORIES"], want)
	}
}

func TestPolicyGrantsTheLaneShimDirectoryOfAPathEntry(t *testing.T) {
	root := t.TempDir()
	shims := filepath.Join(root, "shims")
	writeTestFile(t, filepath.Join(shims, "bin", "mv"), "#!/bin/sh\n")
	writeTestFile(t, filepath.Join(shims, "lib", "shim-lib.sh"), "\n")
	writeTestFile(t, filepath.Join(shims, "config.env"), "\n")
	plain := filepath.Join(root, "tools", "bin")
	writeTestFile(t, filepath.Join(plain, "x"), "\n")
	writeTestFile(t, filepath.Join(root, "tools", "secret"), "\n")

	pol := BuildPolicy(PolicyOptions{RepoRoot: filepath.Join(root, "repo"), PathEnv: filepath.Join(shims, "bin") + string(os.PathListSeparator) + plain})
	if !slices.Contains(pol.ReadOnly, shims) {
		t.Errorf("policy does not grant the lane shim directory %s: %v", shims, pol.ReadOnly)
	}
	if slices.Contains(pol.ReadOnly, filepath.Join(root, "tools")) {
		t.Errorf("policy grants the parent of an ordinary PATH entry")
	}
}

func TestPolicyGrantsTheUsersGitConfigReadOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	gc := filepath.Join(home, ".gitconfig")
	writeTestFile(t, gc, "[user]\n")
	xdgGit := filepath.Join(home, ".config", "git")
	writeTestFile(t, filepath.Join(xdgGit, "ignore"), "*.swp\n")
	pol := BuildPolicy(PolicyOptions{RepoRoot: filepath.Join(t.TempDir(), "repo")})
	for _, want := range []string{gc, xdgGit} {
		if !slices.Contains(pol.ReadOnly, want) {
			t.Fatalf("policy does not grant %s: %v", want, pol.ReadOnly)
		}
	}
	if slices.Contains(pol.ReadWrite, gc) || slices.Contains(pol.ReadOnly, home) {
		t.Fatalf("policy grants more of HOME than its .gitconfig")
	}
}

func TestPolicyNeverGrantsAmbientTmp(t *testing.T) {
	const scratch = "/var/tmp/tg-test/slot"
	for _, repo := range []string{"", "/workspace", "/tmp/x/repo"} {
		for _, notify := range []string{"", "/tmp"} {
			pol := BuildPolicy(PolicyOptions{RepoRoot: repo, ScratchDir: scratch, NotifyDir: notify})
			if !slices.Equal(pol.ReadWrite, []string{scratch}) {
				t.Errorf("repo %q, notify %q: read-write = %v, want only %q", repo, notify, pol.ReadWrite, scratch)
			}
		}
	}
}

func TestPolicyGrantsNotifyDirOutsideRepoEvenWhenRepoIsUnderTmp(t *testing.T) {
	repo := "/tmp/tillr-ephemeral/workspace-1/detached/slot-0"
	notifyDir := "/tmp/tc-123-1/n"
	pol := BuildPolicy(PolicyOptions{RepoRoot: repo, NotifyDir: notifyDir})
	if slices.Contains(pol.ReadWrite, "/tmp") {
		t.Fatalf("policy for repo under /tmp must not grant /tmp: %v", pol.ReadWrite)
	}
	if !slices.Contains(pol.ReadWrite, notifyDir) {
		t.Fatalf("policy did not grant NotifyDir %q: %v", notifyDir, pol.ReadWrite)
	}
	if polInside := BuildPolicy(PolicyOptions{RepoRoot: repo, NotifyDir: filepath.Join(repo, "n")}); slices.Contains(polInside.ReadWrite, filepath.Join(repo, "n")) {
		t.Fatalf("policy must not grant NotifyDir inside repo: %v", polInside.ReadWrite)
	}
	if polParent := BuildPolicy(PolicyOptions{RepoRoot: repo, NotifyDir: "/tmp/tillr-ephemeral"}); slices.Contains(polParent.ReadWrite, "/tmp/tillr-ephemeral") {
		t.Fatalf("policy must not grant NotifyDir ancestor of repo: %v", polParent.ReadWrite)
	}
}

func TestPolicyGrantsUVCacheDirOutsideRepoOnly(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	outsideUV := filepath.Join(root, "uv-cache")
	insideUV := filepath.Join(repo, "uv-cache")
	tier2UV := filepath.Join(repo, ".tillr", "lanes", ".caches", "uv")
	for _, d := range []string{outsideUV, insideUV, tier2UV} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if pol := BuildPolicy(PolicyOptions{RepoRoot: repo, UVCacheDir: outsideUV}); !slices.Contains(pol.ReadWrite, outsideUV) {
		t.Fatalf("policy does not grant outside UVCacheDir %s: %v", outsideUV, pol.ReadWrite)
	}
	if pol := BuildPolicy(PolicyOptions{RepoRoot: repo, UVCacheDir: insideUV}); slices.Contains(pol.ReadWrite, insideUV) {
		t.Fatalf("policy grants UVCacheDir inside repo %s: %v", insideUV, pol.ReadWrite)
	}
	if pol := BuildPolicy(PolicyOptions{RepoRoot: repo, UVCacheDir: tier2UV}); !slices.Contains(pol.ReadWrite, tier2UV) {
		t.Fatalf("policy does not grant Tier-2 .tillr UVCacheDir %s: %v", tier2UV, pol.ReadWrite)
	}
}

func TestPolicyIsolatesGoCacheReadOnlyAndChildEnv(t *testing.T) {
	root := t.TempDir()
	scratch := filepath.Join(root, "scratch")
	goCache := filepath.Join(root, "shared-gocache")
	exe := filepath.Join(root, "bin", "tillr-gate")
	wantPrivate := filepath.Join(scratch, "go-cache")

	// With ScratchDir, GoCacheDir, and ExePath: GoCacheDir is ReadOnly (never ReadWrite),
	// ChildEnv redirects GOCACHE to <scratch>/go-cache and attaches gocache-overlay.
	pol := BuildPolicy(PolicyOptions{
		RepoRoot:   filepath.Join(root, "repo"),
		ScratchDir: scratch,
		GoCacheDir: goCache,
		ExePath:    exe,
	})
	if slices.Contains(pol.ReadWrite, goCache) {
		t.Fatalf("GoCacheDir %s must never appear in ReadWrite: %v", goCache, pol.ReadWrite)
	}
	if !slices.Contains(pol.ReadOnly, goCache) {
		t.Fatalf("GoCacheDir %s must appear in ReadOnly: %v", goCache, pol.ReadOnly)
	}
	if pol.ChildEnv["GOCACHE"] != wantPrivate {
		t.Fatalf("ChildEnv[GOCACHE] = %q, want %q", pol.ChildEnv["GOCACHE"], wantPrivate)
	}
	wantProg := QuotedGoCacheOverlayCommand(exe, goCache, wantPrivate)
	if pol.ChildEnv["GOCACHEPROG"] != wantProg {
		t.Fatalf("ChildEnv[GOCACHEPROG] = %q, want %q", pol.ChildEnv["GOCACHEPROG"], wantProg)
	}

	// Without ExePath: GOCACHE still redirected to scratch, GOCACHEPROG explicitly cleared.
	polNoExe := BuildPolicy(PolicyOptions{
		RepoRoot:   filepath.Join(root, "repo"),
		ScratchDir: scratch,
		GoCacheDir: goCache,
	})
	if polNoExe.ChildEnv["GOCACHE"] != wantPrivate {
		t.Fatalf("no-exe ChildEnv[GOCACHE] = %q, want %q", polNoExe.ChildEnv["GOCACHE"], wantPrivate)
	}
	if v, ok := polNoExe.ChildEnv["GOCACHEPROG"]; !ok || v != "" {
		t.Fatalf("no-exe ChildEnv[GOCACHEPROG] = (%q, %v), want (\"\", true)", v, ok)
	}

	// Without GoCacheDir: GOCACHE redirected to scratch, GOCACHEPROG explicitly cleared.
	polNoCache := BuildPolicy(PolicyOptions{
		RepoRoot:   filepath.Join(root, "repo"),
		ScratchDir: scratch,
		ExePath:    exe,
	})
	if polNoCache.ChildEnv["GOCACHE"] != wantPrivate {
		t.Fatalf("no-cache ChildEnv[GOCACHE] = %q, want %q", polNoCache.ChildEnv["GOCACHE"], wantPrivate)
	}
	if v, ok := polNoCache.ChildEnv["GOCACHEPROG"]; !ok || v != "" {
		t.Fatalf("no-cache ChildEnv[GOCACHEPROG] = (%q, %v), want (\"\", true)", v, ok)
	}

	// With GoCacheDir == "off": do not override GOCACHE; explicitly clear GOCACHEPROG.
	polOff := BuildPolicy(PolicyOptions{
		RepoRoot:   filepath.Join(root, "repo"),
		ScratchDir: scratch,
		GoCacheDir: "off",
		ExePath:    exe,
	})
	if _, hasGC := polOff.ChildEnv["GOCACHE"]; hasGC {
		t.Fatalf("GoCacheDir=off should not override ChildEnv[GOCACHE]: %+v", polOff.ChildEnv)
	}
	if v, ok := polOff.ChildEnv["GOCACHEPROG"]; !ok || v != "" {
		t.Fatalf("GoCacheDir=off ChildEnv[GOCACHEPROG] = (%q, %v), want (\"\", true)", v, ok)
	}

	// Without ScratchDir: leave ChildEnv empty, GoCacheDir still ReadOnly.
	polNoScratch := BuildPolicy(PolicyOptions{
		RepoRoot:   filepath.Join(root, "repo"),
		GoCacheDir: goCache,
		ExePath:    exe,
	})
	if len(polNoScratch.ChildEnv) != 0 {
		t.Fatalf("no-scratch ChildEnv = %+v, want empty", polNoScratch.ChildEnv)
	}
	if !slices.Contains(polNoScratch.ReadOnly, goCache) || slices.Contains(polNoScratch.ReadWrite, goCache) {
		t.Fatalf("no-scratch GoCacheDir must be ReadOnly only: rw=%v ro=%v", polNoScratch.ReadWrite, polNoScratch.ReadOnly)
	}

	// ApplySandboxEnv must never touch outer GOCACHE or GOCACHEPROG.
	env := map[string]string{"GOCACHE": goCache}
	ApplySandboxEnv(env, scratch)
	if env["GOCACHE"] != goCache {
		t.Fatalf("ApplySandboxEnv changed outer GOCACHE to %q, want %q", env["GOCACHE"], goCache)
	}
	if _, ok := env["GOCACHEPROG"]; ok {
		t.Fatalf("ApplySandboxEnv must not set GOCACHEPROG: %q", env["GOCACHEPROG"])
	}
}

func TestPolicyIgnoresDeniedRepoMiseConfigInChildEnv(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	inside := filepath.Join(repo, "mise.toml")
	writeTestFile(t, inside, "[tools]\n")

	t.Setenv("MISE_IGNORED_CONFIG_PATHS", "/existing/ignored")

	// When mise.toml is not in ReadPaths, it must be excluded from ReadOnly
	// and added to ChildEnv[MISE_IGNORED_CONFIG_PATHS] so mise shims do not
	// fail with EACCES while walking up through the repo root.
	polDenied := BuildPolicy(PolicyOptions{RepoRoot: repo})
	if slices.Contains(polDenied.ReadOnly, inside) {
		t.Fatalf("policy unexpectedly granted %s", inside)
	}
	got := filepath.SplitList(polDenied.ChildEnv["MISE_IGNORED_CONFIG_PATHS"])
	if !slices.Contains(got, "/existing/ignored") || !slices.Contains(got, inside) {
		t.Fatalf("ChildEnv[MISE_IGNORED_CONFIG_PATHS] = %q, want both /existing/ignored and %s", polDenied.ChildEnv["MISE_IGNORED_CONFIG_PATHS"], inside)
	}

	// When mise.toml IS in ReadPaths, it is readable and must not be ignored.
	polAllowed := BuildPolicy(PolicyOptions{
		RepoRoot:  repo,
		ReadPaths: []string{"mise.toml"},
	})
	if !slices.Contains(polAllowed.ReadOnly, inside) {
		t.Fatalf("policy did not grant declared ReadPath %s", inside)
	}
	if v, ok := polAllowed.ChildEnv["MISE_IGNORED_CONFIG_PATHS"]; ok {
		t.Fatalf("ChildEnv[MISE_IGNORED_CONFIG_PATHS] = %q, want unset when mise.toml is readable", v)
	}
}
