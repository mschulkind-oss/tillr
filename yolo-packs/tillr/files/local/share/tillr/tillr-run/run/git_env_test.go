package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// execGitProbe runs a shell script as a lane worker and returns what it wrote to probe.
func execGitProbe(t *testing.T, script, probe string) string {
	t.Helper()
	ctx := context.Background()
	dir := scratch(t)
	s, err := store.InitFixture(ctx, filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	laneRoot := filepath.Join(dir, ".tillr", "lanes")
	if err := os.MkdirAll(filepath.Join(laneRoot, "lane-gc", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := run.Request{
		RunID:      "run-gc",
		ItemID:     "item-gc",
		LaneID:     "lane-gc",
		Backend:    "command",
		WorkingDir: "worktree",
		Command:    []string{"/bin/sh", "-c", script},
	}
	env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ExitCode == nil || *rec.ExitCode != 0 {
		t.Fatalf("probe exited %v; want 0", rec.ExitCode)
	}
	out, err := os.ReadFile(probe)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestExecWorkerSeesGcAutoDisabled(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "")
	probe := filepath.Join(scratch(t), "gc-probe")
	// The direct invocation and a Git subprocess both see the injected entry.
	script := `set -u
{ git config --get gc.auto; printf 'sub:'; sh -c 'git config --get gc.auto'; } > ` + strconv.Quote(probe)
	got := execGitProbe(t, script, probe)
	if got != "0\nsub:0\n" {
		t.Fatalf("worker gc.auto = %q; want \"0\\nsub:0\\n\"", got)
	}
}

func TestExecGcAutoCoexistsWithInheritedGitConfigCount(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "Inherited")
	t.Setenv("GIT_CONFIG_KEY_1", "core.autocrlf")
	t.Setenv("GIT_CONFIG_VALUE_1", "false")
	probe := filepath.Join(scratch(t), "coexist-probe")
	script := `set -u
{ git config --get user.name; git config --get core.autocrlf; git config --get gc.auto; printf 'count=%s\n' "$GIT_CONFIG_COUNT"; } > ` + strconv.Quote(probe)
	got := execGitProbe(t, script, probe)
	want := "Inherited\nfalse\n0\ncount=3\n"
	if got != want {
		t.Fatalf("worker config = %q; want %q", got, want)
	}
}

func TestExecGcAutoCoexistsWithPaddedGitConfigCount(t *testing.T) {
	// Git accepts a count with leading whitespace; the worker must keep that entry and add gc.auto.
	t.Setenv("GIT_CONFIG_COUNT", " 1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "Padded")
	probe := filepath.Join(scratch(t), "padded-probe")
	script := `set -u
{ git config --get user.name; git config --get gc.auto; printf 'count=%s\n' "$GIT_CONFIG_COUNT"; } > ` + strconv.Quote(probe)
	got := execGitProbe(t, script, probe)
	want := "Padded\n0\ncount=2\n"
	if got != want {
		t.Fatalf("worker config = %q; want %q", got, want)
	}
}
