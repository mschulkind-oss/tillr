package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCIStatusCLI(t *testing.T) {
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "f.txt")
	runGit("commit", "-q", "-m", "init")
	sha := runGit("rev-parse", "HEAD")
	runGit("update-ref", "refs/tillr/published/origin/main", sha)

	storePath := filepath.Join(root, ".tillr", "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	probeScript := filepath.Join(root, "probe.sh")
	if err := os.WriteFile(probeScript, []byte("#!/bin/sh\necho '{\"runs\":[{\"run_id\":\"501\",\"workflow\":\"ci\",\"status\":\"completed\",\"conclusion\":\"success\"}]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tomlBody := "[[ci.target]]\nname = \"trunk\"\npublished_ref = \"refs/tillr/published/origin/main\"\ncommand = [\"" + probeScript + "\"]\n"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := dispatch([]string{"ci-status", "--root", root, "--store", storePath, "--target", "trunk", "--json"})
	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	if code != record.ExitOK {
		t.Fatalf("ci-status exit = %d, want 0; out=%s", code, buf.String())
	}
	var report ciwatch.StatusReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("decoding ci-status JSON %q: %v", buf.String(), err)
	}
	if len(report.Targets) != 1 || report.Targets[0].CommitSHA != sha || len(report.Targets[0].Runs) != 1 || !report.Targets[0].Runs[0].Recorded {
		t.Fatalf("unexpected ci-status report: %+v", report)
	}

	// Unknown target returns usage error (exit 2).
	if code := dispatch([]string{"ci-status", "--root", root, "--store", storePath, "--target", "missing"}); code != record.ExitUsage {
		t.Fatalf("unknown target exit = %d, want %d", code, record.ExitUsage)
	}
}
