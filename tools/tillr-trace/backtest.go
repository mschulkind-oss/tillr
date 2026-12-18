package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Node-level backtesting (TILLR-226). `backtest` replays the recorded brief of
// completed workflow nodes against candidate models in detached worktrees at
// each run's base_sha, and scores each candidate against the recorded verdict.
// It is operator-invoked. It opens the store read-only, never writes the
// checkout, and writes only under --work-root and the operator's --out paths.

const (
	backtestSchemaVersion = 1
	backtestSummaryKind   = "backtest.summary"
	backtestAggregateKind = "backtest.aggregate"
)

var backtestFooter = regexp.MustCompile(`RESULT: (done|blocked|failed|trunk-broken)`)

// backtestVerdictFromText maps the last RESULT footer in a final assistant text
// to PASS (done) or FAIL (any other footer). No footer is "", which is no verdict.
func backtestVerdictFromText(text string) string {
	m := backtestFooter.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return ""
	}
	if m[len(m)-1][1] == "done" {
		return "PASS"
	}
	return "FAIL"
}

// backtestStreamTurn is a message_end or turn_end line of `pi --mode json`. Only
// its assistant text blocks can carry a verdict; prompts, tool results and
// thinking blocks never do.
type backtestStreamTurn struct {
	Type    string `json:"type"`
	Message struct {
		Role     string `json:"role"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Content  []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			TotalTokens int64 `json:"totalTokens"`
			Cost        struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
}

// finalText is the text of the message, its text blocks joined in order.
func (t backtestStreamTurn) finalText() string {
	var parts []string
	for _, block := range t.Message.Content {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// backtestStream is what a `pi --mode json` stream says: the verdict footer,
// the first model turn's model, and the sums over every turn_end line.
type backtestStream struct {
	Verdict string
	Model   string
	Tokens  int64
	CostUSD float64
	// finalText is the text of the last assistant message; the verdict reads it.
	finalText string
	// Error is the errorMessage of an assistant message that stopped with
	// stopReason "error". An errored stream has no verdict.
	Error string
}

// backtestStreamError is the assistant-message shape Pi writes when a provider
// call fails; it appears on message_end and turn_end lines.
type backtestStreamError struct {
	Message struct {
		Role         string `json:"role"`
		StopReason   string `json:"stopReason"`
		ErrorMessage string `json:"errorMessage"`
	} `json:"message"`
}

// parseBacktestStream reads the verdict from the final assistant text block
// only. A RESULT line anywhere else in the stream is not a verdict.
func parseBacktestStream(raw []byte) backtestStream {
	var s backtestStream
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if bytes.Contains(line, []byte(`"stopReason"`)) || bytes.Contains(line, []byte(`"errorMessage"`)) {
			var e backtestStreamError
			if json.Unmarshal(line, &e) == nil && e.Message.Role == "assistant" &&
				(e.Message.StopReason == "error" || e.Message.ErrorMessage != "") {
				s.Error = e.Message.ErrorMessage
				if s.Error == "" {
					s.Error = "assistant stopped with stopReason error"
				}
			}
		}
		if !bytes.Contains(line, []byte(`"message_end"`)) && !bytes.Contains(line, []byte(`"turn_end"`)) {
			continue
		}
		var t backtestStreamTurn
		if json.Unmarshal(line, &t) != nil || (t.Type != "turn_end" && t.Type != "message_end") {
			continue
		}
		if t.Message.Role == "assistant" {
			s.finalText = t.finalText()
		}
		if t.Type != "turn_end" {
			continue
		}
		if s.Model == "" && t.Message.Model != "" {
			s.Model = t.Message.Model
			if t.Message.Provider != "" {
				s.Model = t.Message.Provider + "/" + t.Message.Model
			}
		}
		s.Tokens += t.Message.Usage.TotalTokens
		s.CostUSD += t.Message.Usage.Cost.Total
	}
	s.Verdict = backtestVerdictFromText(s.finalText)
	if s.Error != "" {
		s.Verdict = ""
	}
	return s
}

// BacktestCandidate is one model to replay against: `label=provider/model[:thinking]`.
type BacktestCandidate struct {
	Label    string
	Model    string // provider/model
	Thinking string
}

func parseBacktestCandidate(spec string) (BacktestCandidate, error) {
	var c BacktestCandidate
	rest := spec
	if label, val, ok := strings.Cut(spec, "="); ok {
		c.Label, rest = label, val
	}
	c.Model = rest
	if i := strings.LastIndex(rest, ":"); i >= 0 && !strings.Contains(rest[i+1:], "/") {
		c.Model, c.Thinking = rest[:i], rest[i+1:]
	}
	provider, name, ok := strings.Cut(c.Model, "/")
	if !ok || provider == "" || name == "" {
		return c, fmt.Errorf("candidate %q: expected provider/model[:thinking]", spec)
	}
	if c.Label == "" {
		c.Label = rest
	}
	return c, nil
}

// BacktestCase is one historical node, with every input resolved and immutable.
type BacktestCase struct {
	Index           int
	RunID           string
	ItemID          string
	Seat            string
	Node            string
	BaseSHA         string
	Prompt          string
	BaselineVerdict string
	BaselineModel   string
	BaselineCostUSD float64
	BaselineTokens  int64
	BaselineWallMS  int64
}

type BacktestSkip struct {
	RunID  string `json:"run_id"`
	ItemID string `json:"item_id"`
	Reason string `json:"reason"`
}

// BacktestOpts is the parsed `backtest` command.
type BacktestOpts struct {
	StorePath   string
	LoopDir     string
	Repo        string
	Seat        string
	Node        string
	Runs        []string
	Items       []string
	Limit       int
	Balanced    bool
	Since       time.Time
	Candidates  []BacktestCandidate
	Concurrency int
	Timeout     time.Duration
	WorkRoot    string
	DryRun      bool
	RepoTag     string
	Now         time.Time
}

type backtestRunRow struct {
	RunID, ItemID, Seat string
	Node                *string
	Started, Finished   int64
	Tokens              *int64
	Cost                *float64
	Refs                *string
}

// selectBacktestCohort reads the store read-only and resolves each candidate
// historical run. A run without its base_sha, brief or baseline footer is
// skipped with its reason; it never enters the cohort.
func selectBacktestCohort(o BacktestOpts) ([]BacktestCase, []BacktestSkip, error) {
	st := openStore(o.StorePath)
	defer st.Close()
	if st.State != "ok" {
		return nil, nil, fmt.Errorf("store %s is %s", st.Path, st.State)
	}
	rows, err := st.DB.Query(`SELECT run_id, item_id, seat, node, started_at, finished_at,
		usage_tokens, usage_cost_usd, artifact_refs FROM runs
		WHERE item_id IS NOT NULL AND seat IS NOT NULL AND finished_at > 0
		ORDER BY started_at DESC, run_id DESC`)
	if err != nil {
		return nil, nil, fmt.Errorf("query runs in %s: %w", o.StorePath, err)
	}
	var raw []backtestRunRow
	for rows.Next() {
		var r backtestRunRow
		if err := rows.Scan(&r.RunID, &r.ItemID, &r.Seat, &r.Node, &r.Started, &r.Finished,
			&r.Tokens, &r.Cost, &r.Refs); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan runs in %s: %w", o.StorePath, err)
		}
		raw = append(raw, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("iterate runs in %s: %w", o.StorePath, err)
	}
	rows.Close()

	runs := stringSet(o.Runs)
	items := stringSet(o.Items)
	explicit := len(runs)+len(items) > 0
	var skipped []BacktestSkip
	var pass, fail, eligible []BacktestCase
	for _, r := range raw {
		if o.Seat != "" && r.Seat != o.Seat {
			continue
		}
		if o.Node != "" && (r.Node == nil || *r.Node != o.Node) {
			continue
		}
		if explicit && !runs[r.RunID] && !items[r.ItemID] {
			continue
		}
		if !o.Since.IsZero() && time.UnixMilli(r.Started).Before(o.Since) {
			continue
		}
		c, reason := resolveBacktestCase(o.LoopDir, r)
		if reason != "" {
			skipped = append(skipped, BacktestSkip{RunID: r.RunID, ItemID: r.ItemID, Reason: reason})
			continue
		}
		if c.BaselineVerdict == "PASS" {
			pass = append(pass, c)
		} else {
			fail = append(fail, c)
		}
		eligible = append(eligible, c)
		if !o.Balanced && o.Limit > 0 && len(eligible) >= o.Limit {
			break
		}
	}
	var chosen []BacktestCase
	if o.Balanced {
		chosen = interleaveBacktestCases(pass, fail, o.Limit)
	} else {
		chosen = eligible
		if o.Limit > 0 && len(chosen) > o.Limit {
			chosen = chosen[:o.Limit]
		}
	}
	for i := range chosen {
		chosen[i].Index = i + 1
	}
	return chosen, skipped, nil
}

func stringSet(values []string) map[string]bool {
	set := map[string]bool{}
	for _, v := range values {
		set[v] = true
	}
	return set
}

// interleaveBacktestCases takes pass and fail alternately, so the cohort mixes
// both verdicts when both exist. A limit of 0 keeps everything.
func interleaveBacktestCases(pass, fail []BacktestCase, limit int) []BacktestCase {
	var out []BacktestCase
	for i, j := 0, 0; i < len(pass) || j < len(fail); {
		if i < len(pass) {
			out = append(out, pass[i])
			i++
		}
		if j < len(fail) {
			out = append(out, fail[j])
			j++
		}
		if limit > 0 && len(out) >= limit {
			return out[:limit]
		}
	}
	return out
}

// resolveBacktestCase reads a run's recorded inputs from the loop directory and
// its baseline footer from its recorded log. A non-empty reason means the run
// is not replayable.
func resolveBacktestCase(loopDir string, r backtestRunRow) (BacktestCase, string) {
	dir := filepath.Join(loopDir, r.RunID)
	base, err := os.ReadFile(filepath.Join(dir, "base_sha"))
	if err != nil || strings.TrimSpace(string(base)) == "" {
		return BacktestCase{}, "base_sha unavailable"
	}
	brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
	if err != nil {
		return BacktestCase{}, "brief.md unavailable"
	}
	logPath := parseArtifactRefs(r.Refs)["log"]
	if logPath == "" || !fileExists(logPath) {
		return BacktestCase{}, "baseline run log unavailable"
	}
	logRaw, err := os.ReadFile(logPath)
	if err != nil {
		return BacktestCase{}, "baseline run log unreadable"
	}
	stream := parseBacktestStream(logRaw)
	if stream.Verdict == "" {
		return BacktestCase{}, "no RESULT footer in baseline run log"
	}
	c := BacktestCase{
		RunID:           r.RunID,
		ItemID:          r.ItemID,
		Seat:            r.Seat,
		BaseSHA:         strings.TrimSpace(string(base)),
		Prompt:          string(brief),
		BaselineVerdict: stream.Verdict,
		BaselineModel:   stream.Model,
		BaselineWallMS:  max(0, r.Finished-r.Started),
	}
	if r.Node != nil {
		c.Node = *r.Node
	}
	if r.Tokens != nil {
		c.BaselineTokens = *r.Tokens
	}
	if r.Cost != nil {
		c.BaselineCostUSD = *r.Cost
	}
	return c, ""
}

// BacktestOutcome is one candidate's run of one case.
type BacktestOutcome struct {
	Status  string // ok, timeout, error, no-footer, failed
	Verdict string // PASS, FAIL, or "" when there is no footer or the stream errored
	Error   string // the Pi errorMessage when Status is error
	CostUSD float64
	Tokens  int64
	WallMS  int64
}

// BacktestJob is what a runner receives: the case, the candidate, a detached
// worktree at the case's base_sha, the prompt file, and the artifact path.
type BacktestJob struct {
	Case         BacktestCase
	Candidate    BacktestCandidate
	Worktree     string
	PromptFile   string
	ArtifactFile string
}

// BacktestRunner runs one candidate on one case. The default is PiRunner; tests
// inject a fake so no live model is called.
type BacktestRunner interface {
	RunCase(ctx context.Context, job BacktestJob) BacktestOutcome
}

// PiRunner runs `pi` non-interactively as run-pi does for read-only runs:
// --print --mode json, --no-session, and no extensions, skills, context files,
// prompt templates or MCP. The prompt is piped on stdin.
type PiRunner struct {
	Bin string
}

func (r PiRunner) RunCase(ctx context.Context, job BacktestJob) BacktestOutcome {
	bin := r.Bin
	if bin == "" {
		bin = "pi"
	}
	args := []string{"--print", "--mode", "json", "--model", job.Candidate.Model,
		"--no-session", "--no-extensions", "--no-skills", "--no-context-files",
		"--no-prompt-templates", "--no-mcp"}
	if job.Candidate.Thinking != "" {
		args = append(args, "--thinking", job.Candidate.Thinking)
	}
	prompt, err := os.Open(job.PromptFile)
	if err != nil {
		return BacktestOutcome{Status: "failed"}
	}
	defer prompt.Close()
	artifact, err := os.Create(job.ArtifactFile)
	if err != nil {
		return BacktestOutcome{Status: "failed"}
	}
	defer artifact.Close()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = job.Worktree
	cmd.Env = piRunnerEnv(os.Environ())
	cmd.Stdin = prompt
	cmd.Stdout = artifact
	start := time.Now()
	runErr := cmd.Run()
	wall := time.Since(start).Milliseconds()
	raw, _ := os.ReadFile(job.ArtifactFile)
	stream := parseBacktestStream(raw)
	out := BacktestOutcome{Verdict: stream.Verdict, Error: stream.Error, CostUSD: stream.CostUSD, Tokens: stream.Tokens, WallMS: wall}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		out.Status = "timeout"
		out.Verdict = ""
	case stream.Error != "":
		out.Status = "error"
	case stream.Verdict == "":
		out.Status = "no-footer"
		if runErr != nil {
			out.Status = "failed"
		}
	default:
		out.Status = "ok"
	}
	return out
}

// piRunnerEnv is the child environment for a candidate run. It drops an ambient
// PI_CACHE_RETENTION, as run-pi does for a backend whose cache_retention is
// "short" or "none": a replay has no cache to keep, and a model that refuses
// long retention fails the call with a 400 instead of a verdict.
func piRunnerEnv(environ []string) []string {
	env := make([]string, 0, len(environ))
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "PI_CACHE_RETENTION=") {
			env = append(env, kv)
		}
	}
	return env
}

// BacktestCell is one candidate on one case, with the scored outcome.
type BacktestCell struct {
	Case      BacktestCase
	Candidate BacktestCandidate
	Outcome   BacktestOutcome
	Artifact  string
	Error     string
	// Committed is whether the checkout's HEAD moved past the case's base_sha.
	Committed bool `json:"committed"`
	// GitDiff is the diff from base_sha, bounded to backtestInlineDiffLimit.
	GitDiff string `json:"git_diff"`
	// GitDiffFile is the full diff, written beside the artifact; empty when there is no diff.
	GitDiffFile  string                `json:"git_diff_file"`
	CheckOutputs []BacktestCheckOutput `json:"check_outputs"`
}

func backtestSafeName(label string) string {
	return regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(label, "_")
}

// backtestCellPair is one (case, candidate) cell to run.
type backtestCellPair struct {
	Case      BacktestCase
	Candidate BacktestCandidate
}

// runBacktestCell materializes the isolated checkout, runs the candidate under
// the timeout, records what the checkout and stream show, and removes the
// checkout afterwards.
func runBacktestCell(o BacktestOpts, runner BacktestRunner, c BacktestCase, cand BacktestCandidate) BacktestCell {
	cell := BacktestCell{Case: c, Candidate: cand}
	stem := fmt.Sprintf("%03d-%s-%s", c.Index, c.RunID, backtestSafeName(cand.Label))
	work := filepath.Join(o.WorkRoot, "worktrees", stem)
	fail := func(err error) BacktestCell {
		cell.Error = err.Error()
		cell.Outcome.Status = "failed"
		return cell
	}
	if err := os.MkdirAll(filepath.Dir(work), 0o755); err != nil {
		return fail(err)
	}
	cleanup, err := backtestCheckoutAdd(o.Repo, c.BaseSHA, work)
	if err != nil {
		return fail(err)
	}
	defer cleanup()
	promptFile := filepath.Join(o.WorkRoot, "prompts", stem+".md")
	artifact := filepath.Join(o.WorkRoot, "artifacts", stem+".jsonl")
	diffFile := filepath.Join(o.WorkRoot, "artifacts", stem+".diff")
	for _, dir := range []string{filepath.Dir(promptFile), filepath.Dir(artifact)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fail(err)
		}
	}
	if err := os.WriteFile(promptFile, []byte(rewriteBacktestPrompt(c.Prompt, work)), 0o644); err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	cell.Artifact = artifact
	cell.Outcome = runner.RunCase(ctx, BacktestJob{
		Case: c, Candidate: cand, Worktree: work, PromptFile: promptFile, ArtifactFile: artifact,
	})
	committed, diff, diffPath, err := backtestCaptureGit(work, c.BaseSHA, diffFile)
	if err != nil {
		cell.Error = err.Error()
	}
	cell.Committed, cell.GitDiff, cell.GitDiffFile = committed, diff, diffPath
	raw, _ := os.ReadFile(artifact)
	cell.CheckOutputs = parseBacktestChecks(raw)
	return cell
}

// runBacktestCells runs every (case, candidate) pair with at most Concurrency
// in flight. Cells come back in case-then-candidate order.
func runBacktestCells(o BacktestOpts, runner BacktestRunner, cases []BacktestCase) []BacktestCell {
	var pairs []backtestCellPair
	for _, c := range cases {
		for _, cand := range o.Candidates {
			pairs = append(pairs, backtestCellPair{Case: c, Candidate: cand})
		}
	}
	return runBacktestPairs(o, runner, pairs)
}

// runBacktestPairs runs the given cells with at most Concurrency in flight. The
// result has one cell per pair, in pair order.
func runBacktestPairs(o BacktestOpts, runner BacktestRunner, pairs []backtestCellPair) []BacktestCell {
	cells := make([]BacktestCell, len(pairs))
	conc := o.Concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for idx, p := range pairs {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, p backtestCellPair) {
			defer wg.Done()
			defer func() { <-sem }()
			cells[idx] = runBacktestCell(o, runner, p.Case, p.Candidate)
		}(idx, p)
	}
	wg.Wait()
	return cells
}

// CandidateSummary is the per-model aggregate. Agree, false-pass and false-reject
// count only cases where the candidate produced a verdict.
type CandidateSummary struct {
	Label        string  `json:"label"`
	Cases        int     `json:"cases"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	TotalTokens  int64   `json:"total_tokens"`
	AvgWallMS    int64   `json:"avg_wall_ms"`
	Agree        int     `json:"agree"`
	FalsePass    int     `json:"false_pass"`
	FalseReject  int     `json:"false_reject"`
	Timeouts     int     `json:"timeouts"`
	NoFooter     int     `json:"no_footer"`
}

func summarizeBacktestCandidates(cands []BacktestCandidate, cells []BacktestCell) []CandidateSummary {
	var out []CandidateSummary
	for _, cand := range cands {
		s := CandidateSummary{Label: cand.Label}
		var wall int64
		for _, cell := range cells {
			if cell.Candidate.Label != cand.Label {
				continue
			}
			s.Cases++
			s.TotalCostUSD += cell.Outcome.CostUSD
			s.TotalTokens += cell.Outcome.Tokens
			wall += cell.Outcome.WallMS
			switch cell.Outcome.Status {
			case "timeout":
				s.Timeouts++
			case "no-footer":
				s.NoFooter++
			}
			// Only an ok cell carries a scored verdict; timeouts and errors never do.
			if cell.Outcome.Status != "ok" {
				continue
			}
			base := cell.Case.BaselineVerdict
			v := cell.Outcome.Verdict
			if v == base {
				s.Agree++
			}
			if base == "FAIL" && v == "PASS" {
				s.FalsePass++
			}
			if base == "PASS" && v == "FAIL" {
				s.FalseReject++
			}
		}
		if s.Cases > 0 {
			s.AvgWallMS = wall / int64(s.Cases)
		}
		out = append(out, s)
	}
	return out
}

// BacktestReport is the local comparison report. It names runs, items and
// artifact paths, so it stays on the operator's machine; the summary is the
// shareable form.
type BacktestReport struct {
	SchemaVersion int                `json:"schema_version"`
	Kind          string             `json:"kind"`
	Seat          string             `json:"seat,omitempty"`
	Node          string             `json:"node,omitempty"`
	CreatedAt     string             `json:"created_at"`
	DryRun        bool               `json:"dry_run"`
	WorkRoot      string             `json:"work_root,omitempty"`
	Cohort        []BacktestCase     `json:"cohort"`
	Skipped       []BacktestSkip     `json:"skipped"`
	Candidates    []CandidateSummary `json:"candidates"`
	Cells         []BacktestCell     `json:"cells"`
}

func buildBacktestReport(o BacktestOpts, cases []BacktestCase, skipped []BacktestSkip, cells []BacktestCell) BacktestReport {
	return BacktestReport{
		SchemaVersion: backtestSchemaVersion,
		Kind:          "backtest.report",
		Seat:          o.Seat,
		Node:          o.Node,
		CreatedAt:     o.Now.UTC().Format(time.RFC3339),
		DryRun:        o.DryRun,
		WorkRoot:      o.WorkRoot,
		Cohort:        cases,
		Skipped:       skipped,
		Candidates:    summarizeBacktestCandidates(o.Candidates, cells),
		Cells:         cells,
	}
}

// BacktestSummary is the sanitized, shareable form. It carries only aggregate
// counts and anonymized per-case tuples: no source, paths, SHAs, item IDs,
// titles, briefs or run IDs. backtestSummaryKeys is the closed key set the
// unit test enforces.
type BacktestSummary struct {
	SchemaVersion int                `json:"schema_version"`
	Kind          string             `json:"kind"`
	RepoTag       string             `json:"repo_tag"`
	Seat          string             `json:"seat"`
	Node          string             `json:"node"`
	CreatedAt     string             `json:"created_at"`
	BaselineModel string             `json:"baseline_model"`
	Candidates    []SummaryCandidate `json:"candidates"`
}

type SummaryCandidate struct {
	Label        string        `json:"label"`
	Cases        int           `json:"cases"`
	TotalCostUSD float64       `json:"total_cost_usd"`
	TotalTokens  int64         `json:"total_tokens"`
	AvgWallMS    int64         `json:"avg_wall_ms"`
	Agree        int           `json:"agree"`
	FalsePass    int           `json:"false_pass"`
	FalseReject  int           `json:"false_reject"`
	Timeouts     int           `json:"timeouts"`
	NoFooter     int           `json:"no_footer"`
	CaseTuples   []SummaryCase `json:"case_tuples"`
}

type SummaryCase struct {
	CaseIndex        int     `json:"case_index"`
	BaselineVerdict  string  `json:"baseline_verdict"`
	CandidateVerdict string  `json:"candidate_verdict"`
	CostUSD          float64 `json:"cost_usd"`
	Tokens           int64   `json:"tokens"`
	WallMS           int64   `json:"wall_ms"`
	Status           string  `json:"status"`
}

func buildBacktestSummary(o BacktestOpts, report BacktestReport) BacktestSummary {
	baseline := ""
	if len(report.Cohort) > 0 {
		baseline = report.Cohort[0].BaselineModel
	}
	sum := BacktestSummary{
		SchemaVersion: backtestSchemaVersion,
		Kind:          backtestSummaryKind,
		RepoTag:       o.RepoTag,
		Seat:          o.Seat,
		Node:          o.Node,
		CreatedAt:     report.CreatedAt,
		BaselineModel: baseline,
		Candidates:    []SummaryCandidate{},
	}
	for _, cs := range report.Candidates {
		sc := SummaryCandidate{
			Label: cs.Label, Cases: cs.Cases, TotalCostUSD: cs.TotalCostUSD, TotalTokens: cs.TotalTokens,
			AvgWallMS: cs.AvgWallMS, Agree: cs.Agree, FalsePass: cs.FalsePass, FalseReject: cs.FalseReject,
			Timeouts: cs.Timeouts, NoFooter: cs.NoFooter, CaseTuples: []SummaryCase{},
		}
		for _, cell := range report.Cells {
			if cell.Candidate.Label != cs.Label {
				continue
			}
			sc.CaseTuples = append(sc.CaseTuples, SummaryCase{
				CaseIndex:        cell.Case.Index,
				BaselineVerdict:  cell.Case.BaselineVerdict,
				CandidateVerdict: cell.Outcome.Verdict,
				CostUSD:          cell.Outcome.CostUSD,
				Tokens:           cell.Outcome.Tokens,
				WallMS:           cell.Outcome.WallMS,
				Status:           cell.Outcome.Status,
			})
		}
		sum.Candidates = append(sum.Candidates, sc)
	}
	return sum
}

// BacktestAggregate merges sanitized summaries from several repositories.
type BacktestAggregate struct {
	SchemaVersion int                  `json:"schema_version"`
	Kind          string               `json:"kind"`
	Seat          string               `json:"seat"`
	Node          string               `json:"node"`
	Repos         []string             `json:"repos"`
	Candidates    []AggregateCandidate `json:"candidates"`
	PerRepo       []AggregateRepoRow   `json:"per_repo"`
}

type AggregateCandidate struct {
	Label        string  `json:"label"`
	Cases        int     `json:"cases"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	TotalTokens  int64   `json:"total_tokens"`
	AvgWallMS    int64   `json:"avg_wall_ms"`
	Agree        int     `json:"agree"`
	FalsePass    int     `json:"false_pass"`
	FalseReject  int     `json:"false_reject"`
	Timeouts     int     `json:"timeouts"`
	NoFooter     int     `json:"no_footer"`
	AgreeRate    float64 `json:"agree_rate"`
}

type AggregateRepoRow struct {
	RepoTag      string  `json:"repo_tag"`
	Label        string  `json:"label"`
	Cases        int     `json:"cases"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	Agree        int     `json:"agree"`
	FalsePass    int     `json:"false_pass"`
	FalseReject  int     `json:"false_reject"`
}

// readBacktestSummary decodes into the typed struct, so any field outside the
// summary schema is dropped rather than carried into an aggregate.
func readBacktestSummary(path string) (BacktestSummary, error) {
	var s BacktestSummary
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.Kind != backtestSummaryKind || s.SchemaVersion != backtestSchemaVersion {
		return s, fmt.Errorf("%s: not a %s schema_version %d document", path, backtestSummaryKind, backtestSchemaVersion)
	}
	return s, nil
}

// buildBacktestAggregate weights each candidate's wall time by its case count,
// and refuses summaries from different seats or nodes or repeated repo tags.
func buildBacktestAggregate(sums []BacktestSummary) (BacktestAggregate, error) {
	agg := BacktestAggregate{SchemaVersion: backtestSchemaVersion, Kind: backtestAggregateKind,
		Repos: []string{}, Candidates: []AggregateCandidate{}, PerRepo: []AggregateRepoRow{}}
	if len(sums) == 0 {
		return agg, fmt.Errorf("backtest-aggregate needs at least one summary")
	}
	agg.Seat, agg.Node = sums[0].Seat, sums[0].Node
	seen := map[string]bool{}
	byLabel := map[string]*AggregateCandidate{}
	var wallSum = map[string]int64{}
	for _, s := range sums {
		if s.Seat != agg.Seat || s.Node != agg.Node {
			return agg, fmt.Errorf("summary %q is for seat %q node %q, not seat %q node %q", s.RepoTag, s.Seat, s.Node, agg.Seat, agg.Node)
		}
		if seen[s.RepoTag] {
			return agg, fmt.Errorf("repo_tag %q appears in more than one summary", s.RepoTag)
		}
		seen[s.RepoTag] = true
		agg.Repos = append(agg.Repos, s.RepoTag)
		for _, c := range s.Candidates {
			a := byLabel[c.Label]
			if a == nil {
				a = &AggregateCandidate{Label: c.Label}
				byLabel[c.Label] = a
			}
			a.Cases += c.Cases
			a.TotalCostUSD += c.TotalCostUSD
			a.TotalTokens += c.TotalTokens
			wallSum[c.Label] += c.AvgWallMS * int64(c.Cases)
			a.Agree += c.Agree
			a.FalsePass += c.FalsePass
			a.FalseReject += c.FalseReject
			a.Timeouts += c.Timeouts
			a.NoFooter += c.NoFooter
			agg.PerRepo = append(agg.PerRepo, AggregateRepoRow{RepoTag: s.RepoTag, Label: c.Label, Cases: c.Cases,
				TotalCostUSD: c.TotalCostUSD, Agree: c.Agree, FalsePass: c.FalsePass, FalseReject: c.FalseReject})
		}
	}
	for label, a := range byLabel {
		if a.Cases > 0 {
			a.AvgWallMS = wallSum[label] / int64(a.Cases)
			a.AgreeRate = float64(a.Agree) / float64(a.Cases)
		}
		agg.Candidates = append(agg.Candidates, *a)
	}
	sort.Slice(agg.Candidates, func(i, j int) bool { return agg.Candidates[i].Label < agg.Candidates[j].Label })
	sort.Slice(agg.PerRepo, func(i, j int) bool {
		if agg.PerRepo[i].RepoTag != agg.PerRepo[j].RepoTag {
			return agg.PerRepo[i].RepoTag < agg.PerRepo[j].RepoTag
		}
		return agg.PerRepo[i].Label < agg.PerRepo[j].Label
	})
	sort.Strings(agg.Repos)
	return agg, nil
}

func renderBacktestAggregate(agg BacktestAggregate) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Backtest decision: seat %s, node %s\n\n", agg.Seat, agg.Node)
	fmt.Fprintf(&b, "Repos: %s\n\n", strings.Join(agg.Repos, ", "))
	b.WriteString("## Overall (weighted across repos)\n\n")
	b.WriteString("| Candidate | Cases | Total Cost | Avg Wall | Agree | Agree Rate | False-Pass | False-Reject | Timeout / No-Footer |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, c := range agg.Candidates {
		fmt.Fprintf(&b, "| %s | %d | $%.6f | %dms | %d | %.0f%% | %d | %d | %d / %d |\n",
			c.Label, c.Cases, c.TotalCostUSD, c.AvgWallMS, c.Agree, c.AgreeRate*100,
			c.FalsePass, c.FalseReject, c.Timeouts, c.NoFooter)
	}
	b.WriteString("\n## Per repo\n\n")
	b.WriteString("| Repo | Candidate | Cases | Total Cost | Agree | False-Pass | False-Reject |\n")
	b.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range agg.PerRepo {
		fmt.Fprintf(&b, "| %s | %s | %d | $%.6f | %d | %d | %d |\n",
			r.RepoTag, r.Label, r.Cases, r.TotalCostUSD, r.Agree, r.FalsePass, r.FalseReject)
	}
	return b.String()
}

