package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func captureDispatch(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := dispatch(args)
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	outBytes, _ := io.ReadAll(outR)
	errBytes, _ := io.ReadAll(errR)
	outR.Close()
	errR.Close()
	return code, string(outBytes), string(errBytes)
}

func TestGCFaceUsageAndExecution(t *testing.T) {
	code, out, _ := captureDispatch(t, "gc", "--help")
	if code != record.ExitOK || !strings.Contains(out, "-dry-run") || !strings.Contains(out, "-retain-age") {
		t.Fatalf("gc --help = (%d, %q), want exit 0 with flags", code, out)
	}

	code, _, errOut := captureDispatch(t, "gc")
	if code != record.ExitUsage || !strings.Contains(errOut, "needs --root") {
		t.Fatalf("gc (no args) = (%d, %q), want exit %d", code, errOut, record.ExitUsage)
	}

	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	runDir := filepath.Join(root, ".tillr", "loop", "run-stale-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "out.log"), []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(runDir, old, old); err != nil {
		t.Fatal(err)
	}

	code, out, errOut = captureDispatch(t, "gc", "--root", root, "--dry-run", "--json")
	if code != record.ExitOK {
		t.Fatalf("gc --dry-run --json failed (%d): %s", code, errOut)
	}
	var dryRep dirgc.Report
	if err := json.Unmarshal([]byte(out), &dryRep); err != nil {
		t.Fatalf("decoding dry-run json: %v\n%s", err, out)
	}
	if !dryRep.DryRun || len(dryRep.PrunedLoopRuns) != 1 {
		t.Fatalf("dryRep = %+v, want dry_run=true and 1 pruned loop run", dryRep)
	}
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("dry-run deleted %s", runDir)
	}

	code, out, errOut = captureDispatch(t, "gc", "--root", root, "--retain-age", "7d")
	if code != record.ExitOK || !strings.Contains(out, "pruned 0 lane dir(s), 1 loop run dir(s)") {
		t.Fatalf("gc run = (%d, %q, %q)", code, out, errOut)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be pruned, stat err=%v", runDir, err)
	}
}
