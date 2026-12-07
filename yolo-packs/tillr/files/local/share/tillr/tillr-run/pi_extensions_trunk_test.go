package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	runner "github.com/mschulkind-oss/tillr-run/run"
)

func clearGitRepoEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
			"GIT_PREFIX", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = clearGitRepoEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupMattTrunkRepo(t *testing.T, dir string) string {
	t.Helper()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.name", "Test User")
	runGit(t, repo, "config", "user.email", "test@example.com")

	packJSON := `{"name":"matt","contributions":[]}` + "\n"
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "pack.json"), []byte(packJSON), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions", "trunk-ext.ts"), []byte("export default function() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions", "steering-timer.ts"), []byte("export default function() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "bin", "pi-forks.list"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "initial matt pack")
	return repo
}

func setupDeployedAgentDir(t *testing.T, dir string) string {
	t.Helper()
	deployed := filepath.Join(dir, "deployed-agent")
	for _, sub := range []string{
		"extensions",
		"sessions",
		"yolo-patched/pi-subagents",
		"yolo-patched/pi-background-tasks",
		"yolo-patched/pi-session-search",
		"npm/node_modules/@pify/memory",
	} {
		if err := os.MkdirAll(filepath.Join(deployed, sub), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(deployed, "extensions", "deployed-only.ts"), []byte("export default function() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{
		"packages": []string{
			"~/.pi/agent/yolo-patched/pi-subagents",
			"~/.pi/agent/yolo-patched/pi-session-search",
			"npm:@pify/memory@0.13.0",
		},
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deployed, "settings.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	return deployed
}

func writeFakePi(t *testing.T, binDir, argvFile, envFile string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
printf '%s\n' "$@" > "$STUB_ARGV"
printf 'PI_CODING_AGENT_DIR=%s\n' "${PI_CODING_AGENT_DIR:-}" > "$STUB_ENV"
if [ "${TILLR_PI_AGENT_DIRS_DIR+set}" = set ]; then echo "LEAK_DIRS=1"; else echo "LEAK_DIRS=0"; fi >> "$STUB_ENV"
if [ "${TILLR_EXTENSION_SET_RECORD_FILE+set}" = set ]; then echo "LEAK_REC=1"; else echo "LEAK_REC=0"; fi >> "$STUB_ENV"
cat >/dev/null
`
	writeExecutable(t, filepath.Join(binDir, "pi"), script)
}

func writeFakePiCodingAgentPkg(t *testing.T, binDir string) {
	t.Helper()
	pkgDir := filepath.Join(binDir, "node_modules", "@earendil-works", "pi-coding-agent", "dist")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"llama", "codemode", "tool-search", "mcp"} {
		extDir := filepath.Join(pkgDir, "extensions", ext)
		if err := os.MkdirAll(extDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(extDir, "index.js"), []byte("export default function() {}\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	indexJS := `import fs from "node:fs";

export class DefaultResourceLoader {
  constructor(opts) {
    this.opts = opts || {};
    this.errors = [];
  }
  async reload() {
    this.errors = [];
    for (const p of this.opts.additionalExtensionPaths || []) {
      try {
        const st = fs.statSync(p);
        if (st.isFile()) {
          const src = fs.readFileSync(p, "utf8");
          if (src.includes("intentional build failure")) {
            this.errors.push({ path: p, error: "intentional build failure" });
          }
        }
      } catch (err) {
        this.errors.push({ path: p, error: String(err) });
      }
    }
  }
  getExtensions() {
    return { extensions: [], errors: this.errors };
  }
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "index.js"), []byte(indexJS), 0644); err != nil {
		t.Fatal(err)
	}
}

func writeFakeNodeIfMissing(t *testing.T, binDir string) {
	t.Helper()
	if _, err := exec.LookPath("node"); err == nil {
		return
	}
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "--input-type=module" ]; then
    stage_agent="${4:-}"
    if grep -q "intentional build failure" "$stage_agent/extensions/"*.ts 2>/dev/null; then
        echo '[{"error":"intentional build failure"}]' >&2
        exit 1
    fi
    exit 0
fi
if [ "${1:-}" = "-e" ]; then
    code="${2:-}"
    file="${3:-}"
    case "$code" in
        *target_key*)
            key="${4:-}"
            [ -r "$file" ] && grep -q '"state"[[:space:]]*:[[:space:]]*"held"' "$file" && grep -q "\"target_key\"[[:space:]]*:[[:space:]]*\"$key\"" "$file" && exit 0
            exit 1
            ;;
        *agent_dir*)
            [ -r "$file" ] || exit 1
            key=$(sed -n 's/.*"key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$file" | head -n1)
            agent_dir=$(sed -n 's/.*"agent_dir"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$file" | head -n1)
            key_dir=$(sed -n 's/.*"dir"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$file" | head -n1)
            if [ -n "$key" ] && [ -n "$agent_dir" ] && [ -n "$key_dir" ] && [ -d "$agent_dir" ] && [ "$(tr -d ' \r\n' < "$key_dir/.verified" 2>/dev/null || true)" = "$key" ]; then
                printf '%s\n%s\n' "$key" "$agent_dir"
                exit 0
            fi
            exit 1
            ;;
    esac
fi
exit 1
`
	writeExecutable(t, filepath.Join(binDir, "node"), script)
}

func cleanPiEnv(extra ...string) []string {
	drop := map[string]bool{
		"PI_CODING_AGENT_DIR":             true,
		"TILLR_PI_AGENT_DIRS_DIR":         true,
		"TILLR_DEPLOYED_PI_AGENT_DIR":     true,
		"TILLR_EXTENSION_SET_RECORD_FILE": true,
		"TILLR_PI_BUILDS_DIR":             true,
		"TILLR_HARNESS_RECORD_FILE":       true,
		"YOLO_SESSION_HOMES":              true,
		"TILLR_CALL_SUSPENDS":             true,
		"TILLR_RESUME_PROMPT_FILE":        true,
		"TILLR_SESSION_MODE":              true,
		"TILLR_READ_ONLY_GROUP":           true,
		"YOLO_DURABLE_DIR":                true,
	}
	var env []string
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if drop[k] {
			continue
		}
		env = append(env, entry)
	}
	return append(env, extra...)
}

func TestPiAdapterSelectsTrunkAgentDirAndRecordsExtensionSet(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}

	dir := scratch(t, "pi-ext-trunk")
	repo := setupMattTrunkRepo(t, dir)
	deployed := setupDeployedAgentDir(t, dir)
	agentDirs := filepath.Join(dir, "pi-agent-dirs")
	binDir := filepath.Join(dir, "bin")
	argvFile := filepath.Join(dir, "argv")
	envFile := filepath.Join(dir, "env")
	recFile := filepath.Join(dir, "extension-set")
	writeFakePi(t, binDir, argvFile, envFile)
	writeFakePiCodingAgentPkg(t, binDir)
	writeFakeNodeIfMissing(t, binDir)

	laneDir := filepath.Join(dir, "lane")
	worktree := filepath.Join(repo, ".worktree-lane")
	runGit(t, repo, "worktree", "add", "-b", "lane-1", worktree, "main")
	if err := os.MkdirAll(laneDir, 0755); err != nil {
		t.Fatal(err)
	}
	brief := filledBrief(t, worktree)
	briefPath := filepath.Join(laneDir, "brief.md")
	if err := os.WriteFile(briefPath, []byte(brief), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "brace-literals"), []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(briefPath), "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(runGit(t, repo, "rev-parse", "main")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	session := "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	if err := os.WriteFile(filepath.Join(laneDir, "session-id"), []byte(session+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	keyCmd := exec.Command(ensureTillrRunBin(t), "pi-build-agent-dir", "--key")
	keyCmd.Dir = worktree
	keyCmd.Env = cleanPiEnv(
		"TILLR_PI_AGENT_DIRS_DIR="+agentDirs,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+deployed,
	)
	keyBytes, err := keyCmd.Output()
	if err != nil {
		t.Fatalf("pi-build-agent-dir --key: %v", err)
	}
	key1 := strings.TrimSpace(string(keyBytes))

	runAdapter := func(extraEnv ...string) (string, string, string) {
		t.Helper()
		_ = os.Remove(recFile)
		cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium", "--brief", briefPath)
		cmd.Dir = worktree
		cmd.Env = cleanPiEnv(append([]string{
			"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"STUB_ARGV=" + argvFile,
			"STUB_ENV=" + envFile,
			"TILLR_PI_AGENT_DIRS_DIR=" + agentDirs,
			"TILLR_DEPLOYED_PI_AGENT_DIR=" + deployed,
			"TILLR_PI_BUILDS_DIR=" + filepath.Join(filepath.Dir(agentDirs), "pi-builds"),
			"TILLR_EXTENSION_SET_RECORD_FILE=" + recFile,
		}, extraEnv...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run-pi failed: %v\n%s", err, out)
		}
		envBytes, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		argvBytes, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		recBytes, err := os.ReadFile(recFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(envBytes), string(argvBytes), strings.TrimSpace(string(recBytes))
	}

	// 1. Writer run builds and selects trunk agent dir, unsets internal env vars, records set <key1>.
	wantAgentDir := filepath.Join(agentDirs, key1, "agent")
	buildCmd := exec.Command(ensureTillrRunBin(t), "pi-build-agent-dir")
	buildCmd.Dir = worktree
	buildCmd.Env = cleanPiEnv(
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_PI_AGENT_DIRS_DIR="+agentDirs,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+deployed,
	)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("pi-build-agent-dir: %v\n%s", err, out)
	}
	for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(wantAgentDir, "yolo-patched", pkg), 0755); err != nil {
			t.Fatal(err)
		}
	}
	gotEnv, gotArgv, gotRec := runAdapter()
	if !strings.Contains(gotEnv, "PI_CODING_AGENT_DIR="+wantAgentDir+"\n") {
		t.Fatalf("expected PI_CODING_AGENT_DIR=%s, got:\n%s", wantAgentDir, gotEnv)
	}
	if !strings.Contains(gotEnv, "LEAK_DIRS=0\n") || !strings.Contains(gotEnv, "LEAK_REC=0\n") {
		t.Fatalf("env vars leaked to pi:\n%s", gotEnv)
	}
	if gotRec != wantAgentDir+" (set "+key1+")" {
		t.Fatalf("record = %q, want %q", gotRec, wantAgentDir+" (set "+key1+")")
	}
	if !strings.Contains(gotArgv, filepath.Join(wantAgentDir, "extensions", "trunk-ext.ts")) {
		t.Fatalf("writer argv missing trunk-ext.ts:\n%s", gotArgv)
	}
	if strings.Contains(gotArgv, "steering-timer.ts") {
		t.Fatalf("writer argv should exclude steering-timer.ts:\n%s", gotArgv)
	}

	// Verify sessions is linked to deployed sessions so session resumption works across rebuilds.
	sessTarget, err := os.Readlink(filepath.Join(wantAgentDir, "sessions"))
	if err != nil || sessTarget != filepath.Join(deployed, "sessions") {
		t.Fatalf("sessions symlink = %q (err=%v), want %q", sessTarget, err, filepath.Join(deployed, "sessions"))
	}
	sessionMarker := filepath.Join(wantAgentDir, "sessions", session+".jsonl")
	if err := os.WriteFile(sessionMarker, []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. Non-writer drain run uses --no-extensions + rewritten packages while keeping settings.json linked.
	if err := os.MkdirAll(filepath.Join(wantAgentDir, "yolo-patched", "pi-session-search"), 0755); err != nil {
		t.Fatal(err)
	}
	_, nonWriterArgv, _ := runAdapter("TILLR_READ_ONLY_GROUP=grp-1")
	if !strings.Contains(nonWriterArgv, "--no-extensions\n") {
		t.Fatalf("non-writer built run missing --no-extensions:\n%s", nonWriterArgv)
	}
	if !strings.Contains(nonWriterArgv, filepath.Join(wantAgentDir, "extensions", "trunk-ext.ts")) {
		t.Fatalf("non-writer built run missing trunk-ext.ts:\n%s", nonWriterArgv)
	}
	if !strings.Contains(nonWriterArgv, filepath.Join(wantAgentDir, "yolo-patched", "pi-session-search")) {
		t.Fatalf("non-writer built run missing rewritten yolo-patched package:\n%s", nonWriterArgv)
	}
	if !strings.Contains(nonWriterArgv, filepath.Join(wantAgentDir, "npm", "node_modules", "@pify", "memory")) {
		t.Fatalf("non-writer built run missing resolved npm package:\n%s", nonWriterArgv)
	}
	settingsInfo, err := os.Lstat(filepath.Join(wantAgentDir, "settings.json"))
	if err != nil || settingsInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("settings.json must remain a symlink (mode=%v err=%v)", settingsInfo.Mode(), err)
	}

	// 3. Edit trunk to a broken extension -> build fails, refuses rather than holding key1.
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions", "trunk-ext.ts"), []byte("throw new Error('intentional build failure');\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "yolo-packs/matt/files/extensions/trunk-ext.ts")
	runGit(t, repo, "commit", "-m", "break matt extension")

	keyCmd2 := exec.Command(ensureTillrRunBin(t), "pi-build-agent-dir", "--key")
	keyCmd2.Dir = worktree
	keyCmd2.Env = cleanPiEnv("TILLR_PI_AGENT_DIRS_DIR="+agentDirs, "TILLR_DEPLOYED_PI_AGENT_DIR="+deployed)
	keyBytes2, err := keyCmd2.Output()
	if err != nil {
		t.Fatalf("pi-build-agent-dir --key 2: %v", err)
	}
	key2 := strings.TrimSpace(string(keyBytes2))
	if key2 == key1 {
		t.Fatalf("expected new key after trunk edit")
	}

	cmdHeld := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium", "--brief", briefPath)
	cmdHeld.Dir = worktree
	cmdHeld.Env = cleanPiEnv(
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_ARGV="+argvFile,
		"STUB_ENV="+envFile,
		"TILLR_PI_AGENT_DIRS_DIR="+agentDirs,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+deployed,
		"TILLR_PI_BUILDS_DIR="+filepath.Join(filepath.Dir(agentDirs), "pi-builds"),
		"TILLR_EXTENSION_SET_RECORD_FILE="+recFile,
		"TILLR_SESSION_MODE=resume",
		"TILLR_RESUME_PROMPT_FILE="+briefPath,
	)
	// A failed build of the new set refuses; it never falls back to the previously built set.
	_ = os.Remove(recFile)
	heldOut, err := cmdHeld.CombinedOutput()
	if err == nil {
		t.Fatalf("run-pi must refuse when the extension build fails, got success:\n%s", heldOut)
	}
	if !strings.Contains(string(heldOut), "pi-extensions-build-failed") || !strings.Contains(string(heldOut), "mover") {
		t.Fatalf("expected refusal naming pi-extensions-build-failed and mover, got:\n%s", heldOut)
	}
	if _, statErr := os.Stat(recFile); statErr == nil {
		t.Fatalf("a refused build must not record an extension set")
	}

	// 4. Explicit empty TILLR_PI_AGENT_DIRS_DIR falls back to deployed and records (deployed).
	_, _, depRec := runAdapter("TILLR_PI_AGENT_DIRS_DIR=", "PI_CODING_AGENT_DIR="+deployed)
	if depRec != deployed+" (deployed)" {
		t.Fatalf("explicit empty dirs record = %q, want %q", depRec, deployed+" (deployed)")
	}
}

func TestPiAdapterOutsideMattRepoUsesDeployed(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, "pi-ext-outside")
	binDir := filepath.Join(dir, "bin")
	argvFile := filepath.Join(dir, "argv")
	envFile := filepath.Join(dir, "env")
	recFile := filepath.Join(dir, "extension-set")
	writeFakePi(t, binDir, argvFile, envFile)

	work := filepath.Join(t.TempDir(), "plain-work")
	if err := os.MkdirAll(work, 0755); err != nil {
		t.Fatal(err)
	}
	brief := filledBrief(t, work)
	briefPath := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(briefPath, []byte(brief), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(briefPath), "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	customAgent := filepath.Join(dir, "custom-agent")
	if err := os.MkdirAll(customAgent, 0755); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(customAgent, "yolo-patched", pkg), 0755); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium", "--brief", briefPath)
	cmd.Dir = work
	cmd.Env = cleanPiEnv(
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_ARGV="+argvFile,
		"STUB_ENV="+envFile,
		"PI_CODING_AGENT_DIR="+customAgent,
		"TILLR_EXTENSION_SET_RECORD_FILE="+recFile,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run-pi failed: %v\n%s", err, out)
	}
	rec, err := os.ReadFile(recFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(rec)) != customAgent+" (deployed)" {
		t.Fatalf("outside-repo record = %q, want %q", strings.TrimSpace(string(rec)), customAgent+" (deployed)")
	}

	// Plain scratch directory under <mattRepo>/.yolo/durable/ (no .git of its own)
	// must not inherit the enclosing repository's trunk extensions.
	mattRepo := setupMattTrunkRepo(t, dir)
	scratchWork := filepath.Join(mattRepo, ".yolo", "durable", "plain-scratch")
	if err := os.MkdirAll(scratchWork, 0755); err != nil {
		t.Fatal(err)
	}
	scratchBrief := filepath.Join(dir, "scratch-brief.md")
	if err := os.WriteFile(scratchBrief, []byte(filledBrief(t, scratchWork)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmdScratch := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium", "--brief", scratchBrief)
	cmdScratch.Dir = scratchWork
	cmdScratch.Env = cleanPiEnv(
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_ARGV="+argvFile,
		"STUB_ENV="+envFile,
		"PI_CODING_AGENT_DIR="+customAgent,
		"TILLR_PI_AGENT_DIRS_DIR="+filepath.Join(dir, "unused-agent-dirs"),
		"TILLR_EXTENSION_SET_RECORD_FILE="+recFile,
	)
	if out, err := cmdScratch.CombinedOutput(); err != nil {
		t.Fatalf("run-pi in scratch dir failed: %v\n%s", err, out)
	}
	recScratch, err := os.ReadFile(recFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(recScratch)) != customAgent+" (deployed)" {
		t.Fatalf("scratch-dir record = %q, want %q", strings.TrimSpace(string(recScratch)), customAgent+" (deployed)")
	}
}

func TestBuildAgentDirReadsConfiguredTrunkBranchWithoutMain(t *testing.T) {
	dir := scratch(t, "pi-ext-dev")
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-b", "dev")
	runGit(t, repo, "config", "user.name", "Test User")
	runGit(t, repo, "config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[trunk]\nbranch = \"dev\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "pack.json"), []byte(`{"name":"matt","contributions":[]}`+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions", "trunk-ext.ts"), []byte("export default function() { return 'dev'; }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "bin", "pi-forks.list"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "init on dev")

	// Check out a different branch with different extension content so HEAD != refs/heads/dev.
	runGit(t, repo, "checkout", "-b", "work")
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "matt", "files", "extensions", "trunk-ext.ts"), []byte("export default function() { return 'work'; }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "yolo-packs/matt/files/extensions/trunk-ext.ts")
	runGit(t, repo, "commit", "-m", "work divergence")

	deployed := setupDeployedAgentDir(t, dir)
	agentDirs := filepath.Join(dir, "pi-agent-dirs")
	binDir := filepath.Join(dir, "bin")
	writeFakePi(t, binDir, filepath.Join(dir, "argv"), filepath.Join(dir, "env"))
	writeFakePiCodingAgentPkg(t, binDir)
	writeFakeNodeIfMissing(t, binDir)

	cmd := exec.Command(ensureTillrRunBin(t), "pi-build-agent-dir")
	cmd.Dir = repo
	cmd.Env = cleanPiEnv(
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_PI_AGENT_DIRS_DIR="+agentDirs,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+deployed,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pi-build-agent-dir failed: %v\n%s", err, out)
	}
	builtDir := strings.TrimSpace(string(out))
	extBytes, err := os.ReadFile(filepath.Join(builtDir, "extensions", "trunk-ext.ts"))
	if err != nil {
		t.Fatalf("read built extension: %v", err)
	}
	if !strings.Contains(string(extBytes), "'dev'") {
		t.Fatalf("built extension = %q, want content from refs/heads/dev (not work HEAD)", string(extBytes))
	}
}

func TestPiBuildAgentDirFromReadOnlyStepWithLaneShims(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	tillrRunBinPath := ensureTillrRunBin(t)

	dir := scratch(t, "pi-ext-ro-shim")
	repo := setupMattTrunkRepo(t, dir)
	deployed := setupDeployedAgentDir(t, dir)
	if err := os.WriteFile(filepath.Join(deployed, "settings.json"), []byte(`{"packages":["npm:@pify/memory@0.13.0"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	argvFile := filepath.Join(dir, "argv")
	envFile := filepath.Join(dir, "env")
	recFile := filepath.Join(dir, "extension-set")
	writeFakePi(t, binDir, argvFile, envFile)
	writeFakePiCodingAgentPkg(t, binDir)
	writeFakeNodeIfMissing(t, binDir)

	laneDir := filepath.Join(dir, "lane")
	worktree := filepath.Join(repo, ".tillr", "lanes", "item-ro", "worktree")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "worktree", "add", "-b", "tillr/lane-01", worktree, "main")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	briefPath := filepath.Join(laneDir, "brief.md")
	if err := os.WriteFile(briefPath, []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(runGit(t, repo, "rev-parse", "main")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "session-id"), []byte("bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	shimDurable := filepath.Join(dir, "shim-durable")
	outputsDir := filepath.Join(dir, "outputs")
	for _, d := range []string{shimDurable, outputsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var baseEnv []string
	for _, entry := range cleanPiEnv(
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_RUN_ID=run-ro",
		"TILLR_LANE_ID=lane-01",
		"TILLR_ITEM_ID=item-ro",
	) {
		k, _, _ := strings.Cut(entry, "=")
		switch k {
		case "TILLR_SHIM_BIN", "TILLR_SHIM_DIR", "TILLR_SHIM_LOG", "TILLR_SHIM_HANDOFF",
			"BASH_ENV", "TILLR_SEAT_BASH_ENV", "TILLR_ACCESS", "TILLR_GIT_LANDING",
			"TILLR_REPO_COMMON_DIR", "TILLR_REPO_ROOT", "TILLR_LANE_ROOT", "TILLR_TARGET_DIR",
			"TILLR_SCRATCH_DIR", "TILLR_OUTPUT_DIR", "TILLR_TRACE_DIR", "TILLR_LANE_BRANCH",
			"TILLR_NODE_ID", "TILLR_SEAT", "TILLR_LANE_EXEC_ID", "TILLR_LOOP_STORE",
			"TILLR_RUNNER_LINEAGE", "TILLR_TRIAGE_GUARD_BIN", "TILLR_PROTECTED_PATHS":
			continue
		}
		baseEnv = append(baseEnv, entry)
	}
	shimEnv, err := runner.InstallLaneShims(runner.LaneShimSpec{
		DurableDir: shimDurable,
		RepoRoot:   repo,
		LaneRoot:   filepath.Join(repo, ".tillr", "lanes"),
		TargetDir:  worktree,
		OutputDir:  outputsDir,
		StoreDir:   filepath.Join(repo, ".tillr"),
		LaneBranch: "tillr/lane-01",
		ExecID:     "exec-ro",
		WorkDir:    worktree,
		GitLanding: true,
		Access:     runner.AccessReadOnly,
		NodeID:     "classify",
		Seat:       "scout",
	}, baseEnv)
	if err != nil {
		t.Fatalf("InstallLaneShims: %v", err)
	}

	var shimBin string
	for _, entry := range shimEnv {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "TILLR_SHIM_BIN" {
			shimBin = v
			break
		}
	}
	if shimBin == "" {
		t.Fatal("InstallLaneShims did not set TILLR_SHIM_BIN")
	}

	// 1. Direct invocation of pi-build-agent-dir in a read_only step with lane shims on PATH:
	// git archive to stdout succeeds and status.json is ok (not held).
	agentDirs1 := filepath.Join(dir, "pi-agent-dirs-1")
	directCmd := exec.Command(tillrRunBinPath, "pi-build-agent-dir")
	directCmd.Dir = worktree
	directCmd.Env = append(append([]string(nil), shimEnv...),
		"TILLR_PI_AGENT_DIRS_DIR="+agentDirs1,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+deployed,
	)
	directOut, err := directCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pi-build-agent-dir under read_only lane shims failed: %v\n%s", err, directOut)
	}
	builtDir1 := strings.TrimSpace(string(directOut))
	if _, err := os.Stat(filepath.Join(builtDir1, "extensions", "trunk-ext.ts")); err != nil {
		t.Fatalf("expected git archive to extract trunk-ext.ts: %v", err)
	}
	statusRaw1, err := os.ReadFile(filepath.Join(agentDirs1, "status.json"))
	if err != nil {
		t.Fatalf("read status.json: %v", err)
	}
	var status1 map[string]any
	if err := json.Unmarshal(statusRaw1, &status1); err != nil {
		t.Fatalf("parse status.json: %v", err)
	}
	if status1["state"] != "ok" {
		t.Fatalf("status.json state = %v, want ok (raw: %s)", status1["state"], string(statusRaw1))
	}

	// 2. Invocation via run-pi (pi-agent-dir.sh) in a read_only step strips TILLR_SHIM_BIN
	// from PATH before calling tillr-run pi-build-agent-dir.
	agentDirs2 := filepath.Join(dir, "pi-agent-dirs-2")
	builderPathFile := filepath.Join(dir, "builder-path")
	wrapperBin := filepath.Join(dir, "tillr-run-wrapper")
	wrapperScript := "#!/bin/sh\nif [ \"${1:-}\" = \"pi-build-agent-dir\" ]; then\n    printf '%s\\n' \"$PATH\" >> " + builderPathFile + "\nfi\nexec " + tillrRunBinPath + " \"$@\"\n"
	writeExecutable(t, wrapperBin, wrapperScript)

	roCmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium", "--brief", briefPath)
	roCmd.Dir = worktree
	roCmd.Env = append(append([]string(nil), shimEnv...),
		"TILLR_RUN_BIN="+wrapperBin,
		"TILLR_PI_AGENT_DIRS_DIR="+agentDirs2,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+deployed,
		"TILLR_PI_BUILDS_DIR="+filepath.Join(dir, "pi-builds"),
		"TILLR_EXTENSION_SET_RECORD_FILE="+recFile,
		"TILLR_READ_ONLY_GROUP=grp-ro",
		"STUB_ARGV="+argvFile,
		"STUB_ENV="+envFile,
	)
	roOut, err := roCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run-pi under read_only lane shims failed: %v\n%s", err, roOut)
	}
	pathsRaw, err := os.ReadFile(builderPathFile)
	if err != nil {
		t.Fatalf("read builder-path: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(pathsRaw)), "\n") {
		for _, p := range filepath.SplitList(line) {
			if strings.TrimRight(p, "/") == strings.TrimRight(shimBin, "/") {
				t.Fatalf("pi-agent-dir.sh left TILLR_SHIM_BIN (%s) on PATH for pi-build-agent-dir: %s", shimBin, line)
			}
		}
	}
	statusRaw2, err := os.ReadFile(filepath.Join(agentDirs2, "status.json"))
	if err != nil {
		t.Fatalf("read status.json 2: %v", err)
	}
	var status2 map[string]any
	if err := json.Unmarshal(statusRaw2, &status2); err != nil {
		t.Fatalf("parse status.json 2: %v", err)
	}
	if status2["state"] != "ok" {
		t.Fatalf("status.json 2 state = %v, want ok (raw: %s)", status2["state"], string(statusRaw2))
	}
}
