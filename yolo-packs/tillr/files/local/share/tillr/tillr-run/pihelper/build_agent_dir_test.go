package pihelper

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildAgentDirStripJSONC(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want map[string]any
	}{
		{
			name: "line and block comments",
			in: `{
  // leading comment
  "a": 1, /* inline block */
  /* multi
     line */
  "b": "two"
}`,
			want: map[string]any{"a": float64(1), "b": "two"},
		},
		{
			name: "comment markers and escaped quotes inside strings",
			in: `{
  "url": "https://example.com//path/*not-comment*/",
  "escaped": "quote\"//still-in-string",
  // real comment
  "ok": true
}`,
			want: map[string]any{
				"url":     "https://example.com//path/*not-comment*/",
				"escaped": `quote"//still-in-string`,
				"ok":      true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stripped := stripJSONC(tc.in)
			var got map[string]any
			if err := json.Unmarshal([]byte(stripped), &got); err != nil {
				t.Fatalf("invalid JSON after stripJSONC: %v\n%s", err, stripped)
			}
			for k, wantVal := range tc.want {
				if got[k] != wantVal {
					t.Fatalf("key %q = %#v, want %#v", k, got[k], wantVal)
				}
			}
		})
	}
}

func TestBuildAgentDirCanonicalJSONStability(t *testing.T) {
	input := map[string]any{
		"z": "last",
		"a": map[string]any{
			"y": "<tag>",
			"x": "a&b>c",
		},
		"m": []any{1, "two"},
	}
	got, err := canonicalJSON(input)
	if err != nil {
		t.Fatalf("canonicalJSON failed: %v", err)
	}
	want := `{"a":{"x":"a&b>c","y":"<tag>"},"m":[1,"two"],"z":"last"}`
	if string(got) != want {
		t.Fatalf("canonicalJSON = %s, want %s", got, want)
	}
}

func TestBuildAgentDirFlagValidation(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := RunBuildAgentDir([]string{"--help"}, &out, &errBuf); code != 0 {
		t.Fatalf("expected exit 0 for --help, got %d (stderr=%q)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := RunBuildAgentDir([]string{"--unknown-flag"}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for unknown flag, got %d", code)
	}

	out.Reset()
	errBuf.Reset()
	if code := RunBuildAgentDir([]string{"positional"}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for unexpected positional arg, got %d", code)
	}
}

