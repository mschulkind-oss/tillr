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
		cmd := exec.Command(launcher)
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
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(launcher)
			env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
			if goCache != "" {
				env = append(env, "GOCACHE="+goCache)
			}
			cmd.Env = env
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
	cmd := exec.Command(launcher, "format", "--check")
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
	cmd := exec.Command(launcher, "sh-syntax")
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
	cmd := exec.Command(launcher, "scratch")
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
	cmd := exec.Command(launcher, "test-env-lint")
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
	warm := exec.Command(launcher)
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
	cmd := exec.Command(launcher)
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
