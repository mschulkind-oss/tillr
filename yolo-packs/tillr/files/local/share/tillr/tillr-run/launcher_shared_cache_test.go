package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPackLaunchersRunOwnTreeWhenCacheIsShared points two trees with different content at
// one install path and one cache directory, as two containers do. Each launcher must run
// the binary built from the tree it sees, and an unchanged tree must start without a build.
func TestPackLaunchersRunOwnTreeWhenCacheIsShared(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Dir(filepath.Dir(cwd))
	if filepath.Base(filepath.Dir(cwd)) != "tools" {
		t.Skip("launcher sources are not included in the installed module")
	}
	modOf := map[string]string{"tillr": "tillr-cli"}
	for _, name := range []string{"tillr", "tillr-drain", "tillr-gate", "tillr-item", "tillr-land", "tillr-loop", "tillr-run", "tillr-store", "tillr-trace", "tillr-view", "tillr-watch"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, ".local", "share", "tillr")
			mod := name
			if m, ok := modOf[name]; ok {
				mod = m
			}
			fakebin := filepath.Join(home, "bin")
			if err := os.MkdirAll(fakebin, 0o755); err != nil {
				t.Fatal(err)
			}
			// The stub go builds a program that prints the tree marker read at build time.
			goStub := "#!/bin/sh\nif [ \"$1\" = build ]; then\n  m=$(cat \"$PWD/../marker.json\")\n" +
				"  printf '%s\\n' '#!/bin/sh' \"echo $m\" > \"$3\"\n  chmod +x \"$3\"\nelse exit 1; fi\n"
			if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
				t.Fatal(err)
			}
			launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", name, "run")
			invoke := func() string {
				cmd := exec.Command(launcher)
				cmd.Dir = home
				var env []string
				for _, kv := range os.Environ() {
					if !strings.HasPrefix(kv, "TILLR_INSTALL_ROOT=") && !strings.HasPrefix(kv, "TILLR_SOURCE_ROOT=") {
						env = append(env, kv)
					}
				}
				cmd.Env = append(env, "HOME="+home, "XDG_CACHE_HOME="+filepath.Join(home, "cache"), "PATH="+fakebin+":"+os.Getenv("PATH"))
				out, err := cmd.Output()
				if err != nil {
					if ee, ok := err.(*exec.ExitError); ok {
						t.Fatalf("launcher: %v: %s", err, ee.Stderr)
					}
					t.Fatalf("launcher: %v", err)
				}
				return strings.TrimSpace(string(out))
			}
			// makeTree builds a tree holding marker with files dated in the past, as a tree
			// another container built earlier looks to this one. Building both trees before
			// swapping them into root guarantees distinct inodes rather than letting
			// RemoveAll + WriteFile reuse freed inodes with matching size and mtime.
			makeTree := func(dir, marker string, old time.Time) {
				if err := os.MkdirAll(filepath.Join(dir, mod), 0o755); err != nil {
					t.Fatal(err)
				}
				for _, p := range []string{filepath.Join(dir, "marker.json"), filepath.Join(dir, mod, "main.go")} {
					if err := os.WriteFile(p, []byte(marker), 0o644); err != nil {
						t.Fatal(err)
					}
					if err := os.Chtimes(p, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
				t.Fatal(err)
			}
			past := time.Now().Add(-time.Hour)
			treeA := filepath.Join(home, "tree-a")
			treeB := filepath.Join(home, "tree-b")
			makeTree(treeA, "alpha", past)
			makeTree(treeB, "bravo", past)

			if err := os.Rename(treeA, root); err != nil {
				t.Fatal(err)
			}
			if got := invoke(); got != "alpha" {
				t.Fatalf("tree A = %q, want alpha", got)
			}
			// Unchanged tree: the fast path runs with no go build (go now fails).
			if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte("#!/bin/sh\nexit 99\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if got := invoke(); got != "alpha" {
				t.Fatalf("warm tree A = %q, want alpha", got)
			}
			// A different tree at the same path, same cache, older than the link.
			if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(root, treeA); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(treeB, root); err != nil {
				t.Fatal(err)
			}
			if got := invoke(); got != "bravo" {
				t.Fatalf("tree B = %q, want bravo (ran the other tree's binary)", got)
			}
			if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte("#!/bin/sh\nexit 99\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if got := invoke(); got != "bravo" {
				t.Fatalf("warm tree B = %q, want bravo", got)
			}
		})
	}
}

func TestPackLauncherPruneStaleTmpsPreservesFreshForeignPidTmps(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Dir(filepath.Dir(cwd))
	if filepath.Base(filepath.Dir(cwd)) != "tools" {
		t.Skip("launcher sources are not included in the installed module")
	}
	home := t.TempDir()
	root := filepath.Join(home, ".local", "share", "tillr")
	if err := os.MkdirAll(filepath.Join(root, "tillr-drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tillr-drain", "main.go"), []byte("package main\nfunc main(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goStub := "#!/bin/sh\nif [ \"$1\" = build ]; then\n  printf '%s\\n' '#!/bin/sh' 'echo ok' > \"$3\"\n  chmod +x \"$3\"\nelse exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-drain", "run")
	cacheDir := filepath.Join(home, "cache", "tillr", "bin")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runLauncher := func() {
		cmd := exec.Command(launcher)
		cmd.Dir = home
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "TILLR_INSTALL_ROOT=") && !strings.HasPrefix(kv, "TILLR_SOURCE_ROOT=") {
				env = append(env, kv)
			}
		}
		cmd.Env = append(env, "HOME="+home, "XDG_CACHE_HOME="+filepath.Join(home, "cache"), "PATH="+fakebin+":"+os.Getenv("PATH"))
		if out, err := cmd.Output(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				t.Fatalf("launcher: %v: %s", err, ee.Stderr)
			}
			t.Fatalf("launcher: %v", err)
		} else if strings.TrimSpace(string(out)) != "ok" {
			t.Fatalf("launcher output = %q, want ok", strings.TrimSpace(string(out)))
		}
	}
	runLauncher()

	// Find the current-* symlink created by the first run.
	matches, err := filepath.Glob(filepath.Join(cacheDir, "current-tillr-drain-*"))
	if err != nil {
		t.Fatal(err)
	}
	var currentSlot string
	for _, m := range matches {
		if !strings.Contains(filepath.Base(m), ".") {
			currentSlot = m
			break
		}
	}
	if currentSlot == "" {
		t.Fatalf("no current-tillr-drain-* slot created in %s", cacheDir)
	}

	// Simulate a live foreign-namespace PID (non-existent in this PID namespace) with fresh mtime,
	// and a genuinely stale dead-PID tempfile (>60s old).
	freshTmps := []string{currentSlot + ".tree.999999", currentSlot + ".source.999999", currentSlot + ".hash.999999"}
	staleTmps := []string{currentSlot + ".tree.999998", currentSlot + ".source.999998", currentSlot + ".hash.999998"}
	for _, p := range freshTmps {
		if err := os.WriteFile(p, []byte("fresh"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-2 * time.Minute)
	for _, p := range staleTmps {
		if err := os.WriteFile(p, []byte("stale"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	runLauncher()

	for _, p := range freshTmps {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("fresh foreign-PID tempfile %s was unexpectedly pruned: %v", p, err)
		}
	}
	for _, p := range staleTmps {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("stale tempfile %s should have been pruned (stat err=%v)", p, err)
		}
	}
}
