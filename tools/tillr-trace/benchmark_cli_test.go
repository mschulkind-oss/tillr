package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The primary names are `benchmark` and `benchmark-aggregate`; `backtest` and
// `backtest-aggregate` are silent aliases that must behave identically.

func TestBenchmarkAliasHelpIsIdentical(t *testing.T) {
	for _, pair := range [][2]string{{"benchmark", "backtest"}, {"benchmark-aggregate", "backtest-aggregate"}} {
		if subHelp(pair[0]) != subHelp(pair[1]) {
			t.Fatalf("help for %q differs from %q", pair[0], pair[1])
		}
		if code := runCLI([]string{pair[0], "-h"}); code != 0 {
			t.Fatalf("%s -h exit = %d", pair[0], code)
		}
		if code := runCLI([]string{pair[1], "-h"}); code != 0 {
			t.Fatalf("%s -h exit = %d", pair[1], code)
		}
	}
	if got := subHelp("benchmark"); !bytes.Contains([]byte(got), []byte("usage: tillr-trace benchmark ")) {
		t.Fatalf("benchmark help does not name the primary command: %q", got)
	}
	if bytes.Contains([]byte(mainUsage), []byte("backtest")) {
		t.Fatalf("top-level usage advertises the silent alias: %q", mainUsage)
	}
}

func TestBenchmarkAliasParsesLikeBacktest(t *testing.T) {
	// Both refuse a missing --candidate with the same usage exit, before any store is opened.
	if a, b := runBacktestCommand("benchmark", nil, "", ""), runBacktestCommand("backtest", nil, "", ""); a != 2 || b != 2 {
		t.Fatalf("exit codes benchmark=%d backtest=%d, want 2 and 2", a, b)
	}
	// A bad flag is a usage error under both names.
	if a, b := runBacktestCommand("benchmark", []string{"--no-such-flag"}, "", ""), runBacktestCommand("backtest", []string{"--no-such-flag"}, "", ""); a != 2 || b != 2 {
		t.Fatalf("bad-flag exit codes benchmark=%d backtest=%d, want 2 and 2", a, b)
	}
}

func TestBenchmarkAggregateAliasWritesIdenticalOutput(t *testing.T) {
	dir := backtestFixtureDir(t)
	a := filepath.Join(dir, "a.json")
	b := filepath.Join(dir, "b.json")
	mk := func(tag string) BacktestSummary {
		return BacktestSummary{SchemaVersion: 1, Kind: "backtest.summary", RepoTag: tag, Seat: "build", Node: "implement",
			CreatedAt: "2026-01-01T00:00:00Z", BaselineModel: "m0",
			Candidates: []SummaryCandidate{{Label: "cheap", Cases: 2, TotalCostUSD: 0.5, TotalTokens: 10,
				AvgWallMS: 100, Agree: 2}}}
	}
	writeTestSummary(t, a, mk("repo-a"))
	writeTestSummary(t, b, mk("repo-b"))

	primary := filepath.Join(dir, "primary.json")
	alias := filepath.Join(dir, "alias.json")
	if code := runBacktestCommand("benchmark-aggregate", []string{"--json", "--out", primary, a, b}, "", ""); code != 0 {
		t.Fatalf("benchmark-aggregate exit = %d", code)
	}
	if code := runBacktestCommand("backtest-aggregate", []string{"--json", "--out", alias, a, b}, "", ""); code != 0 {
		t.Fatalf("backtest-aggregate exit = %d", code)
	}
	pb, _ := os.ReadFile(primary)
	ab, _ := os.ReadFile(alias)
	if len(pb) == 0 || !bytes.Equal(pb, ab) {
		t.Fatalf("alias output differs from primary:\n%s\n---\n%s", pb, ab)
	}
	if a2, b2 := runBacktestCommand("benchmark-aggregate", nil, "", ""), runBacktestCommand("backtest-aggregate", nil, "", ""); a2 != 2 || b2 != 2 {
		t.Fatalf("no-summary exit codes benchmark=%d backtest=%d, want 2 and 2", a2, b2)
	}
}

// captureStderr runs f with os.Stderr redirected and returns what it wrote.
func captureStderr(t *testing.T, f func() int) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	code := f()
	os.Stderr = old
	w.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	return code, buf.String()
}

func TestBenchmarkAliasInvalidFlagUsageIsIdentical(t *testing.T) {
	for _, pair := range [][2]string{{"benchmark", "backtest"}, {"benchmark-aggregate", "backtest-aggregate"}} {
		ca, a := captureStderr(t, func() int { return runBacktestCommand(pair[0], []string{"--no-such-flag"}, "", "") })
		cb, b := captureStderr(t, func() int { return runBacktestCommand(pair[1], []string{"--no-such-flag"}, "", "") })
		if ca != 2 || cb != 2 {
			t.Fatalf("%s exit codes %d and %d, want 2 and 2", pair[0], ca, cb)
		}
		if a != b {
			t.Fatalf("invalid-flag output for %q differs from %q:\n%s\n---\n%s", pair[0], pair[1], a, b)
		}
		if !bytes.Contains([]byte(a), []byte("Usage of "+pair[0]+":")) {
			t.Fatalf("usage does not name the primary command %q: %s", pair[0], a)
		}
		if bytes.Contains([]byte(a), []byte("Usage of "+pair[1]+":")) {
			t.Fatalf("usage names the compatibility alias %q: %s", pair[1], a)
		}
	}
}
