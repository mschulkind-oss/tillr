package pihelper

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveAgentDirsRootRefusesWhenUnset(t *testing.T) {
	t.Setenv("YOLO_DURABLE_DIR", t.TempDir())
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", "")
	_, err := resolveAgentDirsRoot()
	if err == nil || !strings.Contains(err.Error(), "agent directories root not set") {
		t.Fatalf("want a refusal naming the root, got %v", err)
	}
	want := t.TempDir()
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", want)
	got, err := resolveAgentDirsRoot()
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestResolveDeployedDirRefusesWhenUnset(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TILLR_DEPLOYED_PI_AGENT_DIR", "")
	_, err := resolveDeployedDir()
	if err == nil || !strings.Contains(err.Error(), "agent directory not set") {
		t.Fatalf("want a refusal, got %v", err)
	}
}

func TestCheckPackageBuildDeclared(t *testing.T) {
	cases := []struct {
		name    string
		c       map[string]any
		wantErr string
	}{
		{"complete", map[string]any{"build": "npm run build", "produces": []any{"dist/index.js"}}, ""},
		{"buildless", map[string]any{"buildless": true}, ""},
		{"no build", map[string]any{"produces": []any{"dist/index.js"}}, "lacks build"},
		{"no produces", map[string]any{"build": "make"}, "lacks produces"},
		{"neither", map[string]any{}, "lacks build and produces"},
		{"buildless false", map[string]any{"buildless": false}, "lacks build and produces"},
	}
	for _, tc := range cases {
		err := checkPackageBuildDeclared("pkg", tc.c)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.wantErr, err)
		}
	}
}

