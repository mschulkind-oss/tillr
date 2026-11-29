package bench_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/bench"
	"github.com/mschulkind-oss/tillr/bench/benchfixture"
)

func TestShortlistAdmitsAndRejects(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "ok-coding"})
	r.AddRun(t, benchfixture.Run{ID: "ok-design", Seat: "design", Fence: "docs/x.md\n"})
	r.AddRun(t, benchfixture.Run{ID: "twice", Finishes: 2})
	r.AddRun(t, benchfixture.Run{ID: "exit1", ExitCode: 1})
	r.AddRun(t, benchfixture.Run{ID: "verdict-fail", VerdictResult: "fail"})
	r.AddRun(t, benchfixture.Run{ID: "not-landed", LandingResult: "refused"})
	r.AddRun(t, benchfixture.Run{ID: "no-landing", SkipLanding: true})
	r.AddRun(t, benchfixture.Run{ID: "no-brief", SkipFile: "brief.md"})
	r.AddRun(t, benchfixture.Run{ID: "retry", Brief: "# t\n\n## Retry reasons\n\nlast time it failed\n"})
	r.AddRun(t, benchfixture.Run{ID: "conflict-lost", Brief: "Read conflict.json first.\n"})
	r.AddRun(t, benchfixture.Run{ID: "fence-out", Fence: "a.txt\n../outside/host.conf\n"})
	r.AddRun(t, benchfixture.Run{ID: "no-spend", NoUsage: true})

	rep, err := bench.Shortlist(context.Background(), r.Root)
	if err != nil {
		t.Fatal(err)
	}
	admitted := map[string]bench.Run{}
	for _, a := range rep.Admitted {
		admitted[a.RunID] = a
	}
	if len(admitted) != 2 {
		t.Fatalf("admitted %v, want ok-coding and ok-design", rep.Admitted)
	}
	coding := admitted["ok-coding"]
	if coding.Kind != "coding" || coding.Size != 2 || coding.Adapter != "run-pi" || coding.Model != "model-x" ||
		coding.Effort != "high" || coding.Spend.Tokens == nil || *coding.Spend.Tokens != 1200 || *coding.Spend.CostUSD != 0.42 {
		t.Errorf("ok-coding = %+v", coding)
	}
	if admitted["ok-design"].Kind != "design" {
		t.Errorf("ok-design kind = %q, want design", admitted["ok-design"].Kind)
	}

	want := map[string]struct {
		rule int
		text string
	}{
		"twice":         {bench.RuleFinishedOnce, "2 run.finish"},
		"exit1":         {bench.RuleFinishedOnce, "exit code is 1"},
		"verdict-fail":  {bench.RuleLanded, `result is "fail"`},
		"not-landed":    {bench.RuleLanded, "landed"},
		"no-landing":    {bench.RuleLanded, "landed"},
		"no-brief":      {bench.RuleInputs, "brief.md is missing"},
		"retry":         {bench.RuleStandalone, "Retry reasons"},
		"conflict-lost": {bench.RuleStandalone, "conflict.json"},
		"fence-out":     {bench.RuleInTree, "../outside/host.conf"},
		"no-spend":      {bench.RuleSpend, "no usage"},
	}
	got := map[string]bench.Rejection{}
	for _, x := range rep.Rejected {
		got[x.RunID] = x
	}
	if len(got) != len(want) {
		t.Fatalf("rejected %d runs, want %d: %+v", len(got), len(want), rep.Rejected)
	}
	for id, w := range want {
		if x := got[id]; x.Rule != w.rule || !strings.Contains(x.Reason, w.text) {
			t.Errorf("%s: rule %d %q, want rule %d containing %q", id, x.Rule, x.Reason, w.rule, w.text)
		}
	}
}

func TestShortlistRejectsUnresolvableBaseAndAdmitsKeptConflict(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "bad-base"})
	if err := os.WriteFile(filepath.Join(r.Root, ".tillr", "loop", "bad-base", "base_sha"), []byte(strings.Repeat("a", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.AddRun(t, benchfixture.Run{ID: "conflict-kept", Brief: "Read conflict.json first.\n"})
	if err := os.WriteFile(filepath.Join(r.Root, ".tillr", "loop", "conflict-kept", "conflict.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := bench.Shortlist(context.Background(), r.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Admitted) != 1 || rep.Admitted[0].RunID != "conflict-kept" {
		t.Fatalf("admitted %+v, want only conflict-kept", rep.Admitted)
	}
	if len(rep.Rejected) != 1 || rep.Rejected[0].Rule != bench.RuleInputs || !strings.Contains(rep.Rejected[0].Reason, "does not resolve") {
		t.Fatalf("rejected %+v, want bad-base on rule 3", rep.Rejected)
	}
}

func TestShortlistWritesNothingToTheRepository(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "ok"})
	refs := r.Refs(t)
	status := r.Git(t, "status", "--porcelain", "--ignored")
	if _, err := bench.Shortlist(context.Background(), r.Root); err != nil {
		t.Fatal(err)
	}
	if r.Refs(t) != refs || r.Git(t, "status", "--porcelain", "--ignored") != status {
		t.Error("shortlist changed the repository's refs or files")
	}
}
