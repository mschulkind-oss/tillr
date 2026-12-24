package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// backtestFixtureDir makes a fixture directory in the durable scratch, never the
// system temporary one, as the README requires for fixtures.
func backtestFixtureDir(t *testing.T) string {
	t.Helper()
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		root = filepath.Join("..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "tillr-trace-backtest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// backtestTurnLine is one turn_end line of `pi --mode json` whose message has a
// single text block: the shape a model's final answer takes in the stream.
func backtestTurnLine(role, text string) string {
	raw, err := json.Marshal(map[string]any{
		"type": "turn_end",
		"message": map[string]any{
			"role":     role,
			"provider": "github-copilot",
			"model":    "claude-haiku-5.5",
			"content":  []map[string]any{{"type": "text", "text": text}},
			"usage":    map[string]any{"totalTokens": 50, "cost": map[string]any{"total": 0.5}},
		},
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

var backtestStreamDone = `{"type":"turn_end","message":{"role":"assistant","provider":"github-copilot","model":"claude-haiku-5.5","content":[{"type":"toolCall","name":"bash"}],"usage":{"totalTokens":100,"cost":{"total":0.25}}}}
` + backtestTurnLine("assistant", "RESULT: done") + "\n"

func TestBacktestStreamVerdictAndTotals(t *testing.T) {
	s := parseBacktestStream([]byte(backtestStreamDone))
	if s.Verdict != "PASS" || s.Model != "github-copilot/claude-haiku-5.5" {
		t.Fatalf("verdict/model = %q %q", s.Verdict, s.Model)
	}
	if s.Tokens != 150 || s.CostUSD != 0.75 {
		t.Fatalf("tokens/cost = %d %v, want 150 0.75", s.Tokens, s.CostUSD)
	}
	if got := parseBacktestStream([]byte(backtestTurnLine("assistant", "RESULT: blocked") + "\n")).Verdict; got != "BLOCKED" {
		t.Fatalf("blocked footer verdict = %q, want BLOCKED", got)
	}
	if got := parseBacktestStream([]byte("no footer here\n")).Verdict; got != "" {
		t.Fatalf("missing footer verdict = %q, want empty", got)
	}
}

// A Pi API error arrives as an assistant message with stopReason "error" and
// zero usage. It must never score PASS, even when a footer says done.
const backtestStreamAPIError = `{"type":"message_end","message":{"role":"assistant","provider":"github-copilot","model":"mai-code-2","stopReason":"error","errorMessage":"400 cache_control: ttl 24h is not supported for this model","usage":{"totalTokens":0,"cost":{"total":0}}}}
{"type":"turn_end","message":{"role":"assistant","provider":"github-copilot","model":"mai-code-2","stopReason":"error","errorMessage":"400 cache_control: ttl 24h is not supported for this model","usage":{"totalTokens":0,"cost":{"total":0}}}}
RESULT: done
`

// A RESULT line in the prompt, a tool result or a thinking block is not a
// verdict: only the final assistant text block counts.
func TestBacktestStreamReadsVerdictOnlyFromFinalAssistantText(t *testing.T) {
	echoed := strings.Join([]string{
		`{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"End with RESULT: done or RESULT: blocked."}]}}`,
		`{"type":"message_end","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"RESULT: done"}]}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"I will reply RESULT: done"}]}}`,
	}, "\n") + "\n"
	if got := parseBacktestStream([]byte(echoed + backtestTurnLine("assistant", "RESULT: blocked") + "\n")).Verdict; got != "BLOCKED" {
		t.Fatalf("verdict = %q, want BLOCKED from the final assistant text", got)
	}
	if got := parseBacktestStream([]byte(echoed)).Verdict; got != "" {
		t.Fatalf("verdict without a final assistant text = %q, want empty", got)
	}
}

// A timed-out run has no verdict, even when the stream echoed a footer before the
// timeout killed the process.
func TestBacktestPiRunnerTimeoutHasNoVerdict(t *testing.T) {
	dir := backtestFixtureDir(t)
	stub := filepath.Join(dir, "pi")
	stream := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(stream, []byte(backtestTurnLine("assistant", "RESULT: done")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat "+stream+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(prompt, []byte("prompt"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	out := PiRunner{Bin: stub}.RunCase(ctx, BacktestJob{
		Candidate:    BacktestCandidate{Label: "m", Model: "github-copilot/claude-haiku-5.5"},
		Worktree:     dir,
		PromptFile:   prompt,
		ArtifactFile: filepath.Join(dir, "artifact.jsonl"),
	})
	if out.Status != "timeout" || out.Verdict != "" {
		t.Fatalf("status/verdict = %q/%q, want timeout/empty", out.Status, out.Verdict)
	}
}

// Timed-out and errored cells are counted as such and never as agree, false-pass
// or false-reject, even when their outcome carries a verdict.
func TestBacktestSummaryExcludesTimeoutsAndErrorsFromScoring(t *testing.T) {
	cell := func(baseline, status, verdict string) BacktestCell {
		return BacktestCell{
			Case:      BacktestCase{BaselineVerdict: baseline},
			Candidate: BacktestCandidate{Label: "m"},
			Outcome:   BacktestOutcome{Status: status, Verdict: verdict},
		}
	}
	cells := []BacktestCell{
		cell("FAIL", "timeout", "PASS"),
		cell("PASS", "timeout", "FAIL"),
		cell("FAIL", "error", "PASS"),
		cell("PASS", "ok", "PASS"),
		cell("FAIL", "ok", "PASS"),
	}
	got := summarizeBacktestCandidates([]BacktestCandidate{{Label: "m"}}, cells, nil)[0]
	if got.Cases != 5 || got.Timeouts != 2 || got.Agree != 1 || got.FalsePass != 1 || got.FalseReject != 0 {
		t.Fatalf("scoring = %+v, want cases 5 timeouts 2 agree 1 false-pass 1 false-reject 0", got)
	}
}

func TestBacktestStreamAPIErrorIsNotPass(t *testing.T) {
	s := parseBacktestStream([]byte(backtestStreamAPIError))
	if s.Verdict == "PASS" {
		t.Fatalf("errored stream verdict = PASS, want no verdict")
	}
	if s.Error != "400 cache_control: ttl 24h is not supported for this model" {
		t.Fatalf("stream error = %q, want the errorMessage", s.Error)
	}
}

func TestBacktestPiRunnerScoresAPIErrorAsError(t *testing.T) {
	dir := backtestFixtureDir(t)
	stub := filepath.Join(dir, "pi")
	stream := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(stream, []byte(backtestStreamAPIError), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat "+stream+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(prompt, []byte("prompt"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := PiRunner{Bin: stub}.RunCase(t.Context(), BacktestJob{
		Candidate:    BacktestCandidate{Label: "mai", Model: "github-copilot/mai-code-2"},
		Worktree:     dir,
		PromptFile:   prompt,
		ArtifactFile: filepath.Join(dir, "artifact.jsonl"),
	})
	if out.Status != "error" || out.Verdict != "" {
		t.Fatalf("status/verdict = %q/%q, want error/empty", out.Status, out.Verdict)
	}
	if out.Error != "400 cache_control: ttl 24h is not supported for this model" {
		t.Fatalf("outcome error = %q", out.Error)
	}
}

func TestBacktestPiRunnerEnvDropsCacheRetention(t *testing.T) {
	env := piRunnerEnv([]string{"HOME=/h", "PI_CACHE_RETENTION=long", "PI_CODING_AGENT_DIR=/d"})
	if strings.Join(env, " ") != "HOME=/h PI_CODING_AGENT_DIR=/d" {
		t.Fatalf("env = %q, want PI_CACHE_RETENTION removed", env)
	}
}

func TestPiPrintArgsLoadsSortedAgentExtensions(t *testing.T) {
	agent := t.TempDir()
	dir := filepath.Join(agent, "extensions")
	if err := os.MkdirAll(filepath.Join(dir, "nested.ts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"zeta.js", "bedrock-multi-provider.ts", "steering-timer.ts", "notes.md", "alpha.ts"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("export default {};\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", agent)
	got := piAgentExtensions(os.Environ())
	want := []string{
		filepath.Join(dir, "alpha.ts"),
		filepath.Join(dir, "bedrock-multi-provider.ts"),
		filepath.Join(dir, "zeta.js"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("extensions %q, want %q", got, want)
	}
	args := piPrintArgs(BacktestCandidate{Model: "github-copilot/gemini-helium"}, got)
	if !slices.Contains(args, "--no-extensions") {
		t.Fatalf("args %q lost --no-extensions", args)
	}
	var loaded []string
	for i, arg := range args {
		if arg == "-e" && i+1 < len(args) {
			loaded = append(loaded, args[i+1])
		}
	}
	if !slices.Equal(loaded, want) {
		t.Fatalf("-e arguments %q, want %q", loaded, want)
	}
}

func TestPiPrintArgsAgentExtensionsFallBackToHomeAgentDir(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".pi", "agent", "extensions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, "provider.ts")
	if err := os.WriteFile(ext, []byte("export default {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := piAgentExtensions([]string{"HOME=" + home})
	if !slices.Equal(got, []string{ext}) {
		t.Fatalf("extensions %q, want %q", got, []string{ext})
	}
}

func TestPiPrintArgsMissingExtensionsDirOmitsExtensionFlag(t *testing.T) {
	missing := piAgentExtensions([]string{"PI_CODING_AGENT_DIR=" + t.TempDir()})
	if len(missing) != 0 {
		t.Fatalf("extensions %q load although the extensions dir is absent", missing)
	}
	if args := piPrintArgs(BacktestCandidate{Model: "m"}, missing); slices.Contains(args, "-e") {
		t.Fatalf("args %q carry -e with no extensions", args)
	}
}

func TestBacktestCandidateSpec(t *testing.T) {
	c, err := parseBacktestCandidate("cheap=github-copilot/claude-haiku-5.5:low")
	if err != nil {
		t.Fatal(err)
	}
	if c.Label != "cheap" || c.Model != "github-copilot/claude-haiku-5.5" || c.Thinking != "low" {
		t.Fatalf("parsed %+v", c)
	}
	if _, err := parseBacktestCandidate("no-provider"); err == nil {
		t.Fatal("expected a provider/model error")
	}
}

// backtestFixture writes a store with four runs of the build seat and one of
// review, plus loop artifacts and run logs. run-d lacks base_sha and is skipped.
// It returns the store path, the loop dir and the repo's base commit.
func backtestFixture(t *testing.T, dir string) (store, loop, base string) {
	t.Helper()
	repo := filepath.Join(dir, "repo")
	base = initBacktestRepo(t, repo)
	store = filepath.Join(dir, "state.db")
	loop = filepath.Join(dir, "loop")
	logs := filepath.Join(dir, "logs")
	for _, d := range []string{loop, logs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, seat TEXT, node TEXT,
		state TEXT, exit_code INTEGER, started_at INTEGER, finished_at INTEGER, usage_tokens INTEGER,
		usage_cost_usd REAL, artifact_refs TEXT);`); err != nil {
		t.Fatal(err)
	}
	pass := backtestStreamDone
	fail := backtestTurnLine("assistant", "RESULT: failed") + "\n"
	rows := []struct {
		id, item, seat, node, stream string
		started, wall                int64
		hasBase                      bool
	}{
		{"run-a", "item-1", "build", "implement", pass, 1000, 400, true},
		{"run-b", "item-2", "build", "implement", fail, 2000, 600, true},
		{"run-c", "item-3", "review", "review", pass, 3000, 300, true},
		{"run-d", "item-4", "build", "implement", pass, 4000, 300, false},
	}
	for _, r := range rows {
		logPath := filepath.Join(logs, r.id+".jsonl")
		if err := os.WriteFile(logPath, []byte(r.stream), 0o644); err != nil {
			t.Fatal(err)
		}
		refs := `[{"kind":"log","ref":"` + logPath + `"}]`
		if _, err := db.Exec(`INSERT INTO runs VALUES (?,?,?,?,?,?,?,?,?,?,?)`, r.id, r.item, r.seat, r.node,
			"done", 0, r.started, r.started+r.wall, 150, 0.75, refs); err != nil {
			t.Fatal(err)
		}
		d := filepath.Join(loop, r.id)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if r.hasBase {
			os.WriteFile(filepath.Join(d, "base_sha"), []byte(base+"\n"), 0o644)
		}
		os.WriteFile(filepath.Join(d, "brief.md"), []byte("brief for "+r.id), 0o644)
	}
	return store, loop, base
}

func initBacktestRepo(t *testing.T, repo string) string {
	t.Helper()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-q", "-m", "init")
	return run("rev-parse", "HEAD")
}

func storeDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(raw)
}

func TestBacktestCohortSelectsSeatAndSkipsUnreplayableRuns(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, _ := backtestFixture(t, dir)
	before := storeDigest(t, store)
	o := BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: filepath.Join(dir, "repo")}
	cases, skipped, err := selectBacktestCohort(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 || cases[0].RunID != "run-b" || cases[1].RunID != "run-a" {
		t.Fatalf("cohort = %+v, want run-b then run-a (newest first)", cases)
	}
	if cases[1].BaselineVerdict != "PASS" || cases[0].BaselineVerdict != "FAIL" {
		t.Fatalf("baseline verdicts wrong: %+v", cases)
	}
	if len(skipped) != 1 || skipped[0].RunID != "run-d" || skipped[0].Reason != "base_sha unavailable" {
		t.Fatalf("skipped = %+v, want run-d without base_sha", skipped)
	}
	if storeDigest(t, store) != before {
		t.Fatal("cohort selection changed the store file")
	}
}

func TestBacktestCohortLimitAndBalanced(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, _ := backtestFixture(t, dir)
	o := BacktestOpts{StorePath: store, LoopDir: loop, Repo: filepath.Join(dir, "repo"), Limit: 2}
	cases, _, err := selectBacktestCohort(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 || cases[0].Index != 1 || cases[1].Index != 2 {
		t.Fatalf("limit 2 cohort = %+v", cases)
	}
	o.Balanced = true
	o.Limit = 2
	o.Seat = ""
	cases, _, err = selectBacktestCohort(o)
	if err != nil {
		t.Fatal(err)
	}
	verdicts := map[string]bool{}
	for _, c := range cases {
		verdicts[c.BaselineVerdict] = true
	}
	if len(cases) != 2 || !verdicts["PASS"] || !verdicts["FAIL"] {
		t.Fatalf("balanced limit 2 must mix verdicts: %+v", cases)
	}
}

// fakeBacktestRunner returns a scripted outcome per candidate label and run id,
// and counts calls. It never starts a process, so no live model is called.
type fakeBacktestRunner struct {
	mu       sync.Mutex
	outcomes map[string]BacktestOutcome
	calls    int
}

func (f *fakeBacktestRunner) RunCase(_ context.Context, job BacktestJob) BacktestOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.outcomes[job.Candidate.Label+"/"+job.Case.RunID]
}

func TestBacktestFakeRunnerScoringAndCleanup(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	// SourceHome is a fixture path: cell setup must not read the real $HOME,
	// which a Landlock sandbox denies.
	o := BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: repo,
		WorkRoot: filepath.Join(dir, "work"), Concurrency: 2, Timeout: time.Minute, Now: time.Unix(0, 0),
		SourceHome: filepath.Join(dir, "home")}
	cand, err := parseBacktestCandidate("m=github-copilot/claude-haiku-5.5")
	if err != nil {
		t.Fatal(err)
	}
	o.Candidates = []BacktestCandidate{cand}
	cases, _, err := selectBacktestCohort(o)
	if err != nil {
		t.Fatal(err)
	}
	// run-b baseline FAIL; the candidate says PASS: a false pass.
	// run-a baseline PASS; the candidate says FAIL: a false reject.
	runner := &fakeBacktestRunner{outcomes: map[string]BacktestOutcome{
		"m/run-b": {Status: "ok", Verdict: "PASS", CostUSD: 0.1, Tokens: 10, WallMS: 100},
		"m/run-a": {Status: "timeout", Verdict: "", CostUSD: 0.2, Tokens: 20, WallMS: 300},
	}}
	cells := runBacktestCells(o, runner, cases)
	if runner.calls != 2 {
		t.Fatalf("runner calls = %d, want 2 (one per cell)", runner.calls)
	}
	for _, cell := range cells {
		if cell.Error != "" {
			t.Fatalf("cell error: %s", cell.Error)
		}
	}
	report := buildBacktestReport(o, cases, nil, cells)
	if len(report.Candidates) != 1 {
		t.Fatalf("candidates = %+v", report.Candidates)
	}
	got := report.Candidates[0]
	if got.Cases != 2 || got.FalsePass != 1 || got.FalseReject != 0 || got.Timeouts != 1 || got.Agree != 0 {
		t.Fatalf("scoring wrong: %+v", got)
	}
	if got.TotalTokens != 30 || got.AvgWallMS != 200 {
		t.Fatalf("totals wrong: tokens=%d avg_wall=%d", got.TotalTokens, got.AvgWallMS)
	}
	if !strings.Contains(renderBacktestReport(report), "| m |") {
		t.Fatal("markdown report misses the candidate row")
	}
	// The worktrees are removed after each cell, and the checkout's HEAD is unchanged.
	list, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(list), "worktree ") != 1 {
		t.Fatalf("worktrees left behind:\n%s", list)
	}
	head, _ := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if strings.TrimSpace(string(head)) != base {
		t.Fatal("checkout HEAD moved")
	}
}

// backtestSummaryKeys is the closed key set of the summary document.
var backtestSummaryKeys = map[string]bool{
	"schema_version": true, "kind": true, "repo_tag": true, "seat": true, "node": true,
	"created_at": true, "baseline_model": true, "candidates": true, "label": true, "cases": true,
	"total_cost_usd": true, "total_tokens": true, "avg_wall_ms": true, "agree": true,
	"false_pass": true, "false_reject": true, "timeouts": true, "no_footer": true, "blocked": true,
	"case_tuples": true, "case_index": true, "baseline_verdict": true, "candidate_verdict": true,
	"cost_usd": true, "tokens": true, "wall_ms": true, "status": true,
	"valid": true, "errors": true, "real_defect_cases": true, "real_defect_caught": true,
	"real_defect_missed": true, "real_defect_unscored": true, "non_defect_cases": true,
	"false_alarms": true, "baseline_usd": true, "avg_usd": true, "effective_usd": true,
	"cost_ratio": true, "effective_cost_ratio": true, "real_defect_recall": true, "false_alarm_rate": true,
	"canonical_defect_issues": true, "canonical_defects_caught": true, "canonical_defects_missed": true,
	"canonical_issue_recall": true, "precision": true, "f2": true, "protocol_reliability": true,
	"false_alarm_retry_usd": true,
}

func TestBacktestSummaryIsSanitized(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	o := BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Node: "implement", Repo: repo,
		WorkRoot: filepath.Join(dir, "work"), Concurrency: 1, Timeout: time.Minute, RepoTag: "repo-x",
		Now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), SourceHome: filepath.Join(dir, "home")}
	cand, _ := parseBacktestCandidate("m=github-copilot/claude-haiku-5.5")
	o.Candidates = []BacktestCandidate{cand}
	cases, skipped, err := selectBacktestCohort(o)
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeBacktestRunner{outcomes: map[string]BacktestOutcome{
		"m/run-b": {Status: "ok", Verdict: "FAIL", CostUSD: 0.1, Tokens: 10, WallMS: 100},
		"m/run-a": {Status: "no-footer", Verdict: "", CostUSD: 0.2, Tokens: 20, WallMS: 300},
	}}
	cells := runBacktestCells(o, runner, cases)
	body, err := marshalBacktest(buildBacktestSummary(o, buildBacktestReport(o, cases, skipped, cells)))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	assertKeysWithin(t, doc, backtestSummaryKeys, "$")
	for _, private := range []string{base, "run-a", "run-b", "run-d", "item-1", "item-2", "brief for",
		"hello", repo, "work", "implement", "logs", "README"} {
		// The seat and node are summary fields by design; only the private values are checked.
		if private == "implement" {
			continue
		}
		if bytes.Contains(body, []byte(private)) {
			t.Fatalf("summary leaks %q:\n%s", private, body)
		}
	}
	if !bytes.Contains(body, []byte(`"kind": "backtest.summary"`)) || !bytes.Contains(body, []byte(`"repo_tag": "repo-x"`)) {
		t.Fatalf("summary header wrong:\n%s", body)
	}
}

// assertKeysWithin fails when any object key in doc is outside allowed.
func assertKeysWithin(t *testing.T, doc any, allowed map[string]bool, path string) {
	t.Helper()
	switch v := doc.(type) {
	case map[string]any:
		for k, child := range v {
			if !allowed[k] {
				t.Fatalf("summary has a key outside the schema: %s.%s", path, k)
			}
			assertKeysWithin(t, child, allowed, path+"."+k)
		}
	case []any:
		for _, child := range v {
			assertKeysWithin(t, child, allowed, path+"[]")
		}
	}
}

func writeTestSummary(t *testing.T, path string, s BacktestSummary) {
	t.Helper()
	body, err := marshalBacktest(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBacktestAggregateMultiRepo(t *testing.T) {
	dir := backtestFixtureDir(t)
	a := filepath.Join(dir, "a.json")
	b := filepath.Join(dir, "b.json")
	privatePath := "/home/private/secret-repo"
	mk := func(tag string, cases int, cost float64, wall int64, agree, fp int) BacktestSummary {
		return BacktestSummary{SchemaVersion: 1, Kind: "backtest.summary", RepoTag: tag, Seat: "build", Node: "implement",
			CreatedAt: "2026-01-01T00:00:00Z", BaselineModel: "m0",
			Candidates: []SummaryCandidate{{Label: "cheap", Cases: cases, TotalCostUSD: cost, TotalTokens: 10,
				AvgWallMS: wall, Agree: agree, FalsePass: fp}}}
	}
	writeTestSummary(t, a, mk("repo-a", 2, 0.5, 100, 2, 0))
	writeTestSummary(t, b, mk("repo-b", 4, 1.5, 400, 1, 2))
	// A private field in the input must not reach the aggregate.
	raw, _ := os.ReadFile(b)
	var tainted map[string]any
	json.Unmarshal(raw, &tainted)
	tainted["repo_path"] = privatePath
	tainted["base_sha"] = "cafebabe"
	tainted["brief"] = "secret brief text"
	raw, _ = json.Marshal(tainted)
	os.WriteFile(b, raw, 0o644)

	sa, err := readBacktestSummary(a)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := readBacktestSummary(b)
	if err != nil {
		t.Fatal(err)
	}
	agg, err := buildBacktestAggregate([]BacktestSummary{sa, sb})
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Candidates) != 1 {
		t.Fatalf("candidates = %+v", agg.Candidates)
	}
	c := agg.Candidates[0]
	// Weighted wall: (100*2 + 400*4) / 6 = 300.
	if c.Cases != 6 || c.TotalCostUSD != 2.0 || c.AvgWallMS != 300 || c.Agree != 3 || c.FalsePass != 2 {
		t.Fatalf("weighted overall wrong: %+v", c)
	}
	if len(agg.PerRepo) != 2 || agg.PerRepo[0].RepoTag != "repo-a" || agg.PerRepo[1].Cases != 4 {
		t.Fatalf("per-repo breakdown wrong: %+v", agg.PerRepo)
	}
	body, err := marshalBacktest(agg)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{privatePath, "cafebabe", "secret brief"} {
		if bytes.Contains(body, []byte(private)) {
			t.Fatalf("aggregate leaks %q", private)
		}
	}
	if !strings.Contains(renderBacktestAggregate(agg), "repo-b") {
		t.Fatal("markdown aggregate misses the per-repo breakdown")
	}
}

func TestBacktestAggregateRefusesMismatchedSummaries(t *testing.T) {
	base := BacktestSummary{SchemaVersion: 1, Kind: "backtest.summary", RepoTag: "r1", Seat: "build", Node: "n"}
	other := base
	other.RepoTag, other.Seat = "r2", "review"
	if _, err := buildBacktestAggregate([]BacktestSummary{base, other}); err == nil {
		t.Fatal("different seats must be refused")
	}
	dup := base
	dup.RepoTag = "r1"
	if _, err := buildBacktestAggregate([]BacktestSummary{base, dup}); err == nil {
		t.Fatal("a repeated repo tag must be refused")
	}
}

// backtestTestGit runs git in dir with a fixed identity, for fixtures that need
// commits beyond the base.
func backtestTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBacktestPromptRewritesLanePaths(t *testing.T) {
	prompt := "edit /srv/repo/.tillr/lanes/lane-1/worktree/main.go, then .tillr/items/item-9/worktree/x.md"
	got := rewriteBacktestPrompt(prompt, "/isolated")
	want := "edit /isolated/main.go, then /isolated/x.md"
	if got != want {
		t.Fatalf("rewritten prompt = %q, want %q", got, want)
	}
	if strings.Contains(got, ".tillr/") {
		t.Fatalf("a historical .tillr path survived: %q", got)
	}
}

func TestBacktestCheckoutIsolatedFromRunRefsAndTillr(t *testing.T) {
	dir := backtestFixtureDir(t)
	repo := filepath.Join(dir, "repo")
	base := initBacktestRepo(t, repo)
	if err := os.MkdirAll(filepath.Join(repo, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr", "state.txt"), []byte("live"), 0o644); err != nil {
		t.Fatal(err)
	}
	backtestTestGit(t, repo, "add", "-f", ".tillr/state.txt")
	backtestTestGit(t, repo, "commit", "-q", "-m", "track state")
	backtestTestGit(t, repo, "update-ref", "refs/tillr/runs/run-x", "HEAD")
	base = backtestTestGit(t, repo, "rev-parse", "HEAD~1")
	work := filepath.Join(dir, "checkout")
	cleanup, err := backtestCheckoutAdd(repo, work, base)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if head := backtestTestGit(t, work, "rev-parse", "HEAD"); head != base {
		t.Fatalf("checkout HEAD = %s, want base %s", head, base)
	}
	if _, err := os.Stat(filepath.Join(work, ".tillr")); !os.IsNotExist(err) {
		t.Fatalf(".tillr visible in checkout: %v", err)
	}
	if refs := backtestTestGit(t, work, "for-each-ref", "refs/tillr"); refs != "" {
		t.Fatalf("run refs visible in checkout:\n%s", refs)
	}
}

func TestBacktestCaptureRecordsCommitDiffAndChecks(t *testing.T) {
	dir := backtestFixtureDir(t)
	repo := filepath.Join(dir, "repo")
	base := initBacktestRepo(t, repo)
	work := filepath.Join(dir, "checkout")
	cleanup, err := backtestCheckoutAdd(repo, work, base)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diffFile := filepath.Join(dir, "cell.diff")
	committed, diff, file, err := backtestCaptureGit(work, base, diffFile)
	if err != nil {
		t.Fatal(err)
	}
	if committed {
		t.Fatal("uncommitted edits reported as committed")
	}
	if !strings.Contains(diff, "+changed") || !strings.Contains(diff, "new.txt") || file != diffFile {
		t.Fatalf("diff capture missed uncommitted work: file=%q diff=%q", file, diff)
	}
	if _, err := os.Stat(diffFile); err != nil {
		t.Fatalf("companion diff not written: %v", err)
	}
	backtestTestGit(t, work, "add", "-A")
	backtestTestGit(t, work, "commit", "-q", "-m", "work")
	committed, _, _, err = backtestCaptureGit(work, base, filepath.Join(dir, "second.diff"))
	if err != nil {
		t.Fatal(err)
	}
	if !committed {
		t.Fatal("a moved HEAD was not reported as committed")
	}

	stream := strings.Join([]string{
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"go test ./..."}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"FAIL pkg"}],"structuredContent":{"exit_code":1}},"isError":true}`,
		`{"type":"tool_execution_start","toolCallId":"c2","toolName":"bash","args":{"command":"ls"}}`,
		`{"type":"tool_execution_end","toolCallId":"c2","toolName":"bash","result":{"content":[{"type":"text","text":"README.md"}],"structuredContent":{"exit_code":0}},"isError":false}`,
	}, "\n")
	checks := parseBacktestChecks([]byte(stream))
	if len(checks) != 1 {
		t.Fatalf("checks = %+v, want only the go test call", checks)
	}
	if checks[0].Command != "go test ./..." || checks[0].ExitCode == nil || *checks[0].ExitCode != 1 ||
		!checks[0].IsError || checks[0].Output != "FAIL pkg" {
		t.Fatalf("check output wrong: %+v", checks[0])
	}
}

func TestBacktestRerunSplicesOnlyTimeoutAndErrorCells(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, _ := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	work := filepath.Join(dir, "work")
	cand, err := parseBacktestCandidate("m=github-copilot/claude-haiku-5.5")
	if err != nil {
		t.Fatal(err)
	}
	o := BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: repo, WorkRoot: work,
		Concurrency: 2, Timeout: time.Minute, Now: time.Unix(0, 0), Candidates: []BacktestCandidate{cand},
		SourceHome: filepath.Join(dir, "home")}
	cases, skipped, err := selectBacktestCohort(o)
	if err != nil {
		t.Fatal(err)
	}
	first := &fakeBacktestRunner{outcomes: map[string]BacktestOutcome{
		"m/run-b": {Status: "ok", Verdict: "PASS", Tokens: 10, WallMS: 100},
		"m/run-a": {Status: "timeout", WallMS: 300},
	}}
	report := buildBacktestReport(o, cases, skipped, runBacktestCells(o, first, cases))
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := marshalBacktest(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, backtestReportFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadBacktestReport(work)
	if err != nil {
		t.Fatal(err)
	}
	if got := backtestRerunIndexes(loaded.Cells); len(got) != 1 || loaded.Cells[got[0]].Case.RunID != "run-a" {
		t.Fatalf("rerun indexes = %v, want only the run-a timeout", got)
	}
	second := &fakeBacktestRunner{outcomes: map[string]BacktestOutcome{
		"m/run-a": {Status: "ok", Verdict: "FAIL", Tokens: 20, WallMS: 200},
	}}
	rerun := rerunBacktestReport(o, second, loaded)
	if second.calls != 1 {
		t.Fatalf("rerun calls = %d, want 1 (the timeout only)", second.calls)
	}
	if rerun.Cells[0].Case.RunID != "run-b" || rerun.Cells[0].Outcome != report.Cells[0].Outcome {
		t.Fatalf("completed cell changed: %+v", rerun.Cells[0].Outcome)
	}
	if rerun.Cells[1].Case.RunID != "run-a" || rerun.Cells[1].Outcome.Status != "ok" || rerun.Cells[1].Outcome.Verdict != "FAIL" {
		t.Fatalf("timeout cell not spliced: %+v", rerun.Cells[1].Outcome)
	}
	if rerun.CreatedAt != report.CreatedAt || len(rerun.Cells) != len(report.Cells) {
		t.Fatalf("rerun changed the cohort header or cell count")
	}
}

// A brief that cites a commit missing from the repository skips its case with a
// reason, while a case whose cited commit resolves keeps it in the checkout list.
func TestBacktestCohortSkipsCaseWhoseCitedCommitIsMissing(t *testing.T) {
	dir := backtestFixtureDir(t)
	store, loop, base := backtestFixture(t, dir)
	repo := filepath.Join(dir, "repo")
	missing := "abcdef1234567890abcdef1234567890abcdef12"
	if err := os.WriteFile(filepath.Join(loop, "run-a", "brief.md"), []byte("fixes "+missing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loop, "run-b", "brief.md"), []byte("follows "+base[:12]), 0o644); err != nil {
		t.Fatal(err)
	}
	cases, skipped, err := selectBacktestCohort(BacktestOpts{StorePath: store, LoopDir: loop, Seat: "build", Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 2 || skipped[1].RunID != "run-a" || skipped[1].Reason != "referenced base commit unavailable" {
		t.Fatalf("skipped = %+v, want run-a skipped for the missing cited commit", skipped)
	}
	if len(cases) != 1 || cases[0].RunID != "run-b" || len(cases[0].CheckoutSHAs) != 1 || cases[0].CheckoutSHAs[0] != base {
		t.Fatalf("cases = %+v, want run-b with base as its only checkout commit", cases)
	}
}

// A blocked run is its own outcome: it is no FAIL, so it never counts as a false
// reject or a false pass and is not a valid agreement case.
func TestBacktestBlockedIsSeparateFromFail(t *testing.T) {
	cands := []BacktestCandidate{{Label: "m"}}
	cells := []BacktestCell{
		{Candidate: cands[0], Case: BacktestCase{Index: 0, BaselineVerdict: "PASS"},
			Outcome: BacktestOutcome{Status: "blocked", Verdict: "BLOCKED"}},
		{Candidate: cands[0], Case: BacktestCase{Index: 1, BaselineVerdict: "FAIL"},
			Outcome: BacktestOutcome{Status: "ok", Verdict: "FAIL"}},
	}
	got := summarizeBacktestCandidates(cands, cells, nil)[0]
	if got.Blocked != 1 || got.FalseReject != 0 || got.FalsePass != 0 || got.Agree != 1 || got.Valid != 1 {
		t.Fatalf("blocked counts = blocked %d false_reject %d false_pass %d agree %d valid %d; want 1 0 0 1 1",
			got.Blocked, got.FalseReject, got.FalsePass, got.Agree, got.Valid)
	}
}

// A replayed brief that writes into a live .tillr/loop run artifacts directory is
// pointed at the cell's scratch directory, so the live store is never written.
func TestBacktestBriefRedirectsLoopArtifactsToScratch(t *testing.T) {
	brief := "mkdir -p /workspace/.tillr/loop/run-7/artifacts and write /workspace/.tillr/loop/run-7/artifacts/review.md; lane /srv/repo/.tillr/lanes/lane-1/worktree/main.go"
	c := BacktestCase{Seat: "build", Prompt: brief}
	got := frameBacktestBrief(c, "/isolated", "/scratch/cell/artifacts")
	want := "mkdir -p /scratch/cell/artifacts and write /scratch/cell/artifacts/review.md; lane /isolated/main.go" + "\n\n" + backtestBuildSeatNote + "\n"
	if got != want {
		t.Fatalf("framed brief = %q, want %q", got, want)
	}
	if strings.Contains(got, ".tillr/") {
		t.Fatalf("a live .tillr path survived: %q", got)
	}
}

// A review brief ends with the one-line verdict protocol; other seats get none.
func TestBacktestReviewBriefCarriesVerdictProtocol(t *testing.T) {
	review := frameBacktestBrief(BacktestCase{Seat: "review", Prompt: "review the diff"}, "/w", "/s")
	if !strings.HasSuffix(review, backtestReviewProtocolNote+"\n") {
		t.Fatalf("review brief lacks the protocol note: %q", review)
	}
	for _, want := range []string{"RESULT: done", "RESULT: failed", "RESULT: blocked"} {
		if !strings.Contains(backtestReviewProtocolNote, want) {
			t.Fatalf("protocol note does not name %q: %q", want, backtestReviewProtocolNote)
		}
	}
	build := frameBacktestBrief(BacktestCase{Seat: "build", Prompt: "build it"}, "/w", "/s")
	if build != "build it\n\n"+backtestBuildSeatNote+"\n" {
		t.Fatalf("build brief = %q, want the build ending note appended", build)
	}
}

// A final message that rejects the candidate under an explicit header and still
// ends with RESULT: done is a rejection, not an approval.
func TestBacktestRejectedDoneScoresFailOnReview(t *testing.T) {
	rejected := backtestTurnLine("assistant", "REVIEW: candidate rejected.\nUnmet: criterion 2.\nRESULT: done")
	if s := parseBacktestStream([]byte(rejected + "\n")); !s.RejectedDone || s.Verdict != "PASS" {
		t.Fatalf("stream rejected/verdict = %v/%q, want true/PASS as the raw footer", s.RejectedDone, s.Verdict)
	}
	dir := backtestFixtureDir(t)
	stub := filepath.Join(dir, "pi")
	stream := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(stream, []byte(rejected+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat "+stream+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(prompt, []byte("prompt"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := BacktestJob{
		Candidate:    BacktestCandidate{Label: "mai", Model: "github-copilot/mai-code-2"},
		Worktree:     dir,
		PromptFile:   prompt,
		ArtifactFile: filepath.Join(dir, "artifact.jsonl"),
	}
	job.Case.Seat = "review"
	out := PiRunner{Bin: stub}.RunCase(t.Context(), job)
	if out.Verdict != "FAIL" || out.VerdictNote == "" || out.Status != "ok" {
		t.Fatalf("review verdict/note/status = %q/%q/%q, want FAIL with note, ok", out.Verdict, out.VerdictNote, out.Status)
	}
	job.Case.Seat = "build"
	if out := (PiRunner{Bin: stub}).RunCase(t.Context(), job); out.Verdict != "PASS" || out.VerdictNote != "" {
		t.Fatalf("build verdict/note = %q/%q, want PASS with no note", out.Verdict, out.VerdictNote)
	}
}

// A plain RESULT: done, and a rejection that already ends RESULT: failed, keep
// their verdicts; the guardrail only changes rejected-then-done.
func TestBacktestRejectedDoneLeavesOtherFootersAlone(t *testing.T) {
	cases := map[string]bool{
		"all good\nRESULT: done":                               false,
		"REVIEW: candidate rejected.\nRESULT: failed":          false,
		"Verdict: CHANGES REQUESTED\nRESULT: failed":           false,
		"RESULT: done\nREVIEW: candidate rejected.":            false,
		"**Verdict: CHANGES REQUESTED**\nfix it\nRESULT: done": true,
		"review: Candidate Rejected\nRESULT: done":             true,
	}
	for text, want := range cases {
		if got := backtestRejectedDone(text); got != want {
			t.Fatalf("backtestRejectedDone(%q) = %v, want %v", text, got, want)
		}
	}
}

// review and plan cells run pi with an allowlist that has no edit or write tool;
// build and design cells keep pi's default tools.
func TestBacktestPiRunnerRestrictsReadOnlySeatTools(t *testing.T) {
	dir := backtestFixtureDir(t)
	stub := filepath.Join(dir, "pi")
	argv := filepath.Join(dir, "argv.txt")
	stream := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(stream, []byte(backtestTurnLine("assistant", "RESULT: done")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argv + "\ncat " + stream + "\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(prompt, []byte("prompt"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := BacktestJob{
		Candidate:    BacktestCandidate{Label: "m", Model: "github-copilot/claude-haiku-5.5"},
		Worktree:     dir,
		PromptFile:   prompt,
		ArtifactFile: filepath.Join(dir, "artifact.jsonl"),
	}
	toolsArg := func(seat string) string {
		t.Helper()
		job.Case.Seat = seat
		if out := (PiRunner{Bin: stub}).RunCase(t.Context(), job); out.Status != "ok" {
			t.Fatalf("%s status = %q, want ok", seat, out.Status)
		}
		raw, err := os.ReadFile(argv)
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSpace(string(raw)), "\n")
		for i, a := range args {
			if a == "--tools" {
				if i+1 >= len(args) {
					t.Fatalf("%s: --tools has no value in %q", seat, args)
				}
				return args[i+1]
			}
		}
		return ""
	}
	for _, seat := range []string{"review", "plan", "Review", "PLAN"} {
		got := toolsArg(seat)
		if got != "read,grep,find,ls,bash" {
			t.Fatalf("%s --tools = %q, want read,grep,find,ls,bash", seat, got)
		}
		for _, banned := range []string{"edit", "write"} {
			if strings.Contains(","+got+",", ","+banned+",") {
				t.Fatalf("%s --tools %q enables %s", seat, got, banned)
			}
		}
	}
	for _, seat := range []string{"build", "design"} {
		if got := toolsArg(seat); got != "" {
			t.Fatalf("%s --tools = %q, want no restriction", seat, got)
		}
	}
}

// A replayed plan brief ends with the read-only plan-seat reminder; other seats
// get no reminder.
func TestBacktestPlanBriefCarriesReadOnlyReminder(t *testing.T) {
	plan := frameBacktestBrief(BacktestCase{Seat: "plan", Prompt: "## Report shape\nbuild it"}, "/w", "/s")
	if !strings.HasSuffix(plan, backtestPlanSeatNote+"\n") {
		t.Fatalf("plan brief lacks the reminder: %q", plan)
	}
	for _, want := range []string{"read-only `plan` seat", "Do NOT edit or commit", "RESULT: blocked"} {
		if !strings.Contains(backtestPlanSeatNote, want) {
			t.Fatalf("plan reminder does not contain %q: %q", want, backtestPlanSeatNote)
		}
	}
	build := frameBacktestBrief(BacktestCase{Seat: "build", Prompt: "build it"}, "/w", "/s")
	if build != "build it\n\n"+backtestBuildSeatNote+"\n" {
		t.Fatalf("build brief = %q, want the build ending note appended", build)
	}
}

func TestBacktestStagesReplayInputsAndVerdictPathsInScratch(t *testing.T) {
	dir := backtestFixtureDir(t)
	repo := filepath.Join(dir, "repo")
	runDir := filepath.Join(repo, ".tillr", "loop", "run-verify")
	if err := os.MkdirAll(filepath.Join(runDir, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	conflict := filepath.Join(runDir, "conflict.json")
	statement := filepath.Join(runDir, "statement.md")
	verdict := filepath.Join(runDir, "artifacts", "verdict")
	if err := os.WriteFile(conflict, []byte("{\"kind\":\"conflict\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statement, []byte("blocked item statement\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	scratchRoot := filepath.Join(dir, "work", "scratch", "cell")
	prompt := "Read " + conflict + " and " + statement + "; write " + verdict + ".\n"
	rewritten, err := stageBacktestReplayInputs(repo, prompt, scratchRoot)
	if err != nil {
		t.Fatal(err)
	}
	inputDir := filepath.Join(scratchRoot, "inputs")
	for _, name := range []string{"conflict.json", "statement.md"} {
		path := filepath.Join(inputDir, name)
		if !strings.Contains(rewritten, path) {
			t.Fatalf("rewritten prompt lacks staged %s: %s", name, rewritten)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o444 {
			t.Fatalf("staged %s mode = %o, want 0444", name, info.Mode().Perm())
		}
	}
	if strings.Contains(rewritten, conflict) || strings.Contains(rewritten, statement) {
		t.Fatalf("rewritten input prompt still names a live staged input: %s", rewritten)
	}

	brief := frameBacktestBrief(BacktestCase{Seat: "verify", Prompt: rewritten}, "/isolated/worktree", filepath.Join(scratchRoot, "artifacts"))
	wantVerdict := filepath.Join(scratchRoot, "artifacts", "verdict")
	if !strings.Contains(brief, wantVerdict) || strings.Contains(brief, runDir) {
		t.Fatalf("verdict path was not isolated: %s", brief)
	}
}

type observingBacktestRunner struct {
	t    *testing.T
	head string
}

func (r *observingBacktestRunner) RunCase(_ context.Context, job BacktestJob) BacktestOutcome {
	r.t.Helper()
	r.head = backtestTestGit(r.t, job.Worktree, "rev-parse", "HEAD")
	return BacktestOutcome{Status: "ok", Verdict: "PASS"}
}

func TestBacktestCellChecksOutJudgedCandidateCommit(t *testing.T) {
	dir := backtestFixtureDir(t)
	repo := filepath.Join(dir, "repo")
	base := initBacktestRepo(t, repo)
	candidate := commitBacktestFile(t, repo, "candidate.txt")
	runner := &observingBacktestRunner{t: t}
	cell := runBacktestCell(BacktestOpts{
		Repo: repo, WorkRoot: filepath.Join(dir, "work"), Timeout: time.Minute,
		SourceHome: filepath.Join(dir, "home"),
	}, runner, BacktestCase{
		Index: 1, RunID: "run-verify", Seat: "verify", BaseSHA: base,
		CheckoutSHAs: []string{base, candidate}, JudgedSHA: candidate,
		Prompt: "verify candidate",
	}, BacktestCandidate{Label: "fixture"})
	if cell.Error != "" {
		t.Fatal(cell.Error)
	}
	if runner.head != candidate {
		t.Fatalf("replay HEAD = %s, want judged candidate %s (base %s)", runner.head, candidate, base)
	}
}
