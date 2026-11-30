package installprefix_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/installprefix"
	"github.com/mschulkind-oss/tillr/packmirror"
)

// TestInstalledPrefixRunsOutsideTheCheckout installs the whole prefix as Homebrew lays it
// out (a versioned Cellar directory with symlinked entrypoints in a separate bin directory
// that is not on PATH), then drives the installed `tillr` inside an unrelated Git
// repository with TILLR_INSTALL_ROOT unset. Every sidecar and every sibling program must be
// found from the executable's own location.
func TestInstalledPrefixRunsOutsideTheCheckout(t *testing.T) {
	root := checkoutRoot(t)
	base := t.TempDir()
	cellar := filepath.Join(base, "Cellar", "tillr", "0.0.0-test")
	linkBin := filepath.Join(base, "homebrew", "bin")

	if err := installprefix.Install(installprefix.Options{Root: root, Prefix: cellar}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkBin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range installprefix.Programs {
		if err := os.Symlink(filepath.Join(cellar, "bin", p.Name), filepath.Join(linkBin, p.Name)); err != nil {
			t.Fatal(err)
		}
	}
	share := filepath.Join(cellar, "share", "tillr")

	t.Run("manifest covers every installed file", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(share, "INSTALL_MANIFEST"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasSuffix(raw, []byte("\n")) {
			t.Error("INSTALL_MANIFEST is not newline-terminated")
		}
		listed := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		if !sort.StringsAreSorted(listed) {
			t.Error("INSTALL_MANIFEST is not sorted, so it is not deterministic")
		}
		var installed []string
		err = filepath.WalkDir(cellar, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(cellar, path)
			installed = append(installed, filepath.ToSlash(rel))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(installed)
		if strings.Join(listed, "\n") != strings.Join(installed, "\n") {
			t.Errorf("INSTALL_MANIFEST lists\n%s\nbut the prefix holds\n%s", strings.Join(listed, "\n"), strings.Join(installed, "\n"))
		}
		if len(installed) < len(installprefix.Programs) {
			t.Errorf("prefix holds %d files, fewer than the %d programs", len(installed), len(installprefix.Programs))
		}
	})

	t.Run("no python3 under share", func(t *testing.T) {
		err := filepath.WalkDir(share, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if bytes.Contains(data, []byte("python3")) {
				t.Errorf("%s mentions python3", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("support revision matches the source and the binaries", func(t *testing.T) {
		want, err := packmirror.ComputeSupportRevision(root)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(share, "tillr", "buildstamp", "support-revision"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want+"\n" {
			t.Fatalf("support-revision = %q, want %q", got, want+"\n")
		}
		// tillr-drain refuses to start when its compiled-in revision differs from the
		// install root's file, but only when TILLR_INSTALL_ROOT names that root.
		env := installedEnv(t, base)
		env = append(env, "TILLR_INSTALL_ROOT="+share)
		repo := newRepo(t, base, "parity")
		policy := stubPolicy(t, base, share)
		store := filepath.Join(repo, ".tillr", "state.db")
		if out, err := run(t, repo, env, filepath.Join(linkBin, "tillr"), "store", "init", "--store", store); err != nil {
			t.Fatalf("store init: %v\n%s", err, out)
		}
		out, err := run(t, repo, env, filepath.Join(linkBin, "tillr"), "drain", "loop", "--root", repo,
			"--store", store, "--policy", policy, "--gate", "tillr-loop gate --gate-program true",
			"--land", "tillr-loop land", "--verdict", "tillr-loop verdict", "--check", "--no-notify")
		if err != nil {
			t.Fatalf("tillr drain loop --check against the installed root: %v\n%s", err, out)
		}
	})

	t.Run("symlinked entrypoints drive a repository outside the checkout", func(t *testing.T) {
		repo := newRepo(t, base, "smoke")
		env := installedEnv(t, base)
		tillr := filepath.Join(linkBin, "tillr")
		for _, e := range env {
			if strings.HasPrefix(e, "TILLR_INSTALL_ROOT=") || strings.Contains(e, linkBin) {
				t.Fatalf("test environment leaks %s", e)
			}
		}
		policy := stubPolicy(t, base, share)
		checks := filepath.Join(repo, "checks")
		rules := filepath.Join(repo, "rules")
		for _, dir := range []string{checks, rules} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		decl := `{"id":"ok","label":"ok","command":["true"],"scope":"tree","tier":"fast","budget_ms":200,"reads":["."],"tools":["true"]}`
		if err := os.WriteFile(filepath.Join(checks, "ok.json"), []byte(decl), 0o644); err != nil {
			t.Fatal(err)
		}
		store := filepath.Join(repo, ".tillr", "state.db")

		if out, err := run(t, repo, env, tillr, "store", "init", "--store", store); err != nil {
			t.Fatalf("store init: %v\n%s", err, out)
		}

		out, err := run(t, repo, env, tillr, "doctor", "--root", repo, "--store", store, "--policy", policy, "--rules", rules, "--checks", checks)
		if err != nil {
			t.Fatalf("doctor: %v\n%s", err, out)
		}
		wantWorkflow := filepath.Join(share, "workflows", "planned-build@v1.json")
		if !strings.Contains(out, "planned-build@v1 ("+wantWorkflow+")") {
			t.Errorf("doctor did not resolve planned-build@v1 from %s:\n%s", wantWorkflow, out)
		}

		// A design request names a workflow that is not compiled in, so filing it reads the
		// installed workflows directory. It goes to its own store: the stub adapter answers
		// every run `blocked`, and a design workflow would restart on that without end.
		designStore := filepath.Join(repo, ".tillr", "design.db")
		if out, err := run(t, repo, env, tillr, "store", "init", "--store", designStore); err != nil {
			t.Fatalf("store init (design): %v\n%s", err, out)
		}
		out, err = runWithStdin(t, repo, env, "Add a line to a.txt.\n", tillr, "item", "request", "--store", designStore, "--root", repo, "--title", "design smoke", "--seat", "design")
		if err != nil || !strings.Contains(out, `"workflow":"scouted-design@v1"`) {
			t.Fatalf("item request did not resolve scouted-design@v1 from %s: %v\n%s", share, err, out)
		}
		out, err = runWithStdin(t, repo, env, "Add a line to a.txt.\n", tillr, "item", "request", "--store", store, "--root", repo, "--title", "build smoke")
		if err != nil || !strings.Contains(out, `"kind":"item.request"`) {
			t.Fatalf("item request: %v\n%s", err, out)
		}

		head := strings.TrimSpace(gitOut(t, repo, "rev-parse", "HEAD"))
		out, err = run(t, repo, env, tillr, "gate", "checks", "--base", head, "--head", head, "--worktree", repo,
			"--checks", checks, "--logs", filepath.Join(base, "gate-logs"), "--fast-tree")
		if err != nil || !strings.Contains(out, `"result":"pass"`) {
			t.Fatalf("gate checks: %v\n%s", err, out)
		}

		// `drain loop` has no --once flag; --exit-when-drained is its single pass: it stops
		// once nothing is dispatchable.
		marker := filepath.Join(base, "stub-ran")
		t.Setenv("STUB_MARKER", marker)
		out, err = run(t, repo, append(env, "STUB_MARKER="+marker), tillr, "drain", "loop", "--root", repo, "--store", store,
			"--policy", policy, "--gate", "tillr-loop gate --gate-program true", "--land", "tillr-loop land",
			"--verdict", "tillr-loop verdict", "--replay", "", "--lanes", "1", "--exit-when-drained",
			"--no-notify", "--questions-cmd", "true")
		if err != nil {
			t.Fatalf("drain loop: %v\n%s", err, out)
		}
		if !strings.Contains(out, "-> stub on") {
			t.Errorf("the loop dispatched nothing to the stub adapter:\n%s", out)
		}
		if !strings.Contains(out, "exe "+filepath.Join(cellar, "bin", "tillr-drain")) {
			t.Errorf("the loop did not report the Cellar executable as its own:\n%s", out)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("the stub adapter never ran: %v", err)
		}
	})
}

// installedEnv is the environment of someone who installed tillr and has not put it on
// PATH: no TILLR_* or Git variables, a private HOME, and only system directories on PATH.
func installedEnv(t *testing.T, base string) []string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{
		"PATH=" + filepath.Dir(git) + ":/usr/bin:/bin",
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_CONFIG_GLOBAL=" + filepath.Join(home, ".gitconfig"),
		"GIT_CONFIG_SYSTEM=/dev/null",
		"TMPDIR=" + os.TempDir(),
	}
}

func newRepo(t *testing.T, base, name string) string {
	t.Helper()
	repo := filepath.Join(base, name)
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "init", "-q", "-b", "main", ".")
	gitOut(t, repo, "config", "user.name", "Smoke Test")
	gitOut(t, repo, "config", "user.email", "smoke@example.com")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".tillr/\nchecks/\nrules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "add", ".")
	gitOut(t, repo, "commit", "-qm", "init")
	return repo
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func run(t *testing.T, dir string, env []string, name string, args ...string) (string, error) {
	t.Helper()
	return runWithStdin(t, dir, env, "", name, args...)
}

func runWithStdin(t *testing.T, dir string, env []string, stdin, name string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// stubPolicy writes a seat policy whose every seat runs one stub adapter, derived from the
// installed example policy so the shipped example is proved to parse. The stub's helper files
// come from the installed native adapter, so they are proved to ship executable.
func stubPolicy(t *testing.T, base, share string) string {
	t.Helper()
	dir := filepath.Join(base, "stub-adapter")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, helper := range []string{"ending-capability", "pause-kind", "extract-report"} {
		data, err := os.ReadFile(filepath.Join(share, "tillr-run", "backends", "native", helper))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, helper), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\n: > \"$STUB_MARKER\"\necho 'RESULT: blocked'\n"
	adapter := filepath.Join(dir, "run-stub")
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(share, "examples", "backend-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	var policy map[string]any
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	delete(policy, "example")
	policy["default_backend"] = "stub"
	policy["backends"] = map[string]any{"stub": map[string]any{"adapter": adapter, "model": "stub-model", "effort": "low"}}
	seats := policy["seats"].(map[string]any)
	for seat := range seats {
		seats[seat] = "stub"
	}
	policy["escalate"] = map[string]any{"build": []string{"stub"}, "triage": []string{}}
	out, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "policy.json")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
