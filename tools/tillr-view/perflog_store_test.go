package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runViewInDurable runs tillr-view with YOLO_DURABLE_DIR set to durable (or unset when
// empty), so a test controls where the default perf-log root lives.
func runViewInDurable(t *testing.T, durable string, args ...string) (int, []byte, string) {
	t.Helper()
	cmd := exec.Command(viewBinPath(t), args...)
	env := []string{"BOARD_DB=", "XDG_STATE_HOME=" + t.TempDir()}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "YOLO_DURABLE_DIR=") && !strings.HasPrefix(kv, "BOARD_DB=") && !strings.HasPrefix(kv, "XDG_STATE_HOME=") {
			env = append(env, kv)
		}
	}
	if durable != "" {
		env = append(env, "YOLO_DURABLE_DIR="+durable)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stdout.Bytes(), stderr.String()
	}
	if err != nil {
		t.Fatalf("running tillr-view %v: %v", args, err)
	}
	return 0, stdout.Bytes(), stderr.String()
}

// writePerfLog writes one server log under dir, the way `serve --perf-log` names it.
func writePerfLog(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "server-1.jsonl")
	if err := os.WriteFile(path, []byte(`{"kind":"startup","at":"2026-11-17T00:00:00Z"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// perf-log --store PATH reads the observatory logs of the repository the store belongs
// to: <root>/.yolo/durable/tillr-observatory/logs, where `just observatory` writes them.
//
// Negative control: a store whose repository has no logs is refused with that same
// directory named, so the empty answer cannot pass for a read of some other log.
func TestPerfLogStoreReadsTheStoreRepositoriesLogs(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, ".tillr", "state.db")
	logDir := filepath.Join(root, ".yolo", "durable", "tillr-observatory", "logs", "server-a")
	logPath := writePerfLog(t, logDir)

	code, out, stderr := runViewInDurable(t, "", "perf-log", "--store", store, "--json", "--since", "0")
	if code != 0 {
		t.Fatalf("perf-log --store exited %d: %s", code, stderr)
	}
	var summary struct {
		Files []string `json:"files"`
	}
	if err := json.Unmarshal(out, &summary); err != nil {
		t.Fatalf("decoding perf-log: %v\n%s", err, out)
	}
	if len(summary.Files) != 1 || summary.Files[0] != logPath {
		t.Fatalf("perf-log --store read %v, want [%s]", summary.Files, logPath)
	}

	empty := filepath.Join(t.TempDir(), ".tillr", "state.db")
	code, _, stderr = runViewInDurable(t, "", "perf-log", "--store", empty)
	if code == 0 {
		t.Fatalf("perf-log --store with no logs exited 0")
	}
	wantDir := filepath.Join(filepath.Dir(filepath.Dir(empty)), ".yolo", "durable", "tillr-observatory", "logs")
	if !strings.Contains(stderr, wantDir) {
		t.Fatalf("refusal does not name the derived log directory %s: %s", wantDir, stderr)
	}
}

// An explicit --store overrides an ambient YOLO_DURABLE_DIR: the store's repository
// decides where the logs are, and the durable directory's logs are not read.
//
// Negative control: the durable directory holds a log too, and it is not in the answer.
func TestPerfLogStoreOverridesAmbientYoloDurableDir(t *testing.T) {
	root := t.TempDir()
	durable := t.TempDir()
	logPath := writePerfLog(t, filepath.Join(root, ".yolo", "durable", "tillr-observatory", "logs", "server-a"))
	writePerfLog(t, filepath.Join(durable, "tillr-observatory", "logs", "server-b"))

	code, out, stderr := runViewInDurable(t, durable, "perf-log", "--store", filepath.Join(root, ".tillr", "state.db"), "--json", "--since", "0")
	if code != 0 {
		t.Fatalf("perf-log --store exited %d: %s", code, stderr)
	}
	var summary struct {
		Files []string `json:"files"`
	}
	if err := json.Unmarshal(out, &summary); err != nil {
		t.Fatalf("decoding perf-log: %v\n%s", err, out)
	}
	if len(summary.Files) != 1 || summary.Files[0] != logPath {
		t.Fatalf("perf-log --store read %v, want [%s]", summary.Files, logPath)
	}
}

// --store names one source, so it cannot be combined with a log path.
//
// Negative control: the same --store alone is accepted (the first test).
func TestPerfLogStoreRefusesAPathBesideIt(t *testing.T) {
	code, _, stderr := runViewInDurable(t, "", "perf-log", "--store", filepath.Join(t.TempDir(), ".tillr", "state.db"), t.TempDir())
	if code != 2 {
		t.Fatalf("perf-log --store with a log path exited %d, want usage 2: %s", code, stderr)
	}
}
