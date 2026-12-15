package packsync

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func copyDirTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copyDirTree(%s, %s): %v", src, dst, err)
	}
}

func TestStatemapLauncherBuildsAndRunsOutsideTillrRepo(t *testing.T) {
	repoRoot := findRepoRoot()
	packShare := filepath.Join(repoRoot, "yolo-packs", "statemap", "files", "local", "share", "statemap")
	launcherSrc := filepath.Join(repoRoot, "yolo-packs", "statemap", "programs", "statemap", "run")

	homeDir := t.TempDir()
	installedShare := filepath.Join(homeDir, ".local", "share", "statemap")
	copyDirTree(t, packShare, installedShare)

	binDir := filepath.Join(homeDir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcherBytes, err := os.ReadFile(launcherSrc)
	if err != nil {
		t.Fatal(err)
	}
	launcherBin := filepath.Join(binDir, "statemap")
	if err := os.WriteFile(launcherBin, launcherBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()

	// Arbitrary working directory outside the tillr repo (a separate git repo with no tools/statemap).
	workDir := t.TempDir()
	gitInit := exec.Command("git", "init", "-q")
	gitInit.Dir = workDir
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v\n%s", workDir, err, out)
	}

	specPath := filepath.Join(workDir, "job.sm")
	specContent := `machine job
  package job
  rationale: Sample job state machine.

state queued initial
  rationale: Waiting for a worker.

state running
  rationale: Executing.

state done terminal
  rationale: Completed.

event start
  input { JobID string }

event finish
  input { JobID string }

from queued on start -> running
  effect StartJob

from running on finish -> done
  effect FinishJob
`
	if err := os.WriteFile(specPath, []byte(specContent), 0o644); err != nil {
		t.Fatal(err)
	}

	runStatemap := func(extraEnv []string, args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(launcherBin, args...)
		cmd.Dir = workDir
		env := make([]string, 0, len(os.Environ())+3+len(extraEnv))
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_CACHE_HOME=") || strings.HasPrefix(kv, "STATEMAP_SOURCE_ROOT=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env,
			"HOME="+homeDir,
			"XDG_CACHE_HOME="+cacheDir,
		)
		env = append(env, extraEnv...)
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %v: %v", args, err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	// 1. First run builds from ~/.local/share/statemap and runs `statemap check`.
	code, stdout, stderr := runStatemap(nil, "check", "job.sm")
	if code != 0 {
		t.Fatalf("statemap check failed (%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "tree="+installedShare) || !strings.Contains(stderr, "built") {
		t.Fatalf("expected initial build from installed share dir, got stderr:\n%s", stderr)
	}

	// 2. Second run reuses cached binary and runs `statemap export --md --out ...`.
	mdRel := filepath.Join("docs", "job-transitions.md")
	// The reused status line prints only under TILLR_LAUNCHER_VERBOSE.
	code, stdout, stderr = runStatemap([]string{"TILLR_LAUNCHER_VERBOSE=1"}, "export", "--md", "job.sm", "--out", mdRel)
	if code != 0 {
		t.Fatalf("statemap export failed (%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "reused") {
		t.Fatalf("expected warm cache reuse on second run, got stderr:\n%s", stderr)
	}
	if code, _, stderr := runStatemap(nil, "export", "--md", "job.sm", "--out", mdRel, "--check"); code != 0 {
		t.Fatalf("statemap export --check failed (%d): %s", code, stderr)
	}

	// 3. `statemap gen --go --pkg job --out ...` and `--check`.
	goRel := filepath.Join("pkg", "zz_generated_transitions.go")
	if code, _, stderr := runStatemap(nil, "gen", "--go", "job.sm", "--pkg", "job", "--out", goRel); code != 0 {
		t.Fatalf("statemap gen failed (%d): %s", code, stderr)
	}
	if code, _, stderr := runStatemap(nil, "gen", "--go", "job.sm", "--pkg", "job", "--out", goRel, "--check"); code != 0 {
		t.Fatalf("statemap gen --check failed (%d): %s", code, stderr)
	}

	// 4. Drift in generated Markdown is detected by `--check`.
	if err := os.WriteFile(filepath.Join(workDir, mdRel), []byte("drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runStatemap(nil, "export", "--md", "job.sm", "--out", mdRel, "--check"); code == 0 {
		t.Fatalf("expected statemap export --check to fail on drifted file")
	}
}

func TestTillrPackStatemapLauncherBuildsAndRunsOutsideTillrRepo(t *testing.T) {
	repoRoot := findRepoRoot()
	packShare := filepath.Join(repoRoot, "yolo-packs", "tillr", "files", "local", "share", "tillr", "statemap")
	launcherSrc := filepath.Join(repoRoot, "yolo-packs", "tillr", "programs", "statemap", "run")

	homeDir := t.TempDir()
	installedShare := filepath.Join(homeDir, ".local", "share", "tillr", "statemap")
	copyDirTree(t, packShare, installedShare)

	binDir := filepath.Join(homeDir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcherBytes, err := os.ReadFile(launcherSrc)
	if err != nil {
		t.Fatal(err)
	}
	launcherBin := filepath.Join(binDir, "statemap")
	if err := os.WriteFile(launcherBin, launcherBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	cacheDir := t.TempDir()

	// Arbitrary working directory outside the tillr repo (a separate git repo with no tools/statemap).
	workDir := t.TempDir()
	gitInit := exec.Command("git", "init", "-q")
	gitInit.Dir = workDir
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v\n%s", workDir, err, out)
	}

	specPath := filepath.Join(workDir, "job.sm")
	specContent := `machine job
  package job
  rationale: Sample job state machine.

state queued initial
  rationale: Waiting for a worker.

state running
  rationale: Executing.

state done terminal
  rationale: Completed.

event start
  input { JobID string }

event finish
  input { JobID string }

from queued on start -> running
  effect StartJob

from running on finish -> done
  effect FinishJob
`
	if err := os.WriteFile(specPath, []byte(specContent), 0o644); err != nil {
		t.Fatal(err)
	}

	runStatemap := func(extraEnv []string, args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(launcherBin, args...)
		cmd.Dir = workDir
		env := make([]string, 0, len(os.Environ())+3+len(extraEnv))
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_CACHE_HOME=") || strings.HasPrefix(kv, "STATEMAP_SOURCE_ROOT=") || strings.HasPrefix(kv, "TILLR_SOURCE_ROOT=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env,
			"HOME="+homeDir,
			"XDG_CACHE_HOME="+cacheDir,
		)
		env = append(env, extraEnv...)
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %v: %v", args, err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	// 1. First run builds from ~/.local/share/tillr/statemap and runs `statemap check`.
	code, stdout, stderr := runStatemap(nil, "check", "job.sm")
	if code != 0 {
		t.Fatalf("statemap check failed (%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "tree="+installedShare) || !strings.Contains(stderr, "built") {
		t.Fatalf("expected initial build from installed tillr share dir, got stderr:\n%s", stderr)
	}

	// 2. Second run reuses cached binary and runs `statemap export --md --out ...`.
	mdRel := filepath.Join("docs", "job-transitions.md")
	// The reused status line prints only under TILLR_LAUNCHER_VERBOSE.
	code, stdout, stderr = runStatemap([]string{"TILLR_LAUNCHER_VERBOSE=1"}, "export", "--md", "job.sm", "--out", mdRel)
	if code != 0 {
		t.Fatalf("statemap export failed (%d)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "reused") {
		t.Fatalf("expected warm cache reuse on second run, got stderr:\n%s", stderr)
	}
	if code, _, stderr := runStatemap(nil, "export", "--md", "job.sm", "--out", mdRel, "--check"); code != 0 {
		t.Fatalf("statemap export --check failed (%d): %s", code, stderr)
	}
}