func renderBacktestReport(r BacktestReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Backtest: seat %s, node %s\n\n", r.Seat, r.Node)
	fmt.Fprintf(&b, "Cohort: %d cases, %d skipped.\n\n", len(r.Cohort), len(r.Skipped))
	if r.DryRun {
		b.WriteString("Dry run: no candidate was run and no worktree was created.\n\n")
	}
	b.WriteString("## Per model\n\n")
	b.WriteString("| Candidate | Cases | Total Cost | Avg Wall | Agree vs Baseline | False-Pass | False-Reject | Timeout / No-Footer |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, c := range r.Candidates {
		fmt.Fprintf(&b, "| %s | %d | $%.6f | %dms | %d | %d | %d | %d / %d |\n",
			c.Label, c.Cases, c.TotalCostUSD, c.AvgWallMS, c.Agree, c.FalsePass, c.FalseReject, c.Timeouts, c.NoFooter)
	}
	b.WriteString("\n## Per case\n\n")
	b.WriteString("| # | Run | Item | Baseline | Candidate | Verdict | Status | Cost | Wall | Artifact |\n")
	b.WriteString("| ---: | --- | --- | --- | --- | --- | --- | ---: | ---: | --- |\n")
	for _, cell := range r.Cells {
		verdict := cell.Outcome.Verdict
		if verdict == "" {
			verdict = "-"
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | $%.6f | %dms | %s |\n",
			cell.Case.Index, cell.Case.RunID, cell.Case.ItemID, cell.Case.BaselineVerdict,
			cell.Candidate.Label, verdict, cell.Outcome.Status, cell.Outcome.CostUSD, cell.Outcome.WallMS, cell.Artifact)
	}
	if len(r.Skipped) > 0 {
		b.WriteString("\n## Skipped\n\n")
		for _, s := range r.Skipped {
			fmt.Fprintf(&b, "- %s (%s): %s\n", s.RunID, s.ItemID, s.Reason)
		}
	}
	return b.String()
}

// writeBacktestOutput writes to stdout, or to the --out path when one is named.
func writeBacktestOutput(out string, body []byte) error {
	if out == "" {
		_, err := os.Stdout.Write(body)
		return err
	}
	return os.WriteFile(out, body, 0o644)
}

func marshalBacktest(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
