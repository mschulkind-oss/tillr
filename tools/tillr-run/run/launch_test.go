package run_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// writeProgram writes an executable shell script and returns its absolute path.
func writeProgram(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// execCommand runs one command node through the command backend and returns its run's
// scratch directory and the store path.
func execCommand(t *testing.T, dir string, runID string, command []string) (scratchDir, storePath string) {
	t.Helper()
	storePath = filepath.Join(dir, "state.db")
	st, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	laneRoot := filepath.Join(dir, "lanes")
	req := run.Request{RunID: runID, Backend: "command", Command: command, WorkingDir: run.WorktreeDir, TimeoutMS: 30000}
	if _, err := run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
		// A start that fails is still a run with a launch record; the caller checks the record.
		t.Logf("exec returned: %v", err)
	}
	return run.ScratchDir(filepath.Join(laneRoot, "lane_"+runID), runID), storePath
}

func TestCommandLaunchRecordIsWrittenBeforeTheProcessStarts(t *testing.T) {
	dir := scratch(t)
	launchPath := ""
	marker := filepath.Join(dir, "marker")
	// The program checks for its own launch record and writes what it found. If the record
	// were written after the start, the marker would not say "present".
	prog := writeProgram(t, dir, "prog.sh", `[ -f "$1" ] && echo present > "$2" || echo absent > "$2"`)
	scratchDir := run.ScratchDir(filepath.Join(dir, "lanes", "lane_qzbefore"), "qzbefore")
	launchPath = filepath.Join(scratchDir, run.LaunchRecordFile)
	_, _ = execCommand(t, dir, "qzbefore", []string{prog, launchPath, marker})
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the program never ran: %v", err)
	}
	if strings.TrimSpace(string(got)) != "present" {
		t.Fatalf("the launch record was not on disk when the process started: marker %q", got)
	}
	if _, err := run.ReadLaunchRecord(launchPath); err != nil {
		t.Fatalf("launch record: %v", err)
	}
}

func TestCommandLaunchRecordIsWrittenWhenTheStartFails(t *testing.T) {
	dir := scratch(t)
	missing := filepath.Join(dir, "no-such-program")
	scratchDir := run.ScratchDir(filepath.Join(dir, "lanes", "lane_qzfailed"), "qzfailed")
	launchPath := filepath.Join(scratchDir, run.LaunchRecordFile)
	_, _ = execCommand(t, dir, "qzfailed", []string{missing})
	rec, err := run.ReadLaunchRecord(launchPath)
	if err != nil {
		t.Fatalf("a failed start has no launch record: %v", err)
	}
	if rec.ProgramResolved || rec.Program != "" || rec.ProgramSHA256 != "" {
		t.Fatalf("a program that does not resolve was recorded as resolved: %+v", rec)
	}
	if len(rec.Args) != 1 || rec.Args[0] != missing {
		t.Fatalf("argv %q", rec.Args)
	}
}