func TestVerifyExtensionsLoadFailsWithoutNode(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := verifyExtensionsLoad(t.TempDir(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "node is not on PATH") {
		t.Fatalf("want a node refusal, got %v", err)
	}
}

func TestVerifyExtensionsLoadFailsWithoutPackageIndex(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "node"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PI_HARNESS_BIN", "")
	t.Setenv("HOME", t.TempDir())
	err := verifyExtensionsLoad(t.TempDir(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "package index") {
		t.Fatalf("want a package-index refusal, got %v", err)
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=f", "-c", "user.email=f@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = cleanGitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

func cleanGitEnv() []string {
	var kept []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "GIT_") {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

func TestGitHelpersSeparateAbsentFromFailure(t *testing.T) {
	repo := initRepo(t)
	got, err := gitObjHash(repo, "main", "no/such/path")
	if err != nil || got != "" {
		t.Fatalf("an absent path is empty and not an error, got %q, %v", got, err)
	}
	if _, err := gitLSTreeNames(repo, "main", "no/such/path"); err == nil || !strings.Contains(err.Error(), "ls-tree") {
		t.Fatalf("a failed ls-tree must be returned with git's words, got %v", err)
	}
	if _, err := gitLSPackJSONs(filepath.Join(repo, "missing"), "main"); err == nil {
		t.Fatal("a failed ls-tree against a missing repository must be an error")
	}
}

func TestReadDeployedSettingsPackagesRefusesMalformed(t *testing.T) {
	dir := t.TempDir()
	if pkgs, err := readDeployedSettingsPackages(dir); err != nil || pkgs != nil {
		t.Fatalf("no settings file is empty, got %v, %v", pkgs, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDeployedSettingsPackages(dir); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("malformed settings must be an error naming the file, got %v", err)
	}
}

func TestReadActiveKeyRefusesMalformed(t *testing.T) {
	dir := t.TempDir()
	if k, err := readActiveKey(dir); err != nil || k != "" {
		t.Fatalf("no current.json is empty, got %q, %v", k, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readActiveKey(dir); err == nil || !strings.Contains(err.Error(), "current.json") {
		t.Fatalf("malformed current.json must be an error, got %v", err)
	}
}

func TestResolveTrunkRefRefusesMissingRefInsteadOfHEAD(t *testing.T) {
	repo := initRepo(t)
	cmd := exec.Command("git", "-C", repo, "branch", "-m", "main", "other")
	cmd.Env = cleanGitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if ref, err := resolveTrunkRef(repo); err == nil {
		t.Fatalf("a missing trunk ref must refuse, resolved %q", ref)
	}
}

func TestResolvePatchedPackagesRefusesMissingSeriesRef(t *testing.T) {
	repo := initRepo(t)
	deployed := t.TempDir()
	if err := os.MkdirAll(filepath.Join(deployed, "yolo-patched", "pi-x"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A second clone that holds the branch must not be consulted.
	if err := os.MkdirAll(filepath.Join(repo, ".forks"), 0o755); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(repo, ".forks", "pi-x")
	cmd := exec.Command("git", "clone", "-q", repo, clone)
	cmd.Env = cleanGitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	cmd = exec.Command("git", "-C", clone, "branch", "patch/pi-x")
	cmd.Env = cleanGitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	pack := map[string]any{"contributes": []any{map[string]any{
		"kind": "files", "into": ".pi/agent/yolo-patched/pi-x", "patch_branch": "x",
	}}}
	_, _, err := resolvePatchedPackages(repo, "main", pack, deployed)
	if err == nil || !strings.Contains(err.Error(), "refs/heads/patch/pi-x") {
		t.Fatalf("want a refusal naming the ref, got %v", err)
	}
}

func TestIsTransientBuildFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"git shim refusal", errors.New("git archive refs/heads/main:yolo-packs/matt/files/extensions: tillr-shim (git/read-only): refused in lane worker (lane-01, run-1): step classify has read_only access (exit status 1)"), true},
		{"cp shim refusal", errors.New("tillr-shim (cp/protected-path): refused in lane worker"), true},
		{"missing node", errors.New("cannot verify the extensions load: node is not on PATH (exec: \"node\": executable file not found in $PATH)"), true},
		{"missing pi package index", errors.New("cannot verify the extensions load: pi's package index (@earendil-works/pi-coding-agent dist/index.js) was not found"), true},
		{"exec.ErrNotFound", exec.ErrNotFound, true},
		{"real extension failure", errors.New("DefaultResourceLoader verification failed: SyntaxError: Unexpected token"), false},
		{"real build failure", errors.New("build failed for pi-subagents: tsc exited 1"), false},
	}
	for _, tc := range cases {
		if got := isTransientBuildFailure(tc.err); got != tc.want {
			t.Errorf("%s: isTransientBuildFailure(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestRunBuildAgentDirDoesNotHoldStatusOnShimRefusal(t *testing.T) {
	repo := initRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "pack.json"), []byte(`{"name":"matt","contributions":[]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions", "ext.ts"), []byte("export default function() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "bin", "pi-forks.list"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "."},
		{"-c", "user.name=f", "-c", "user.email=f@example.invalid", "commit", "-q", "-m", "add matt pack"},
	} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = cleanGitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shimBin := t.TempDir()
	fakeGit := filepath.Join(shimBin, "git")
	script := "#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = \"archive\" ]; then\n    echo 'tillr-shim (git/read-only): refused in lane worker (lane-01, run-1): step classify has read_only access' >&2\n    exit 1\n  fi\ndone\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	agentDirs := filepath.Join(t.TempDir(), "pi-agent-dirs")
	deployed := t.TempDir()
	t.Setenv("PATH", shimBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", agentDirs)
	t.Setenv("TILLR_DEPLOYED_PI_AGENT_DIR", deployed)
	t.Setenv("TILLR_NON_LANDING", "")
	t.Chdir(repo)

	var stdout, stderr bytes.Buffer
	code := RunBuildAgentDir(nil, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit on shim refusal, got 0 (stdout=%q)", stdout.String())
	}
	if !strings.Contains(stderr.String(), "tillr-shim (git/read-only)") {
		t.Fatalf("expected shim refusal in stderr, got %q", stderr.String())
	}
	statusPath := filepath.Join(agentDirs, "status.json")
	if _, err := os.Stat(statusPath); !os.IsNotExist(err) {
		raw, _ := os.ReadFile(statusPath)
		t.Fatalf("shim refusal must not write status.json, found: %s", string(raw))
	}
}
