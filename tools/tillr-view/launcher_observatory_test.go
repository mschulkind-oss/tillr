package main_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	sharedNoObsOnce sync.Once
	sharedNoObsBin  string
	sharedNoObsErr  error
)

// seedNoObsLauncherCache builds the unmodified pack tree once per test binary
// through the shipped launcher with node/npm omitted, and links the resulting
// digest-named executable into home's launcher cache. Both the no-node launcher
// test and the initial launch of the restart test share that build instead of
// compiling the same unmodified source tree twice.
func seedNoObsLauncherCache(t *testing.T, home string) {
	t.Helper()
	sharedNoObsOnce.Do(func() {
		dir, err := os.MkdirTemp(os.Getenv("TILLR_VIEW_TEST_SHARED_ROOT"), "launcher-no-obs-")
		if err != nil {
			sharedNoObsErr = err
			return
		}
		buildHome := filepath.Join(dir, "home")
		share := filepath.Join(buildHome, ".local", "share")
		if err := os.MkdirAll(share, 0o755); err != nil {
			sharedNoObsErr = err
			return
		}
		source, err := filepath.Abs(filepath.Join("..", "..", "yolo-packs", "tillr", "files", "local", "share", "tillr"))
		if err != nil {
			sharedNoObsErr = err
			return
		}
		if _, err := exec.Command("cp", "-r", source, filepath.Join(share, "tillr")).CombinedOutput(); err != nil {
			sharedNoObsErr = err
			return
		}
		launcher, err := filepath.Abs(filepath.Join("..", "..", "yolo-packs", "tillr", "programs", "tillr-view", "run"))
		if err != nil {
			sharedNoObsErr = err
			return
		}
		env := append(noNodeEnv(t, dir, buildHome), "TILLR_LAUNCHER_RESOLVE=1")
		cmd := exec.Command(launcher)
		cmd.Dir = buildHome
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				sharedNoObsErr = fmt.Errorf("%v: %s", err, ee.Stderr)
			} else {
				sharedNoObsErr = err
			}
			return
		}
		sharedNoObsBin = strings.TrimSpace(string(out))
	})
	if sharedNoObsErr != nil {
		t.Fatalf("building shared no-observatory launcher binary: %v", sharedNoObsErr)
	}
	if sharedNoObsBin == "" {
		t.Fatal("shared no-observatory launcher binary path was empty")
	}
	dstDir := filepath.Join(home, ".cache", "tillr", "bin")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dstDir, filepath.Base(sharedNoObsBin))
	if err := os.Link(sharedNoObsBin, dst); err != nil {
		raw, rerr := os.ReadFile(sharedNoObsBin)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if werr := os.WriteFile(dst, raw, 0o755); werr != nil {
			t.Fatal(werr)
		}
	}
	if _, err := os.Stat(sharedNoObsBin + ".obs"); err == nil {
		if werr := os.WriteFile(dst+".obs", nil, 0o644); werr != nil {
			t.Fatal(werr)
		}
	}
}

func stubPlanner(t *testing.T, dir string) string {
	t.Helper()
	planner := filepath.Join(dir, "tillr-drain")
	if err := os.WriteFile(planner, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("writing stub planner: %v", err)
	}
	return planner
}

func renderPackTree(t *testing.T) (dir, home, launcher, planner string) {
	t.Helper()
	dir = viewScratch(t)
	home = filepath.Join(dir, "home")
	share := filepath.Join(home, ".local", "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs(filepath.Join("..", "..", "yolo-packs", "tillr", "files", "local", "share", "tillr"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-r", source, filepath.Join(share, "tillr")).CombinedOutput(); err != nil {
		t.Fatalf("rendering the pack tree: %v: %s", err, out)
	}
	launcher, err = filepath.Abs(filepath.Join("..", "..", "yolo-packs", "tillr", "programs", "tillr-view", "run"))
	if err != nil {
		t.Fatal(err)
	}
	planner = stubPlanner(t, dir)
	return dir, home, launcher, planner
}

func launcherBaseEnv(t *testing.T, home string) []string {
	t.Helper()
	return []string{
		"HOME=" + home,
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"GOCACHE=" + goEnvVal(t, "GOCACHE"),
		"GOMODCACHE=" + goEnvVal(t, "GOMODCACHE"),
		"GOFLAGS=-trimpath -mod=mod",
		"GOTOOLCHAIN=local",
		"GOPROXY=off",
	}
}

