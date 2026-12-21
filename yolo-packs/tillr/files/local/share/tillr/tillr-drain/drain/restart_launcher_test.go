package drain_test

// The restart through the shipped pack launcher, not a stand-in for it: the launcher script
// in yolo-packs/tillr/programs is run against a scratch-rendered copy of the delivered source
// tree, exactly as a host's ~/.local/share/tillr is, so a launcher that loses its
// TILLR_LAUNCHER export or its resolve mode fails here.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// renderedPack copies the delivered tree into a scratch home and answers the environment a
// launcher needs there. The Go caches stay the shared default ones, named explicitly because
// the launcher's HOME is the scratch.
func renderedPack(t *testing.T) (home string, env []string) {
	t.Helper()
	home = scratch(t, "rendered-home")
	source, err := filepath.Abs(filepath.Join("..", "..", "..", "yolo-packs", "tillr", "files", "local", "share", "tillr"))
	if err != nil {
		t.Fatal(err)
	}
	share := filepath.Join(home, ".local", "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-r", source, filepath.Join(share, "tillr")).CombinedOutput(); err != nil {
		t.Fatalf("rendering the pack tree: %v: %s", err, out)
	}
	goEnv := func(name string) string {
		out, err := exec.Command("go", "env", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	base := gitEnv()
	kept := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_CEILING_DIRECTORIES", "GIT_CONFIG_GLOBAL", "TILLR_SOURCE_ROOT",
			"TILLR_LAUNCHER_RESOLVE", "TILLR_LAUNCHER_PREBUILD", "TILLR_LAUNCHER_VERBOSE":
			continue
		}
		kept = append(kept, entry)
	}
	configDir := filepath.Join(home, "empty-config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env = append(kept, "HOME="+home, "XDG_CONFIG_HOME="+configDir,
		"GIT_CONFIG_GLOBAL="+filepath.Join(configDir, "gitconfig"),
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(home),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"GOCACHE="+goEnv("GOCACHE"), "GOMODCACHE="+goEnv("GOMODCACHE"), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local", "GOPROXY=off", "PATH="+pathWithoutDrainBinary())
	return home, env
}

func launcherPath(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "yolo-packs", "tillr", "programs", name, "run"))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func buildLineCount(path string) int {
	raw, _ := os.ReadFile(path)
	return len(buildLines(string(raw)))
}

// loopReadyForRestart reports whether the loop has finished its startup writes
// (migration, WAL creation, build publication, session setup, document sync, and
// first tick) and entered its idle trigger wait, so a restart request does not
// collide with the loop's startup writers.
func loopReadyForRestart(path string) bool {
	raw, _ := os.ReadFile(path)
	text := string(raw)
	return len(buildLines(text)) == 1 && strings.Contains(text, "waiting for a trigger")
}

func TestRestartThroughTheShippedLauncherMovesOntoChangedSourceAndAnswersAlreadyCurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	home, env := renderedPack(t)
	launcher := launcherPath(t, "tillr-drain")
	resolved := exec.Command(launcher, "loop", "--help")
	resolved.Dir = home
	resolved.Env = append(env, "TILLR_LAUNCHER_RESOLVE=1")
	resolvedPath, err := resolved.CombinedOutput()
	if err != nil {
		t.Fatalf("resolving the rendered tillr-drain launcher: %v: %s", err, resolvedPath)
	}
	if !strings.Contains(filepath.ToSlash(strings.TrimSpace(string(resolvedPath))), filepath.ToSlash(filepath.Join(home, ".local", "share", "tillr"))) {
		t.Fatalf("launcher resolved %q, want rendered install under %q", strings.TrimSpace(string(resolvedPath)), home)
	}
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store)
	policy := filepath.Join(scratch(t, "launcher-policy"), "policy.json")
	raw, _ := json.Marshal(f.policy)
	writeFile(t, policy, string(raw))
	out := filepath.Join(scratch(t, "launcher-out"), "loop.out")
	outFile, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()
	briefTemplate, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(launcher, "loop", "--root", f.root, "--store", f.store, "--lane-root", f.laneRoot, "--lanes", "1", "--policy", policy, "--run-bin", sibling(t, "run"), "--item-bin", sibling(t, "item"), "--brief-template", briefTemplate, "--gate", always(t, "gate", 0), "--land", always(t, "land", 0), "--verdict", always(t, "verdict", 0))
	cmd.Dir = home
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = outFile, outFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(hangGuard)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for !ok() {
			if cmd.Process != nil && procExited(cmd.Process.Pid) {
				waitErr := cmd.Wait()
				body, _ := os.ReadFile(out)
				t.Fatalf("loop exited (%v) while waiting for %s:\n%s", waitErr, what, body)
			}
			if time.Now().After(deadline) {
				body, _ := os.ReadFile(out)
				t.Fatalf("timed out waiting for %s:\n%s", what, body)
			}
			<-tick.C
		}
	}
	waitFor("the launcher-built loop to finish startup", func() bool { return loopReadyForRestart(out) })
	restartVia := func() string {
		t.Helper()
		c := exec.Command(launcher, "restart", "--root", f.root, "--store", f.store, "--wait")
		c.Dir = home
		c.Env = env
		answer, err := c.CombinedOutput()
		if err != nil {
			body, _ := os.ReadFile(out)
			t.Fatalf("restart: %v: %s\n%s", err, answer, body)
		}
		return string(answer)
	}
	// Unchanged source: the launcher names the binary already running.
	if answer := restartVia(); !strings.Contains(answer, "already-current") {
		t.Fatalf("unchanged source answered %q", answer)
	}
	if n := buildLineCount(out); n != 1 {
		t.Fatalf("an already-current answer restarted the loop: %d build lines", n)
	}
	// Changed source in the rendered tree: the next launch of the program would build it,
	// and a restart must move the running loop onto it.
	changed := filepath.Join(home, ".local", "share", "tillr", "tillr-drain", "drain", "build.go")
	body, err := os.ReadFile(changed)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(body), `"no-revision"`, `"new-build-no-revision"`, 1)
	if edited == string(body) {
		t.Fatal("changed source did not contain no-revision to edit")
	}
	if err := os.WriteFile(changed, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	editedBody, err := os.ReadFile(changed)
	if err != nil {
		t.Fatal(err)
	}
	if string(editedBody) == string(body) {
		t.Fatal("editing the rendered source changed no bytes")
	}
	if answer := restartVia(); !strings.Contains(answer, "restarted") {
		t.Fatalf("changed source answered %q", answer)
	}
	lines := buildLines(func() string { b, _ := os.ReadFile(out); return string(b) }())
	if len(lines) != 2 || lines[0] == lines[1] {
		t.Fatalf("build lines = %v, want a new build", lines)
	}
	if err := exec.Command("kill", "-0", strconv.Itoa(cmd.Process.Pid)).Run(); err != nil {
		t.Fatal("the loop's process id did not survive the restart")
	}
}