func TestCommandLaunchDigestMatchesAcrossRunsWithTheSameConfiguration(t *testing.T) {
	dir := scratch(t)
	prog := writeProgram(t, dir, "same.sh", `exit 0`)
	_, _ = execCommand(t, dir, "qzrun-one", []string{prog, "--flag"})
	_, _ = execCommand(t, dir, "qzrun-two", []string{prog, "--flag"})
	first, err := run.ReadLaunchRecord(filepath.Join(run.ScratchDir(filepath.Join(dir, "lanes", "lane_qzrun-one"), "qzrun-one"), run.LaunchRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	second, err := run.ReadLaunchRecord(filepath.Join(run.ScratchDir(filepath.Join(dir, "lanes", "lane_qzrun-two"), "qzrun-two"), run.LaunchRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	if first.EnvDigest == "" || first.EnvDigest != second.EnvDigest {
		t.Fatalf("same configuration, different env digests: %q vs %q", first.EnvDigest, second.EnvDigest)
	}
	if d := run.CompareLaunches(first, second); len(d.Changed) != 0 {
		t.Fatalf("same configuration compared as changed: %v", d.Changed)
	}
}

func TestCommandLaunchRecordHoldsNoSecretValue(t *testing.T) {
	const secret = "hunter2-launch-record-secret-value"
	t.Setenv("TILLR_LAUNCH_TEST_SECRET", secret)
	dir := scratch(t)
	prog := writeProgram(t, dir, "secret.sh", `exit 0`)
	scratchDir, storePath := execCommand(t, dir, "qzsecret", []string{prog})
	raw, err := os.ReadFile(filepath.Join(scratchDir, run.LaunchRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("the launch record holds the secret value: %s", raw)
	}
	if !bytes.Contains(raw, []byte("TILLR_LAUNCH_TEST_SECRET")) {
		t.Fatalf("the launch record should name the variable: %s", raw)
	}
	for _, p := range []string{storePath, storePath + "-wal"} {
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(secret)) {
			t.Fatalf("the store %s holds the secret value", filepath.Base(p))
		}
	}
}

func buildFor(t *testing.T, argv []string, env []string, runID, root string) run.LaunchRecord {
	t.Helper()
	laneDir := filepath.Join(root, "lane_"+runID)
	scratchDir := filepath.Join(laneDir, "scratch", runID)
	rec, err := run.BuildLaunch(run.LaunchInput{
		Argv:        argv,
		WorkingDir:  filepath.Join(laneDir, run.WorktreeDir),
		TimeLimitMS: 1000,
		Env:         env,
		Placeholders: run.Placeholders{
			RunID: runID, LaneDir: laneDir, ScratchDir: scratchDir,
			ArtifactDir: laneDir, RunTmpDir: filepath.Join(root, "tmp-"+runID), SpillDir: filepath.Join(root, "spill-"+runID),
			ExecID: "exec-" + runID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestCompareLaunchesNamesEachChangedPart(t *testing.T) {
	dir := scratch(t)
	prog := writeProgram(t, dir, "tool.sh", `exit 0`)
	base := []string{prog, "--mode", "fast"}
	env := []string{"PATH=" + os.Getenv("PATH"), "TILLR_MODE=one", "TILLR_GONE=x"}
	faulted := buildFor(t, base, env, "qzfaulted", dir)

	if d := run.CompareLaunches(faulted, buildFor(t, base, env, "qzretry", dir)); len(d.Changed) != 0 {
		t.Fatalf("an unchanged launch compared as changed: %v", d.Changed)
	}
	if d := run.CompareLaunches(faulted, buildFor(t, []string{prog, "--mode", "slow"}, env, "qzretry", dir)); !hasPart(d.Changed, "args") {
		t.Fatalf("a changed argument was not saved as changed: %v", d.Changed)
	}
	writeProgram(t, dir, "tool.sh", `echo changed`)
	if d := run.CompareLaunches(faulted, buildFor(t, base, env, "qzretry", dir)); !hasPart(d.Changed, "program-file") {
		t.Fatalf("a changed program file was not saved as changed: %v", d.Changed)
	}
	writeProgram(t, dir, "tool.sh", `exit 0`)
	changedValue := []string{"PATH=" + os.Getenv("PATH"), "TILLR_MODE=two", "TILLR_GONE=x"}
	d := run.CompareLaunches(faulted, buildFor(t, base, changedValue, "qzretry", dir))
	if len(d.Changed) != 1 || d.Changed[0] != "env-values" {
		t.Fatalf("a changed value should be saved as values only: %v", d.Changed)
	}
	added := []string{"PATH=" + os.Getenv("PATH"), "TILLR_MODE=one", "TILLR_GONE=x", "TILLR_NEW=1"}
	if d := run.CompareLaunches(faulted, buildFor(t, base, added, "qzretry", dir)); !hasPart(d.Changed, "env-added:TILLR_NEW") {
		t.Fatalf("an added variable was not named: %v", d.Changed)
	}
	removed := []string{"PATH=" + os.Getenv("PATH"), "TILLR_MODE=one"}
	if d := run.CompareLaunches(faulted, buildFor(t, base, removed, "qzretry", dir)); !hasPart(d.Changed, "env-removed:TILLR_GONE") {
		t.Fatalf("a removed variable was not named: %v", d.Changed)
	}
}

func TestLaunchDigestIgnoresRunSpecificPaths(t *testing.T) {
	dir := scratch(t)
	prog := writeProgram(t, dir, "paths.sh", `exit 0`)
	env := []string{"PATH=" + os.Getenv("PATH"), "TILLR_SCRATCH=" + filepath.Join(dir, "lane_qzone", "scratch", "qzone")}
	one := buildFor(t, []string{prog}, env, "qzone", dir)
	envTwo := []string{"PATH=" + os.Getenv("PATH"), "TILLR_SCRATCH=" + filepath.Join(dir, "lane_qztwo", "scratch", "qztwo")}
	two := buildFor(t, []string{prog}, envTwo, "qztwo", dir)
	if one.EnvDigest != two.EnvDigest {
		t.Fatalf("a scratch path that differs per run changed the digest")
	}
	raw, err := json.Marshal(one)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "lane_qzone") || strings.Contains(string(raw), "lane_qztwo") {
		t.Fatalf("the record holds a run-specific absolute path: %s", raw)
	}
}

func TestLaunchRecordRoundTripAndMissingRecord(t *testing.T) {
	dir := scratch(t)
	if _, err := run.ReadLaunchRecord(filepath.Join(dir, run.LaunchRecordFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing record should report not-exist, got %v", err)
	}
	prog := writeProgram(t, dir, "rt.sh", `exit 0`)
	rec := buildFor(t, []string{prog}, []string{"PATH=" + os.Getenv("PATH")}, "qzrt", dir)
	path := filepath.Join(dir, "record.json")
	if err := run.WriteLaunchRecord(path, rec); err != nil {
		t.Fatal(err)
	}
	back, err := run.ReadLaunchRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.EnvDigest != rec.EnvDigest || back.ProgramSHA256 != rec.ProgramSHA256 {
		t.Fatalf("round trip changed the record: %+v vs %+v", back, rec)
	}
}

func hasPart(parts []string, want string) bool {
	for _, p := range parts {
		if p == want {
			return true
		}
	}
	return false
}