// noNodeEnv builds an environment with a minimal PATH that omits node and npm,
// so the shipped launcher takes its no-toolchain path without running npm.
func noNodeEnv(t *testing.T, dir, home string) []string {
	t.Helper()
	noNodeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(noNodeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	goBin := filepath.Join(goEnvVal(t, "GOROOT"), "bin", "go")
	if info, err := os.Stat(goBin); err == nil && !info.IsDir() {
		_ = os.Symlink(goBin, filepath.Join(noNodeBin, "go"))
	} else if p, err := exec.LookPath("go"); err == nil {
		_ = os.Symlink(p, filepath.Join(noNodeBin, "go"))
	}
	for _, tool := range []string{"sh", "cat", "ls", "sort", "xargs", "sha256sum", "shasum", "cut", "mkdir", "mv", "rm", "ln"} {
		if p, ok := lookUpSystemTool(tool); ok {
			_ = os.Symlink(p, filepath.Join(noNodeBin, tool))
		}
	}
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PATH="+noNodeBin)
	return append(env, launcherBaseEnv(t, home)...)
}

func lookUpSystemTool(tool string) (string, bool) {
	for _, dir := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
		p := filepath.Join(dir, tool)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p, true
		}
	}
	p, err := exec.LookPath(tool)
	return p, err == nil
}

func goEnvVal(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

const hangGuard = 5 * time.Minute

func waitForFrontEnd(t *testing.T, base, outPath string) string {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for {
		resp, err := http.Get(base + "/api/v1/snapshot")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var parsed struct {
				Snapshot struct {
					Build struct {
						FrontEnd string `json:"front_end"`
					} `json:"build"`
				} `json:"snapshot"`
			}
			if json.Unmarshal(body, &parsed) == nil && parsed.Snapshot.Build.FrontEnd != "" {
				return parsed.Snapshot.Build.FrontEnd
			}
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(outPath)
			t.Fatalf("the launcher-built server never answered:\n%s", raw)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func makeReadOnlyTree(t *testing.T, root string) {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(p, info.Mode().Perm()&^0o222)
	})
	if err != nil {
		t.Fatalf("chmod files read-only under %s: %v", root, err)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		info, err := os.Stat(dirs[i])
		if err != nil {
			t.Fatalf("stat dir %s: %v", dirs[i], err)
		}
		if err := os.Chmod(dirs[i], info.Mode().Perm()&^0o222); err != nil {
			t.Fatalf("chmod dir read-only %s: %v", dirs[i], err)
		}
	}
	t.Cleanup(func() {
		for _, d := range dirs {
			_ = os.Chmod(d, 0o755)
		}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(p, 0o755)
			} else {
				_ = os.Chmod(p, 0o644)
			}
			return nil
		})
	})
}

func TestShippedLauncherServesObservatoryWithoutNodeOnReadOnlyInstall(t *testing.T) {
	t.Parallel()

	dir, home, launcher, planner := renderPackTree(t)
	installRoot := filepath.Join(home, ".local", "share", "tillr")
	makeReadOnlyTree(t, installRoot)
	env := noNodeEnv(t, dir, home)

	store := fixture(t)
	outPath := filepath.Join(dir, "serve.out")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()

	cmd := exec.Command(launcher, "serve", "--store", store, "--addr", "127.0.0.1:0", "--perf-log", "off", "--tillr-drain", planner)
	cmd.Dir = home
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	base := waitForServedBaseURL(t, outPath)
	frontEnd := waitForFrontEnd(t, base, outPath)
	if frontEnd != "embedded" {
		raw, _ := os.ReadFile(outPath)
		t.Fatalf("snapshot.build.front_end = %q, want %q\n%s", frontEnd, "embedded", raw)
	}

	resp, err := http.Get(base + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200:\n%s", resp.StatusCode, page)
	}
	if !strings.Contains(strings.ToLower(string(page)), "<!doctype html>") {
		t.Fatalf("GET / did not return HTML:\n%s", page)
	}
}

func TestShippedLauncherServeRefusesWhenFrontEndMissing(t *testing.T) {
	t.Parallel()
	dir, home, launcher, planner := renderPackTree(t)
	distDir := filepath.Join(home, ".local", "share", "tillr", "tillr-view", "web", "dist")
	if err := os.RemoveAll(distDir); err != nil {
		t.Fatal(err)
	}
	env := noNodeEnv(t, dir, home)

	store := fixture(t)
	cmd := exec.Command(launcher, "serve", "--store", store, "--addr", "127.0.0.1:0", "--perf-log", "off", "--tillr-drain", planner)
	cmd.Dir = home
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected serve to refuse when front end is missing, but it exited 0:\n%s", out)
	}
	for _, want := range []string{
		"observatory front end is missing",
		filepath.Join("web", "dist", "index.html"),
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("refusal output missing %q:\n%s", want, out)
		}
	}
}
