package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Run the freshly written script with its shebang interpreter so a lingering
// writer cannot block exec. The launcher still execs the built binary itself.
func repoGateFixtureCommand(launcher string, args ...string) *exec.Cmd {
	return exec.Command("/bin/sh", append([]string{launcher}, args...)...)
}

// TestRepoGateLauncherRefreshesCachedBinaryAfterDigestHit proves the launcher's warm path comes
// back after a checkout touches every source: a digest hit must refresh the cached binary's
// mtime, so the next run skips re-hashing every source file.
func TestRepoGateLauncherRefreshesCachedBinaryAfterDigestHit(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                          string(script),
		filepath.Join(gateDir, "go.mod"):  "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "main.go"): "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	run := func() {
		t.Helper()
		cmd := repoGateFixtureCommand(launcher)
		env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
		if goCache != "" {
			env = append(env, "GOCACHE="+goCache)
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launcher: %v\n%s", err, out)
		}
	}
	run() // cold: builds
	current, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-gate-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current link: %v %v", current, err)
	}
	// A checkout leaves the sources newer than the cached binary: age the binary.
	old := time.Now().Add(-time.Hour)
	target, err := filepath.EvalSymlinks(current[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	run() // digest hit with newer source
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().Before(old.Add(time.Minute)) {
		t.Fatalf("cached binary mtime %v is still aged after a digest hit: warm path stays cold", info.ModTime())
	}
}

func TestRepoGateLauncherSerializesConcurrentColdBuilds(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                          string(script),
		filepath.Join(gateDir, "go.mod"):  "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "main.go"): "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	command := func() *exec.Cmd {
		cmd := repoGateFixtureCommand(launcher)
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
		if goCache != "" {
			cmd.Env = append(cmd.Env, "GOCACHE="+goCache)
		}
		return cmd
	}
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := command()
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- err
				t.Logf("launcher output: %s", out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent launcher failed: %v", err)
	}
	locks, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "*.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if len(locks) != 0 {
		t.Fatalf("leftover lock directories: %v", locks)
	}

	t.Run("reader during replacement", func(t *testing.T) {
		links, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-gate-*"))
		if err != nil || len(links) != 1 {
			t.Fatalf("current link: %v %v", links, err)
		}
		current := links[0]
		old, err := os.Readlink(current)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gateDir, "main.go"), []byte("package main\nfunc main() { println(\"new\") }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(old, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
		// Model ln -f as unlink followed by symlink. Let a competing publisher
		// claim any gap and run a reader before the symlink operation.
		realLn, err := exec.LookPath("ln")
		if err != nil {
			t.Fatal(err)
		}
		const shim = `#!/bin/sh
set -eu
case $1 in *f*) rm -f "$3" ;; esac
if [ ! -L "$CURRENT" ]; then
	"$REAL_LN" -s "$OLD_TARGET" "$CURRENT"
fi
"$CURRENT"
exec "$REAL_LN" -s "$2" "$3"
`
		if err := os.WriteFile(filepath.Join(dir, "ln"), []byte(shim), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := command()
		cmd.Env = append(cmd.Env, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "REAL_LN="+realLn, "CURRENT="+current, "OLD_TARGET="+old)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "new\n" {
			t.Fatalf("replace current: %v\n%s", err, out)
		}
		if out, err := exec.Command(current).CombinedOutput(); err != nil || string(out) != "new\n" {
			t.Fatalf("published binary: %v\n%s", err, out)
		}
	})
}

func TestRepoGateLauncherBuildsStandaloneFormat(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := os.ReadFile(filepath.Join(root, "tools", "gate", "format_standalone.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                                       string(script),
		filepath.Join(gateDir, "go.mod"):               "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "format.go"):            "package main\n\nimport \"fmt\"\n\nfunc cmdFormat(args []string) int { fmt.Println(args); return 0 }\n",
		filepath.Join(gateDir, "format_standalone.go"): string(standalone),
		filepath.Join(gateDir, "broken.go"):            "package main\n\nfunc broken() { undefinedSymbol() }\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	// Keep a writer open to reproduce ETXTBSY on direct exec without relying on timing.
	writer, err := os.OpenFile(launcher, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	cmd := repoGateFixtureCommand(launcher, "format", "--check")
	env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
	if goCache != "" {
		env = append(env, "GOCACHE="+goCache)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("standalone format failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "[--check]") {
		t.Fatalf("unexpected output %q, want [--check]", string(out))
	}
	current, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-format-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current-repo-format link: %v %v", current, err)
	}
	full, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "repo-gate-*"))
	if err != nil || len(full) != 0 {
		t.Fatalf("unexpected full repo-gate binary built: %v %v", full, err)
	}
}

func TestRepoGateLauncherBuildsStandaloneShSyntax(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := os.ReadFile(filepath.Join(root, "tools", "gate", "sh_syntax_standalone.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                                          string(script),
		filepath.Join(gateDir, "go.mod"):                  "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "sh_syntax.go"):            "package main\n\nimport \"fmt\"\n\nfunc cmdShSyntax(args []string) int { fmt.Println(\"ok\", args); return 0 }\n",
		filepath.Join(gateDir, "sh_syntax_standalone.go"): string(standalone),
		filepath.Join(gateDir, "broken.go"):               "package main\n\nfunc broken() { undefinedSymbol() }\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	cmd := repoGateFixtureCommand(launcher, "sh-syntax")
	env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
	if goCache != "" {
		env = append(env, "GOCACHE="+goCache)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("standalone sh-syntax failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok []") {
		t.Fatalf("unexpected output %q, want ok []", string(out))
	}
	current, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-sh-syntax-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current-repo-sh-syntax link: %v %v", current, err)
	}
	full, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "repo-gate-*"))
	if err != nil || len(full) != 0 {
		t.Fatalf("unexpected full repo-gate binary built: %v %v", full, err)
	}
}

func TestRepoGateLauncherBuildsStandaloneScratch(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := os.ReadFile(filepath.Join(root, "tools", "gate", "scratch_standalone.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                                        string(script),
		filepath.Join(gateDir, "go.mod"):                "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "scratch.go"):            "package main\n\nimport \"fmt\"\n\nfunc cmdScratch(args []string) int { fmt.Println(\"ok\", args); return 0 }\n",
		filepath.Join(gateDir, "scratch_standalone.go"): string(standalone),
		filepath.Join(gateDir, "broken.go"):             "package main\n\nfunc broken() { undefinedSymbol() }\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	cmd := repoGateFixtureCommand(launcher, "scratch")
	env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
	if goCache != "" {
		env = append(env, "GOCACHE="+goCache)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("standalone scratch failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok []") {
		t.Fatalf("unexpected output %q, want ok []", string(out))
	}
	current, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-scratch-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current-repo-scratch link: %v %v", current, err)
	}
	full, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "repo-gate-*"))
	if err != nil || len(full) != 0 {
		t.Fatalf("unexpected full repo-gate binary built: %v %v", full, err)
	}
}

func TestRepoGateLauncherBuildsStandaloneTestEnvLint(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	standalone, err := os.ReadFile(filepath.Join(root, "tools", "gate", "test_env_lint_standalone.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                         string(script),
		filepath.Join(gateDir, "go.mod"): "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "test_env_lint.go"):            "package main\n\nimport \"fmt\"\n\nfunc cmdTestEnvLint(args []string) int { fmt.Println(\"ok\", args); return 0 }\nfunc testEnvLintFindings(root, base, head string) ([]string, error) { return nil, nil }\n",
		filepath.Join(gateDir, "test_env_lint_standalone.go"): string(standalone),
		filepath.Join(gateDir, "broken.go"):                   "package main\n\nfunc broken() { undefinedSymbol() }\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	cmd := repoGateFixtureCommand(launcher, "test-env-lint")
	env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
	if goCache != "" {
		env = append(env, "GOCACHE="+goCache)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("standalone test-env-lint failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok []") {
		t.Fatalf("unexpected output %q, want ok []", string(out))
	}
	current, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-test-env-lint-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current-repo-test-env-lint link: %v %v", current, err)
	}
	full, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "repo-gate-*"))
	if err != nil || len(full) != 0 {
		t.Fatalf("unexpected full repo-gate binary built: %v %v", full, err)
	}
}

func TestRepoGateLauncherRetriesExecOnTransientETXTBSY(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                          string(script),
		filepath.Join(gateDir, "go.mod"):  "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "main.go"): "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
	if goCache != "" {
		env = append(env, "GOCACHE="+goCache)
	}
	warm := repoGateFixtureCommand(launcher)
	warm.Env = env
	if out, err := warm.CombinedOutput(); err != nil {
		t.Fatalf("warm launcher: %v\n%s", err, out)
	}
	current, err := filepath.Glob(filepath.Join(cache, "tillr", "repo-gate", "current-repo-gate-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current link: %v %v", current, err)
	}
	target, err := filepath.EvalSymlinks(current[0])
	if err != nil {
		t.Fatal(err)
	}
	// Replace target with a fresh inode so warm's just-exited process cannot
	// hold a delayed kernel fput reference on the inode we open for writing.
	binBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	freshTarget := target + ".fresh"
	if err := os.WriteFile(freshTarget, binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(freshTarget, target); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(target, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "slept.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	ackFifo := filepath.Join(dir, "ack.fifo")
	if err := syscall.Mkfifo(ackFifo, 0o600); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	shimDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	sleepShim := filepath.Join(shimDir, "sleep")
	lockDir := filepath.Join(dir, "slept.lock")
	if err := os.WriteFile(sleepShim, []byte("#!/bin/sh\nif mkdir \""+lockDir+"\" 2>/dev/null; then\n\tprintf 'x\\n' > \""+fifo+"\"\n\tIFS= read -r _ < \""+ackFifo+"\" || :\nfi\n"), 0o755); err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		f, err := os.Open(fifo)
		if err == nil {
			var buf [1]byte
			_, err = f.Read(buf[:])
			_ = f.Close()
		}
		_ = writer.Close()
		if ack, ackErr := os.OpenFile(ackFifo, os.O_WRONLY, 0); ackErr == nil {
			_, _ = ack.Write([]byte("ok\n"))
			_ = ack.Close()
		}
		closed <- err
	}()
	cmd := repoGateFixtureCommand(launcher)
	cmd.Env = append(env, "PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Unblock the FIFO reader if the launcher exited before invoking sleep.
		done := false
		for !done {
			select {
			case <-closed:
				done = true
			default:
				if f, openErr := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); openErr == nil {
					_ = f.Close()
				}
				if f, openErr := os.OpenFile(ackFifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); openErr == nil {
					_ = f.Close()
				}
				runtime.Gosched()
			}
		}
		_ = writer.Close()
		t.Fatalf("launcher failed despite transient ETXTBSY clearing: %v\n%s", err, out)
	}
	if closeErr := <-closed; closeErr != nil {
		t.Fatalf("fifo wait: %v", closeErr)
	}
}

func TestRepoGateLauncherDocumentsFastPath(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	gateDir := filepath.Join(repo, "tools", "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	marker := filepath.Join(dir, "invoked.txt")
	mainSrc := `package main

import (
	"os"
	"strings"
)

func main() {
	if p := os.Getenv("TEST_MARKER"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], " ")), 0o644)
	}
	if p := os.Getenv("TEST_ANCESTOR_MARKER"); p != "" {
		_ = os.WriteFile(p, []byte(os.Getenv("TILLR_REPO_GATE_DOC_ANCESTOR")), 0o644)
	}
}
`
	for path, body := range map[string]string{
		launcher:                          string(script),
		filepath.Join(gateDir, "go.mod"):  "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "main.go"): mainSrc,
		filepath.Join(repo, "init.txt"):   "init\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("init", "-q")
	gitRun("config", "user.name", "Fixture")
	gitRun("config", "user.email", "fixture@example.invalid")
	gitRun("add", ".")
	gitRun("commit", "-qm", "init")
	base := gitRun("rev-parse", "HEAD")

	cache := filepath.Join(dir, "cache")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	ancestorMarker := filepath.Join(dir, "ancestor-marker")
	runLauncher := func(extraEnv []string, args ...string) (bool, string) {
		t.Helper()
		_ = os.Remove(marker)
		_ = os.Remove(ancestorMarker)
		cmd := repoGateFixtureCommand(launcher, args...)
		cmd.Dir = repo
		env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir, "TEST_MARKER="+marker, "TEST_ANCESTOR_MARKER="+ancestorMarker)
		if goCache != "" {
			env = append(env, "GOCACHE="+goCache)
		}
		env = append(env, extraEnv...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launcher %v: %v\n%s", args, err, out)
		}
		_, statErr := os.Stat(marker)
		ancestorVal, _ := os.ReadFile(ancestorMarker)
		return statErr == nil, string(ancestorVal)
	}

	// Non-doc change: short-circuits without invoking the Go binary.
	if err := os.WriteFile(filepath.Join(repo, "code.txt"), []byte("code\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "code.txt")
	gitRun("commit", "-qm", "non-doc")
	nonDocHead := gitRun("rev-parse", "HEAD")
	if invoked, _ := runLauncher(nil, "documents", base, nonDocHead); invoked {
		t.Fatal("non-doc change invoked Go binary; expected fast-path exit 0")
	}

	// Root-level Markdown change: must invoke the Go binary and export TILLR_REPO_GATE_DOC_ANCESTOR.
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# Agents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "AGENTS.md")
	gitRun("commit", "-qm", "root-md")
	rootMDHead := gitRun("rev-parse", "HEAD")
	if invoked, anc := runLauncher(nil, "documents", nonDocHead, rootMDHead); !invoked {
		t.Fatal("root-level .md change bypassed Go binary")
	} else if want := nonDocHead + ":" + rootMDHead; anc != want {
		t.Fatalf("TILLR_REPO_GATE_DOC_ANCESTOR = %q, want %q", anc, want)
	}

	// Nested Markdown change: must invoke the Go binary.
	if err := os.MkdirAll(filepath.Join(repo, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "design", "note.md"), []byte("# Note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "docs/design/note.md")
	gitRun("commit", "-qm", "nested-md")
	nestedMDHead := gitRun("rev-parse", "HEAD")
	if invoked, _ := runLauncher(nil, "documents", rootMDHead, nestedMDHead); !invoked {
		t.Fatal("nested .md change bypassed Go binary")
	}

	// Backlog change: must invoke the Go binary.
	if err := os.WriteFile(filepath.Join(gateDir, "unrouted-questions-backlog.json"), []byte("[]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "tools/gate/unrouted-questions-backlog.json")
	gitRun("commit", "-qm", "backlog")
	backlogHead := gitRun("rev-parse", "HEAD")
	if invoked, _ := runLauncher(nil, "documents", nestedMDHead, backlogHead); !invoked {
		t.Fatal("backlog change bypassed Go binary")
	}

	// Non-ancestor range: must fall through to the Go binary and clear any pre-existing TILLR_REPO_GATE_DOC_ANCESTOR.
	if invoked, anc := runLauncher([]string{"TILLR_REPO_GATE_DOC_ANCESTOR=" + backlogHead + ":" + base}, "documents", backlogHead, base); !invoked {
		t.Fatal("non-ancestor range bypassed Go binary")
	} else if anc != "" {
		t.Fatalf("non-ancestor range leaked pre-existing TILLR_REPO_GATE_DOC_ANCESTOR=%q", anc)
	}
}