func TestCopyTreeHardlinkFallbackEmitsDiagnosticLine(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "dst")
	if err := os.WriteFile(filepath.Join(src, "file.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make a fake cp in PATH that always fails so copyTreeHardlinkOrCopyTo falls back to copyFileWithMode.
	bin := t.TempDir()
	fakeCP := filepath.Join(bin, "cp")
	if err := os.WriteFile(fakeCP, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	var errBuf bytes.Buffer
	if err := copyTreeHardlinkOrCopyTo(src, dst, nil, &errBuf); err != nil {
		t.Fatalf("copyTreeHardlinkOrCopyTo failed: %v", err)
	}
	gotBytes, err := os.ReadFile(filepath.Join(dst, "file.txt"))
	if err != nil || string(gotBytes) != "hello" {
		t.Fatalf("copied file = (%q, %v), want hello", string(gotBytes), err)
	}
	if got := errBuf.String(); !strings.Contains(got, "hardlink") || !strings.Contains(got, "copying file instead") {
		t.Fatalf("stderr = %q, want hardlink fallback diagnostic", got)
	}
}

func TestResolveAgentDirsRootTier2Fallback(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", "")
	os.Unsetenv("TILLR_PI_AGENT_DIRS_DIR")
	t.Setenv("TILLR_SCRATCH_DIR", scratch)

	got, err := resolveAgentDirsRoot()
	if err != nil {
		t.Fatalf("resolveAgentDirsRoot with TILLR_SCRATCH_DIR: %v", err)
	}
	want := filepath.Join(scratch, "tillr-run", "pi-agent-dirs")
	if got != want {
		t.Fatalf("resolveAgentDirsRoot = %q, want %q", got, want)
	}

	// Explicit empty TILLR_PI_AGENT_DIRS_DIR still refuses even when TILLR_SCRATCH_DIR is set.
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", "")
	if _, err := resolveAgentDirsRoot(); err == nil || !strings.Contains(err.Error(), "agent directories root not set") {
		t.Fatalf("expected refusal on explicit empty TILLR_PI_AGENT_DIRS_DIR, got %v", err)
	}
}

func TestBuildAgentDirKeyFastPathCacheHitAndInvalidation(t *testing.T) {
	repo := t.TempDir()
	runGitCmd := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGitCmd("init", "-b", "main")
	runGitCmd("config", "user.name", "Test")
	runGitCmd("config", "user.email", "test@example.com")

	writeRepoFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeRepoFile("yolo-packs/matt/pack.json", `{"name":"matt","contributes":[]}`+"\n")
	writeRepoFile("yolo-packs/matt/files/extensions/ext1.ts", "export default 1;\n")
	writeRepoFile("bin/pi-forks.list", "pi 1.0\n")
	runGitCmd("add", ".")
	runGitCmd("commit", "-m", "initial")

	deployed := t.TempDir()
	if err := os.MkdirAll(filepath.Join(deployed, "extensions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployed, "extensions", "yolo-custom.js"), []byte("// v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployed, "settings.json"), []byte(`{"packages":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	agentDirs := filepath.Join(t.TempDir(), "pi-agent-dirs")
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", agentDirs)
	t.Setenv("TILLR_DEPLOYED_PI_AGENT_DIR", deployed)

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	computeKeyCLI := func() string {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := RunBuildAgentDir([]string{"--key"}, &out, &errBuf); code != 0 {
			t.Fatalf("RunBuildAgentDir --key exit %d: %s", code, errBuf.String())
		}
		return strings.TrimSpace(out.String())
	}

	// 1. Cold run populates the key cache.
	key1 := computeKeyCLI()
	if len(key1) != 12 {
		t.Fatalf("key1 = %q, want 12-char hex", key1)
	}

	trunkRef, trunkSHA1, err := resolveTrunkRefAndSHA(repo)
	if err != nil {
		t.Fatal(err)
	}
	sig1, err := computeDeployedDirSig(deployed)
	if err != nil {
		t.Fatal(err)
	}
	if cached, ok := lookupKeyCache(agentDirs, repo, trunkRef, trunkSHA1, deployed, sig1); !ok || cached != key1 {
		t.Fatalf("expected cache hit with %q, got (%q, %v)", key1, cached, ok)
	}

	// 2. Unchanged inputs hit the fast-path cache without needing to re-read git trees.
	// Prove the fast path is actually used by checking that the sentinel cached value is returned
	// when trunkSHA and deployedSig are unchanged.
	sentinelKey := "deadbeef1234"
	if err := saveKeyCache(agentDirs, keyCacheEntry{
		Version:          keyCacheVersion,
		RepoRoot:         repo,
		TrunkRef:         trunkRef,
		TrunkSHA:         trunkSHA1,
		DeployedDir:      deployed,
		DeployedMtimeSig: sig1,
		Key:              sentinelKey,
	}); err != nil {
		t.Fatal(err)
	}
	if got := computeKeyCLI(); got != sentinelKey {
		t.Fatalf("expected fast-path cache hit returning sentinel %q, got %q", sentinelKey, got)
	}

	// 3. Adding a deployed non-matt extension invalidates the deployed signature and recomputes the real key.
	if err := os.WriteFile(filepath.Join(deployed, "extensions", "yolo-extra.js"), []byte("// extra\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	keyAfterDeployed := computeKeyCLI()
	if keyAfterDeployed == sentinelKey || keyAfterDeployed == key1 {
		t.Fatalf("expected invalidated new key after deployed file change, got %q (prev %q)", keyAfterDeployed, key1)
	}

	// 4. Advancing trunk SHA invalidates the cache and recomputes a new key.
	writeRepoFile("yolo-packs/matt/files/extensions/ext1.ts", "export default 2;\n")
	runGitCmd("add", "yolo-packs/matt/files/extensions/ext1.ts")
	runGitCmd("commit", "-m", "update matt extension")

	keyAfterTrunk := computeKeyCLI()
	if keyAfterTrunk == keyAfterDeployed || keyAfterTrunk == key1 {
		t.Fatalf("expected invalidated new key after trunk commit, got %q (prev %q)", keyAfterTrunk, keyAfterDeployed)
	}
}
