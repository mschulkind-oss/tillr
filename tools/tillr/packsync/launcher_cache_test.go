package packsync

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

func launcherTestEnv(home, cacheDir, fakeBin string) []string {
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") ||
			strings.HasPrefix(kv, "XDG_CACHE_HOME=") ||
			strings.HasPrefix(kv, "TILLR_SOURCE_ROOT=") ||
			strings.HasPrefix(kv, "TILLR_INSTALL_ROOT=") ||
			strings.HasPrefix(kv, "GIT_CEILING_DIRECTORIES=") ||
			strings.HasPrefix(kv, "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HOME="+home,
		// Installed-pack fixtures must not discover a checkout above their scratch root.
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(home),
		"XDG_CACHE_HOME="+cacheDir,
		"PATH="+fakeBin+":"+os.Getenv("PATH"),
	)
	return env
}

func writeFakeGoStub(t *testing.T, fakeBin, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fakeBin, "go"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func findLeakedMetaTempfiles(t *testing.T, binCacheDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(binCacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var leaked []string
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, ".tree.") || strings.Contains(name, ".source.") || strings.Contains(name, ".hash.") {
			leaked = append(leaked, name)
		}
	}
	return leaked
}

func TestLauncherCleansUpTreeTempfilesOnNormalAndInterruptedRun(t *testing.T) {
	repoRoot := findRepoRoot()
	launcher := filepath.Join(repoRoot, "yolo-packs", "tillr", "programs", "tillr-view", "run")

	home := t.TempDir()
	cacheDir := filepath.Join(home, "cache")
	binCacheDir := filepath.Join(cacheDir, "tillr", "bin")
	fakeBin := filepath.Join(home, "fakebin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(home, ".local", "share", "tillr")
	if err := os.MkdirAll(filepath.Join(root, "tillr-view"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tillr", "buildstamp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tillr-view", "go.mod"), []byte("module example.com/tillr-view\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tillr-view", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tillr", "buildstamp", "support-revision"), []byte("sha256:1111\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	okGoStub := `#!/bin/sh
if [ "$1" = build ]; then
  printf '%s\n' '#!/bin/sh' 'echo ok' > "$3"
  chmod +x "$3"
else
  exit 1
fi
`
	writeFakeGoStub(t, fakeBin, okGoStub)

	// 1. Normal cold run leaves zero .tree.<PID> / .source.<PID> / .hash.<PID> tempfiles.
	cmd := exec.Command(launcher)
	cmd.Dir = home
	cmd.Env = launcherTestEnv(home, cacheDir, fakeBin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("normal cold run failed: %v\n%s", err, out)
	}
	if leaked := findLeakedMetaTempfiles(t, binCacheDir); len(leaked) != 0 {
		t.Fatalf("normal run leaked metadata tempfiles: %v", leaked)
	}

	// Find the current-* prefix created in binCacheDir.
	entries, err := os.ReadDir(binCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	var currentBase string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "current-tillr-view-") && !strings.Contains(e.Name(), ".") {
			currentBase = e.Name()
			break
		}
	}
	if currentBase == "" {
		t.Fatalf("expected current-tillr-view-* symlink in %s", binCacheDir)
	}

	// 2. Interrupted run (SIGTERM while tree_fingerprint >"$tree_tmp" is active) leaves zero tempfiles.
	// Remove current.tree so the launcher takes the slow path and writes $current.tree.$$.
	if err := os.Remove(filepath.Join(binCacheDir, currentBase+".tree")); err != nil {
		t.Fatal(err)
	}
	realLS, err := exec.LookPath("ls")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "in-fingerprint")
	slowLS := fmt.Sprintf(`#!/bin/sh
if [ "${1:-}" = "-din" ]; then
  : > %q
  sleep 30
fi
exec %q "$@"
`, marker, realLS)
	lsStubPath := filepath.Join(fakeBin, "ls")
	if err := os.WriteFile(lsStubPath, []byte(slowLS), 0o755); err != nil {
		t.Fatal(err)
	}

	interrupted := exec.Command(launcher)
	interrupted.Dir = home
	interrupted.Env = launcherTestEnv(home, cacheDir, fakeBin)
	interrupted.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var intrStderr bytes.Buffer
	interrupted.Stderr = &intrStderr
	if err := interrupted.Start(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Minute)
	for {
		if _, statErr := os.Stat(marker); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = procgroup.Kill(interrupted.Process.Pid)
			_ = interrupted.Wait()
			t.Fatalf("timed out waiting for launcher to enter tree_fingerprint; stderr=%s", intrStderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := procgroup.Signal(interrupted.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM process group: %v", err)
	}
	if err := interrupted.Wait(); err == nil {
		t.Fatalf("expected interrupted launcher to exit non-zero")
	}
	if leaked := findLeakedMetaTempfiles(t, binCacheDir); len(leaked) != 0 {
		t.Fatalf("interrupted run leaked metadata tempfiles: %v", leaked)
	}
	if err := os.Remove(lsStubPath); err != nil {
		t.Fatal(err)
	}

	// 3. Stale dead-PID tempfiles (e.g. from SIGKILL, older than the 60s mtime guard)
	// are pruned opportunistically on next launch, while fresh foreign-PID and live-PID
	// tempfiles are left intact.
	deadPID := deadPIDString(t)
	freshForeignPID := "999998"
	livePID := strconv.Itoa(os.Getpid())
	staleFiles := []string{
		currentBase + ".tree." + deadPID,
		currentBase + ".source." + deadPID,
		currentBase + ".hash." + deadPID,
	}
	staleTime := time.Now().Add(-2 * time.Minute)
	for _, f := range staleFiles {
		p := filepath.Join(binCacheDir, f)
		if err := os.WriteFile(p, []byte("stale\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, staleTime, staleTime); err != nil {
			t.Fatal(err)
		}
	}
	freshForeignFile := currentBase + ".tree." + freshForeignPID
	if err := os.WriteFile(filepath.Join(binCacheDir, freshForeignFile), []byte("fresh-foreign\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	liveFile := currentBase + ".tree." + livePID
	if err := os.WriteFile(filepath.Join(binCacheDir, liveFile), []byte("live\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pruneCmd := exec.Command(launcher)
	pruneCmd.Dir = home
	pruneCmd.Env = launcherTestEnv(home, cacheDir, fakeBin)
	if out, err := pruneCmd.CombinedOutput(); err != nil {
		t.Fatalf("launch after seeding stale files failed: %v\n%s", err, out)
	}
	for _, f := range staleFiles {
		if _, err := os.Stat(filepath.Join(binCacheDir, f)); !os.IsNotExist(err) {
			t.Fatalf("expected dead-PID stale tempfile %s to be pruned", f)
		}
	}
	if _, err := os.Stat(filepath.Join(binCacheDir, freshForeignFile)); err != nil {
		t.Fatalf("expected fresh foreign-PID tempfile %s to be preserved, got %v", freshForeignFile, err)
	}
	if _, err := os.Stat(filepath.Join(binCacheDir, liveFile)); err != nil {
		t.Fatalf("expected live-PID tempfile %s to be preserved, got %v", liveFile, err)
	}
}

func TestLauncherImmutablePackFastPathSkipsSourceWalk(t *testing.T) {
	repoRoot := findRepoRoot()
	launcher := filepath.Join(repoRoot, "yolo-packs", "tillr", "programs", "tillr-view", "run")

	realLS, err := exec.LookPath("ls")
	if err != nil {
		t.Fatal(err)
	}

	setupTree := func(t *testing.T, immutable bool) (home, root, cacheDir, fakeBin, lsLog string) {
		t.Helper()
		home = t.TempDir()
		cacheDir = filepath.Join(home, "cache")
		fakeBin = filepath.Join(home, "fakebin")
		lsLog = filepath.Join(home, "ls.log")
		if err := os.MkdirAll(fakeBin, 0o755); err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(home, ".local", "share", "tillr")
		for rel, content := range map[string]string{
			"tillr-view/go.mod":                 "module example.com/tillr-view\n\ngo 1.24\n",
			"tillr-view/main.go":                "package main\nfunc main() {}\n",
			"tillr-view/pkg/alpha.go":           "package pkg\n",
			"tillr-drain/sub/beta.go":           "package sub\n",
			"tillr/buildstamp/support-revision": "sha256:aaaa\n",
		} {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if immutable {
			if err := os.WriteFile(filepath.Join(root, ".pack-stamp"), []byte("pack-v1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		okGoStub := `#!/bin/sh
if [ "$1" = build ]; then
  printf '%s\n' '#!/bin/sh' 'echo ok' > "$3"
  chmod +x "$3"
else
  exit 1
fi
`
		writeFakeGoStub(t, fakeBin, okGoStub)
		return home, root, cacheDir, fakeBin, lsLog
	}

	installLSSpy := func(t *testing.T, fakeBin, lsLog string) {
		t.Helper()
		spy := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
exec %q "$@"
`, lsLog, realLS)
		if err := os.WriteFile(filepath.Join(fakeBin, "ls"), []byte(spy), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("immutable-pack-skips-source-ls-sweep", func(t *testing.T) {
		home, root, cacheDir, fakeBin, lsLog := setupTree(t, true)

		// Cold build.
		cmd := exec.Command(launcher)
		cmd.Dir = home
		cmd.Env = launcherTestEnv(home, cacheDir, fakeBin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cold build failed: %v\n%s", err, out)
		}

		// Failing go ensures the warm run uses the fast path; ls spy records all ls args.
		writeFakeGoStub(t, fakeBin, "#!/bin/sh\nexit 99\n")
		installLSSpy(t, fakeBin, lsLog)

		warm := exec.Command(launcher)
		warm.Dir = home
		warm.Env = append(launcherTestEnv(home, cacheDir, fakeBin), "TILLR_LAUNCHER_VERBOSE=1")
		var stdout, stderr bytes.Buffer
		warm.Stdout = &stdout
		warm.Stderr = &stderr
		if err := warm.Run(); err != nil {
			t.Fatalf("warm immutable run failed: %v\nstderr=%s", err, stderr.String())
		}
		if !strings.Contains(stderr.String(), "reused") {
			t.Fatalf("expected warm reuse, got stderr=%s", stderr.String())
		}

		logged, err := os.ReadFile(lsLog)
		if err != nil {
			t.Fatalf("reading ls spy log: %v", err)
		}
		logText := string(logged)
		for _, forbidden := range []string{"main.go", "alpha.go", "beta.go", "go.mod"} {
			if strings.Contains(logText, forbidden) {
				t.Fatalf("immutable fast path unexpectedly walked source file %q in ls -din:\n%s", forbidden, logText)
			}
		}
		if !strings.Contains(logText, ".pack-stamp") {
			t.Fatalf("expected immutable fast path to stat .pack-stamp, got:\n%s", logText)
		}

		// Updating .pack-stamp invalidates the immutable fast path.
		if err := os.WriteFile(filepath.Join(root, ".pack-stamp"), []byte("pack-v2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "tillr-view", "main.go"), []byte("package main\nfunc main() { println(2) }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		okGoStub := `#!/bin/sh
if [ "$1" = build ]; then
  printf '%s\n' '#!/bin/sh' 'echo v2' > "$3"
  chmod +x "$3"
else
  exit 1
fi
`
		writeFakeGoStub(t, fakeBin, okGoStub)
		rebuilt := exec.Command(launcher)
		rebuilt.Dir = home
		rebuilt.Env = launcherTestEnv(home, cacheDir, fakeBin)
		out, err := rebuilt.Output()
		if err != nil {
			t.Fatalf("rebuild after .pack-stamp update failed: %v", err)
		}
		if strings.TrimSpace(string(out)) != "v2" {
			t.Fatalf("expected rebuilt v2 binary after .pack-stamp update, got %q", string(out))
		}
	})

	t.Run("mutable-tree-keeps-full-fingerprint", func(t *testing.T) {
		home, _, cacheDir, fakeBin, lsLog := setupTree(t, false)

		cmd := exec.Command(launcher)
		cmd.Dir = home
		cmd.Env = launcherTestEnv(home, cacheDir, fakeBin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cold build failed: %v\n%s", err, out)
		}

		writeFakeGoStub(t, fakeBin, "#!/bin/sh\nexit 99\n")
		installLSSpy(t, fakeBin, lsLog)

		warm := exec.Command(launcher)
		warm.Dir = home
		warm.Env = launcherTestEnv(home, cacheDir, fakeBin)
		if out, err := warm.CombinedOutput(); err != nil {
			t.Fatalf("warm mutable run failed: %v\n%s", err, out)
		}
		logged, err := os.ReadFile(lsLog)
		if err != nil {
			t.Fatalf("reading ls spy log: %v", err)
		}
		logText := string(logged)
		for _, expected := range []string{"main.go", "alpha.go", "beta.go"} {
			if !strings.Contains(logText, expected) {
				t.Fatalf("mutable tree should still fingerprint %q, got:\n%s", expected, logText)
			}
		}
	})
}

// deadPIDString returns a PID that no process currently holds. A fixed number
// can belong to a live process when pid_max is large, so it is probed.
func deadPIDString(t *testing.T) string {
	t.Helper()
	for pid := 4000000; pid > 3000000; pid-- {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return strconv.Itoa(pid)
		}
	}
	t.Fatal("no dead PID found")
	return ""
}
