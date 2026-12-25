package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runner "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr-run/tmpspill"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPiRunPinsTempDirsToScratchUnderTmpPressure(t *testing.T) {
	ensureTillrRunBin(t)
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return 0, nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })

	dir := scratch(t, "pi-spill")
	root := filepath.Join(dir, "lanes")
	lane := filepath.Join(root, "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	streamPath, err := filepath.Abs(filepath.Join("backends", "pi", "testdata", "complete.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	seenTmpDir := filepath.Join(dir, "seen-tmpdir")
	binDir := filepath.Join(dir, "bin")
	writeExecutable(t, filepath.Join(binDir, "pi"), `#!/bin/sh
set -eu
printf '%s\n%s' "${TMPDIR:-}" "${GOTMPDIR-__UNSET__}" > "$STUB_SEEN_TMPDIR"
cat "$STUB_STREAM"
`)

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STUB_SEEN_TMPDIR", seenTmpDir)
	t.Setenv("STUB_STREAM", streamPath)
	t.Setenv("TILLR_RESUME_PROMPT_FILE", "")
	t.Setenv("TILLR_SESSION_MODE", "new")
	t.Setenv("TILLR_TRACE_DIR", filepath.Join(dir, "trace"))
	t.Setenv("TILLR_DEPLOYED_PI_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("TILLR_RUN_TMPDIR", "")
	t.Setenv("GOTMPDIR", "")
	t.Setenv(tmpspill.SpillDirEnv, filepath.Join(dir, "spill"))

	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	backends, err := filepath.Abs("backends")
	if err != nil {
		t.Fatal(err)
	}

	req := runner.Request{
		RunID:      "run-spill-1",
		ItemID:     "item-spill",
		LaneID:     "lane",
		Backend:    "pi",
		WorkingDir: "worktree",
		Command:    []string{adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium"},
	}
	opts := runner.ExecOptions{
		LaneRoot:    root,
		BackendsDir: backends,
		Now:         time.Now(),
	}
	env, err := runner.Exec(context.Background(), s, req, opts)
	if err != nil {
		t.Fatalf("runner.Exec failed: %v", err)
	}
	var rec runner.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatalf("unmarshaling run record: %v", err)
	}
	if rec.State != runner.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 {
		t.Fatalf("run ended with state=%q exit=%v, want exited/0", rec.State, rec.ExitCode)
	}

	gotBytes, err := os.ReadFile(seenTmpDir)
	if err != nil {
		t.Fatalf("reading recorded temp dirs: %v", err)
	}
	lines := strings.Split(string(gotBytes), "\n")
	if len(lines) != 2 {
		t.Fatalf("recorded temp dirs = %q, want 2 lines", string(gotBytes))
	}
	want := runner.ScratchDir(lane, req.RunID)
	if lines[0] != want || lines[1] != want {
		t.Fatalf("pi saw TMPDIR=%q and GOTMPDIR=%q, want lane scratch %q", lines[0], lines[1], want)
	}
	spills, err := os.ReadDir(filepath.Join(dir, "spill"))
	if err != nil || len(spills) != 0 {
		t.Fatalf("spill root should exist but be empty after run: entries=%v err=%v", spills, err)
	}
	if _, err := os.Stat(filepath.Join(lane, ".tillr")); !os.IsNotExist(err) {
		t.Fatalf("lane .tillr survived the run (stat err=%v)", err)
	}
}
