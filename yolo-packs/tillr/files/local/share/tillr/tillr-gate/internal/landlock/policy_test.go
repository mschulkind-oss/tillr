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

func TestPolicyGrantsTmpOnlyWhenTheRepositoryIsOutsideIt(t *testing.T) {
	if pol := BuildPolicy(PolicyOptions{RepoRoot: "/srv/repo"}); !slices.Contains(pol.ReadWrite, "/tmp") {
		t.Fatalf("policy for a repository outside /tmp does not grant /tmp: %v", pol.ReadWrite)
	}
	if pol := BuildPolicy(PolicyOptions{RepoRoot: "/tmp/x/repo"}); slices.Contains(pol.ReadWrite, "/tmp") {
		t.Fatalf("policy for a repository under /tmp grants /tmp, and with it the repository")
	}
}

func TestPolicyGrantsUVCacheDirOutsideRepoOnly(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	outsideUV := filepath.Join(root, "uv-cache")
	insideUV := filepath.Join(repo, "uv-cache")
	for _, d := range []string{outsideUV, insideUV} {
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
}
