package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/bench"
	"github.com/mschulkind-oss/tillr/bench/benchfixture"
)

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestShortlistCommand(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "good"})
	r.AddRun(t, benchfixture.Run{ID: "bad", ExitCode: 2})

	code, out, errs := runCLI("shortlist", "--root", r.Root, "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var rep bench.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("json output: %v\n%s", err, out)
	}
	if len(rep.Admitted) != 1 || rep.Admitted[0].RunID != "good" || len(rep.Rejected) != 1 || rep.Rejected[0].Rule != bench.RuleFinishedOnce {
		t.Errorf("report = %+v", rep)
	}

	code, out, _ = runCLI("shortlist", "--root", r.Root)
	if code != 0 || !strings.Contains(out, "good") || !strings.Contains(out, "kind=coding") || !strings.Contains(out, "model=model-x") ||
		!strings.Contains(out, "rule 1: run.finish exit code is 2") {
		t.Errorf("text output (exit %d):\n%s", code, out)
	}
}

func TestFreezeCommand(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "good"})
	r.AddRun(t, benchfixture.Run{ID: "bad", ExitCode: 2})
	out := t.TempDir()

	if code, so, errs := runCLI("freeze", "--root", r.Root, "--out", out, "good"); code != 0 || !strings.Contains(so, filepath.Join(out, "good")) {
		t.Fatalf("freeze exit %d: %s %s", code, so, errs)
	}
	if _, err := os.Stat(filepath.Join(out, "good", "sealed", "change.patch")); err != nil {
		t.Error(err)
	}
	if code, _, errs := runCLI("freeze", "--root", r.Root, "--out", out, "good"); code != 1 || !strings.Contains(errs, "already exists") {
		t.Errorf("second freeze: exit %d, stderr %q", code, errs)
	}
	if code, _, errs := runCLI("freeze", "--root", r.Root, "--out", out, "bad"); code != 1 || !strings.Contains(errs, "rule 1") {
		t.Errorf("rejected freeze: exit %d, stderr %q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(out, "bad")); err == nil {
		t.Error("a rejected run left a task directory")
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"shortlist"}, {"freeze", "--root", "x"}, {"freeze", "--root", "x", "--out", "y"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("run(%v) = %d, want 2", args, code)
		}
	}
}
