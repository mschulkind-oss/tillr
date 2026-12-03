package run_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestResolveTillrRunBinPackCache(t *testing.T) {
	const hash16 = "0123456789abcdef"
	const hash64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	t.Run("current-tillr-drain sibling resolves current-tillr-run", func(t *testing.T) {
		dir := t.TempDir()
		drainExe := writeExecStub(t, filepath.Join(dir, "current-tillr-drain-"+hash16))
		runExe := writeExecStub(t, filepath.Join(dir, "current-tillr-run-"+hash16))
		if got := run.ResolveTillrRunBin(drainExe, ""); got != runExe {
			t.Fatalf("ResolveTillrRunBin(%q) = %q, want %q", drainExe, got, runExe)
		}
	})

	t.Run("tillr-drain-64hex sibling resolves tillr-run-64hex", func(t *testing.T) {
		dir := t.TempDir()
		drainExe := writeExecStub(t, filepath.Join(dir, "tillr-drain-"+hash64))
		runExe := writeExecStub(t, filepath.Join(dir, "tillr-run-"+hash64))
		if got := run.ResolveTillrRunBin(drainExe, ""); got != runExe {
			t.Fatalf("ResolveTillrRunBin(%q) = %q, want %q", drainExe, got, runExe)
		}
	})

	t.Run("current-tillr-run executable resolves itself", func(t *testing.T) {
		dir := t.TempDir()
		runExe := writeExecStub(t, filepath.Join(dir, "current-tillr-run-"+hash16))
		if got := run.ResolveTillrRunBin(runExe, ""); got != runExe {
			t.Fatalf("ResolveTillrRunBin(%q) = %q, want %q", runExe, got, runExe)
		}
	})

	t.Run("tillr-run-64hex executable resolves itself", func(t *testing.T) {
		dir := t.TempDir()
		runExe := writeExecStub(t, filepath.Join(dir, "tillr-run-"+hash64))
		if got := run.ResolveTillrRunBin(runExe, ""); got != runExe {
			t.Fatalf("ResolveTillrRunBin(%q) = %q, want %q", runExe, got, runExe)
		}
	})

	t.Run("PATH lookup excludes lane shims/bin directory", func(t *testing.T) {
		root := t.TempDir()
		shimBin := filepath.Join(root, "durable", "shims", "bin")
		writeExecStub(t, filepath.Join(shimBin, "tillr-run"))
		realBinDir := filepath.Join(root, "real", "bin")
		realRun := writeExecStub(t, filepath.Join(realBinDir, "tillr-run"))
		otherExe := writeExecStub(t, filepath.Join(root, "other", "worker"))

		pathEnv := shimBin + string(os.PathListSeparator) + realBinDir
		if got := run.ResolveTillrRunBin(otherExe, pathEnv); got != realRun {
			t.Fatalf("ResolveTillrRunBin(%q, %q) = %q, want %q", otherExe, pathEnv, got, realRun)
		}
	})
}

var (
	packTestRunBinOnce sync.Once
	packTestRunBinPath string
	packTestRunBinErr  error
)

func builtPackTestRunBin(t *testing.T) string {
	t.Helper()
	packTestRunBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-run-pack-test-")
		if err != nil {
			packTestRunBinErr = err
			return
		}
		bin := filepath.Join(dir, "tillr-run")
		cmd := exec.Command("go", "build", "-o", bin, "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			packTestRunBinErr = os.ErrInvalid
			t.Logf("go build tillr-run: %v\n%s", err, out)
			return
		}
		packTestRunBinPath = bin
	})
	if packTestRunBinErr != nil {
		t.Fatal(packTestRunBinErr)
	}
	return packTestRunBinPath
}

func TestExecSetsTillrRunBinFromContentHashedBinary(t *testing.T) {
	srcBin := builtPackTestRunBin(t)
	t.Setenv("TILLR_RUN_BIN", "")

	tmp := t.TempDir()
	cacheDir := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const hash16 = "0123456789abcdef"
	hashedRunBin := filepath.Join(cacheDir, "current-tillr-run-"+hash16)
	rawBin, err := os.ReadFile(srcBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hashedRunBin, rawBin, 0o755); err != nil {
		t.Fatal(err)
	}

	storePath := filepath.Join(tmp, "store.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	laneRoot := filepath.Join(tmp, "lanes")
	outFile := filepath.Join(tmp, "observed-run-bin.txt")
	req := run.Request{
		RunID:      "run-hashed-bin",
		LaneID:     "lane-hashed-bin",
		Backend:    "command",
		Command:    []string{"/bin/sh", "-c", `printf '%s' "${TILLR_RUN_BIN:-}" > "` + outFile + `"`},
		WorkingDir: ".",
	}
	reqPayload, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	reqBody, err := json.Marshal(record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "run.request",
		ID:            "req-hashed-bin",
		Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
		CreatedAt:     time.Now().UTC(),
		Payload:       reqPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	reqFile := filepath.Join(tmp, "request.json")
	if err := os.WriteFile(reqFile, reqBody, 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(hashedRunBin, "exec",
		"--store", storePath,
		"--lane-root", laneRoot,
		"--input", reqFile,
		"--now", time.Now().UTC().Format(time.RFC3339Nano),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s exec: %v\n%s", hashedRunBin, err, out)
	}

	gotBytes, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(gotBytes))
	if got != hashedRunBin {
		t.Fatalf("child TILLR_RUN_BIN = %q, want %q", got, hashedRunBin)
	}
}

func writeExecStub(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