func TestRestartAfterStartupWriteLockHoldRecordsRequest(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store)
	policy := filepath.Join(scratch(t, "lock-hold-policy"), "policy.json")
	raw, _ := json.Marshal(f.policy)
	writeFile(t, policy, string(raw))
	out := filepath.Join(scratch(t, "lock-hold-out"), "loop.out")
	outFile, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()

	// Wrap the real item binary so startup sync holds the store's write lock
	// longer than SQLite's 5s DefaultBusyTimeout before delegating.
	holdDir := scratch(t, "lock-hold-marker")
	lockedMarker := filepath.Join(holdDir, "locked")
	holdMarker := filepath.Join(holdDir, "held")
	realItem := sibling(t, "item")
	itemWrapper := stub(t, "item-hold", `
if [ "${1:-}" = "sync" ] && [ ! -f "$TILLR_TEST_HOLD_MARKER" ]; then
	python3 - "$TILLR_TEST_HOLD_STORE" "$TILLR_TEST_HOLD_LOCKED" "$TILLR_TEST_HOLD_MARKER" <<'PY'
import sqlite3, sys, time
store_path, locked_path, marker = sys.argv[1], sys.argv[2], sys.argv[3]
db = sqlite3.connect(store_path, timeout=30.0, isolation_level=None)
db.execute("BEGIN IMMEDIATE")
start = time.monotonic()
with open(locked_path, "w") as fh:
    fh.write("locked\n")
time.sleep(5.5)
elapsed = time.monotonic() - start
db.execute("COMMIT")
db.close()
with open(marker, "w") as fh:
    fh.write(f"{elapsed:.3f}\n")
PY
fi
exec "`+realItem+`" "$@"
`)
	cmd := exec.Command(drainBin(t), "loop", "--root", f.root, "--store", f.store, "--lane-root", f.laneRoot, "--lanes", "1", "--policy", policy, "--run-bin", sibling(t, "run"), "--item-bin", itemWrapper, "--brief-template", filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), "--gate", always(t, "gate", 0), "--land", always(t, "land", 0), "--verdict", always(t, "verdict", 0))
	cmd.Env = append(append(os.Environ(), f.env...), "PATH="+pathWithDrainBinary(t, drainBin(t)), "TILLR_TEST_HOLD_STORE="+f.store, "TILLR_TEST_HOLD_LOCKED="+lockedMarker, "TILLR_TEST_HOLD_MARKER="+holdMarker)
	cmd.Stdout, cmd.Stderr = outFile, outFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(hangGuard)
		for !ok() {
			if cmd.Process != nil && procExited(cmd.Process.Pid) {
				waitErr := cmd.Wait()
				body, _ := os.ReadFile(out)
				t.Fatalf("loop exited (%v) while waiting for %s:\n%s", waitErr, what, body)
			}
			if time.Now().After(deadline) {
				body, _ := os.ReadFile(out)
				t.Fatalf("timed out waiting for %s:\n%s", what, body)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitFor("the loop to finish startup", func() bool { return loopReadyForRestart(out) })
	c := exec.Command(drainBin(t), "restart", "--root", f.root, "--store", f.store, "--wait")
	answer, err := c.CombinedOutput()
	if err != nil {
		body, _ := os.ReadFile(out)
		t.Fatalf("restart: %v: %s\n%s", err, answer, body)
	}
	if !strings.Contains(string(answer), "restart-drain-") || !strings.Contains(string(answer), "already-current") {
		t.Fatalf("restart --wait answered %q", answer)
	}
	if _, err := os.Stat(lockedMarker); err != nil {
		t.Fatalf("startup lock marker missing: %v", err)
	}
	heldRaw, err := os.ReadFile(holdMarker)
	if err != nil {
		t.Fatalf("startup lock hold did not run: %v", err)
	}
	heldSec, err := strconv.ParseFloat(strings.TrimSpace(string(heldRaw)), 64)
	if err != nil || heldSec < 5.0 {
		t.Fatalf("injected lock hold = %q, want >= 5.0s", strings.TrimSpace(string(heldRaw)))
	}
}
