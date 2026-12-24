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
// the historical replay commit (the candidate for review/verify), and scores
// each candidate against the recorded verdict.
// It is operator-invoked. It opens the store read-only, never writes the
// checkout, and writes only under --work-root and the operator's --out paths.

const (
	backtestSchemaVersion = 1
	backtestSummaryKind   = "backtest.summary"
	backtestAggregateKind = "backtest.aggregate"
)

var backtestFooter = regexp.MustCompile(`RESULT: (done|blocked|failed|trunk-broken)`)

// backtestRejectionHeader is an explicit review rejection written in a final
// message, such as `Verdict: CHANGES REQUESTED` or `REVIEW: candidate rejected.`.
var backtestRejectionHeader = regexp.MustCompile(`(?im)^[\s*#_>-]*(?:verdict:\s*changes requested|review:\s*candidate rejected)`)

var backtestSubstantiveRejection = regexp.MustCompile(`(?im)^[\s*#_>-]*(?:verdict:\s*(?:changes requested|fail(?:ed)?|rejected)|review:\s*(?:candidate )?rejected)\b`)
var backtestSubstantiveApproval = regexp.MustCompile(`(?im)^[\s*#_>-]*(?:verdict:\s*(?:approved|pass(?:ed)?)|review:\s*(?:candidate )?approved)\b`)

// backtestSubstantiveVerdict recovers an explicit review decision when the
// model omitted RESULT. The missing footer remains a protocol diagnostic, but
// the substantive verdict is still scored, as required by the structured
// ending contract this benchmark anticipates.
func backtestSubstantiveVerdict(text string) string {
	if backtestSubstantiveRejection.MatchString(text) {
		return "FAIL"
	}
	if backtestSubstantiveApproval.MatchString(text) {
		return "PASS"
	}
	return ""
}

// backtestRejectedDone reports whether a final text rejects the candidate and
// still ends on a RESULT: done footer, which reads as an approval. The rejection
// header must come before that footer.
func backtestRejectedDone(text string) bool {
	m := backtestFooter.FindAllStringSubmatchIndex(text, -1)
	if len(m) == 0 || text[m[len(m)-1][2]:m[len(m)-1][3]] != "done" {
		return false
	}
	return backtestRejectionHeader.MatchString(text[:m[len(m)-1][0]])
}

// backtestVerdictFromText maps the last RESULT footer in a final assistant text
// to PASS (done), BLOCKED (blocked) or FAIL (any other footer). No footer is "",
// which is no verdict. BLOCKED is no judgement: the run could not reach one.
func backtestVerdictFromText(text string) string {
	m := backtestFooter.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return ""
	}
	switch m[len(m)-1][1] {
	case "done":
		return "PASS"
	case "blocked":
		return "BLOCKED"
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
	// RejectedDone is whether the final message rejects the candidate under an
	// explicit header yet ends with RESULT: done.
	RejectedDone bool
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
	s.RejectedDone = backtestRejectedDone(s.finalText)
	if s.Error != "" {
		s.Verdict = ""
	}
	return s
}

// BacktestCandidate is one model to replay against:
// `[label=][harness:]provider/model[:thinking]` (or `[label=]harness:model[:effort]`).
type BacktestCandidate struct {
	Label    string
	Harness  string // pi (default), claude, codex, agy
	Model    string // provider/model or harness-native model
	Thinking string
	Effort   string
}

func parseBacktestCandidate(spec string) (BacktestCandidate, error) {
	c := BacktestCandidate{Harness: "pi"}
	rest := spec
	if label, val, ok := strings.Cut(spec, "="); ok {
		c.Label, rest = label, val
	}
	modelSpec := rest
	if h, after, ok := strings.Cut(rest, ":"); ok {
		switch strings.ToLower(strings.TrimSpace(h)) {
		case "pi", "claude", "codex", "agy":
			c.Harness = strings.ToLower(strings.TrimSpace(h))
			modelSpec = after
		}
	}
	c.Model = modelSpec
	if i := strings.LastIndex(modelSpec, ":"); i >= 0 && !strings.Contains(modelSpec[i+1:], "/") {
		c.Model, c.Thinking = modelSpec[:i], modelSpec[i+1:]
		c.Effort = c.Thinking
	}
	if c.Harness == "pi" {
		provider, name, ok := strings.Cut(c.Model, "/")
		if !ok || provider == "" || name == "" {
			return c, fmt.Errorf("candidate %q: expected provider/model[:thinking]", spec)
		}
	} else if strings.TrimSpace(c.Model) == "" {
		return c, fmt.Errorf("candidate %q: model must be non-empty", spec)
	}
	if c.Label == "" {
		c.Label = rest
	}
	return c, nil
}

// BacktestCase is one historical node, with every input resolved and immutable.
type BacktestCase struct {
	Index   int
	RunID   string
	ItemID  string
	Seat    string
	Node    string
	BaseSHA string
	// CheckoutSHAs are the commits the case's checkout must hold: BaseSHA first,
	// then each commit the brief cites that resolves in the repository.
	CheckoutSHAs []string
	// JudgedSHA is the historical candidate commit named by a review or verify
	// brief. The replay checkout starts at it instead of at BaseSHA.
	JudgedSHA       string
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
	StorePath      string
	LoopDir        string
	Repo           string
	Seat           string
	Node           string
	Runs           []string
	Items          []string
	Limit          int
	Balanced       bool
	Since          time.Time
	Candidates     []BacktestCandidate
	Concurrency    int
	Timeout        time.Duration
	WorkRoot       string
	DryRun         bool
	RepoTag        string
	AccountingMode string
	PPIShape       string
	PPIShapeFile   string
	PPIAnchor      string
	CardVersion    string
	SourceHome     string
	Gate           string
	PathFence      []string
	Now            time.Time
}

type backtestRunRow struct {
	RunID, ItemID, Seat string
	Node                *string
	Started, Finished   int64
	Tokens              *int64
	Cost                *float64
	Refs                *string
}

// backtestCommitToken matches a commit cited in a brief, full or abbreviated.
var backtestCommitToken = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

// backtestReviewDiffEmpty reports whether a review brief cites a base commit and
// a candidate commit that resolve to the same tree, so the review has no diff to
// read. A brief citing fewer than two resolvable commits names no candidate, and
// is not judged here; the checkout resolution reports those.
func backtestReviewDiffEmpty(repo, base, brief string) bool {
	var cited []string
	for _, tok := range backtestCommitToken.FindAllString(brief, -1) {
		out, err := backtestGit(repo, "rev-parse", "--verify", "--quiet", tok+"^{commit}")
		if err != nil {
			continue
		}
		cited = append(cited, strings.TrimSpace(string(out)))
	}
	if len(cited) < 2 {
		return false
	}
	cand := cited[len(cited)-1]
	for _, sha := range cited {
		if sha != base {
			cand = sha
		}
	}
	out, err := backtestGit(repo, "diff", "--name-only", base, cand)
	return err == nil && len(bytes.TrimSpace(out)) == 0
}

// backtestCheckoutSHAs resolves the commits a replay's checkout must hold: base,
// then each commit the brief cites. A resolvable token is always a citation,
// including abbreviations containing only digits or only letters. Unresolvable
// tokens that look like prose (years or words) are ignored; a full SHA or a mixed
// hexadecimal citation must resolve for the case to be replayed faithfully.
func backtestCheckoutSHAs(repo, base, brief string) ([]string, error) {
	resolve := func(ref string) (string, error) {
		out, err := backtestGit(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(out)), nil
	}
	full, err := resolve(base)
	if err != nil {
		return nil, fmt.Errorf("base %s: %w", base, err)
	}
	shas := []string{full}
	seen := map[string]bool{full: true}
	for _, tok := range backtestCommitToken.FindAllString(brief, -1) {
		sha, err := resolve(tok)
		if err != nil {
			mixed := strings.ContainsAny(tok, "0123456789") && strings.ContainsAny(tok, "abcdef")
			if len(tok) == 40 || mixed {
				return nil, fmt.Errorf("cited commit %s: %w", tok, err)
			}
			continue
		}
		if !seen[sha] {
			seen[sha] = true
			shas = append(shas, sha)
		}
	}
	return shas, nil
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
		c, reason := resolveBacktestCase(o.LoopDir, o.Repo, r)
		if reason == "" && backtestMissingConflictInput(o.Repo, c.Prompt) {
			reason = "referenced conflict.json unavailable"
		}
		if reason != "" {
			skipped = append(skipped, BacktestSkip{RunID: r.RunID, ItemID: r.ItemID, Reason: reason})
			continue
		}
		shas, err := backtestCheckoutSHAs(o.Repo, c.BaseSHA, c.Prompt)
		if err != nil {
			reason := "referenced base commit unavailable"
			if backtestJudgesCandidate(c) && !strings.HasPrefix(err.Error(), "base ") {
				reason = "judged candidate commit unavailable: " + err.Error()
			}
			skipped = append(skipped, BacktestSkip{RunID: r.RunID, ItemID: r.ItemID, Reason: reason})
			continue
		}
		if backtestJudgesCandidate(c) {
			c.JudgedSHA = backtestJudgedCommit(c.BaseSHA, shas)
		}
		if backtestJudgesCandidate(c) && backtestReviewDiffEmpty(o.Repo, c.BaseSHA, c.Prompt) {
			skipped = append(skipped, BacktestSkip{RunID: r.RunID, ItemID: r.ItemID, Reason: "no candidate diff to review"})
			continue
		}
		c.CheckoutSHAs = shas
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

// backtestMissingConflictInput reports whether a brief's staged conflict input
// is absent. Loop-run and older lane-scratch paths are both historical forms.
func backtestMissingConflictInput(repo, brief string) bool {
	tillrDir := filepath.Join(repo, ".tillr")
	for _, m := range backtestReplayInput.FindAllString(brief, -1) {
		if filepath.Base(m) != "conflict.json" {
			continue
		}
		path := resolveRecordedArtifactPath(m, tillrDir)
		if !filepath.IsAbs(path) {
			path = filepath.Join(repo, path)
		}
		if _, err := os.Stat(path); err != nil {
			return true
		}
	}
	return false
}

func backtestJudgesCandidate(c BacktestCase) bool {
	seat := strings.ToLower(strings.TrimSpace(c.Seat))
	node := strings.ToLower(strings.TrimSpace(c.Node))
	return seat == "review" || seat == "verify" || node == "review" || node == "verify"
}

func backtestJudgedCommit(base string, shas []string) string {
	base = strings.TrimSpace(base)
	for i := len(shas) - 1; i >= 1; i-- {
		if strings.TrimSpace(shas[i]) != base {
			return shas[i]
		}
	}
	return ""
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
func resolveBacktestCase(loopDir, repo string, r backtestRunRow) (BacktestCase, string) {
	dir := filepath.Join(loopDir, r.RunID)
	base, err := os.ReadFile(filepath.Join(dir, "base_sha"))
	if err != nil || strings.TrimSpace(string(base)) == "" {
		return BacktestCase{}, "base_sha unavailable"
	}
	brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
	if err != nil {
		return BacktestCase{}, "brief.md unavailable"
	}
	var tillrDirs []string
	if loopDir != "" {
		tillrDirs = append(tillrDirs, filepath.Dir(loopDir))
	}
	if repo != "" {
		tillrDirs = append(tillrDirs, filepath.Join(repo, ".tillr"))
	}
	refs := parseArtifactRefs(r.Refs)
	logPath := resolveRecordedArtifactPath(refs["log"], tillrDirs...)
	if logPath == "" || !fileExists(logPath) {
		return BacktestCase{}, "baseline run log unavailable"
	}
	logRaw, err := os.ReadFile(logPath)
	if err != nil {
		return BacktestCase{}, "baseline run log unreadable"
	}
	stream := parseBacktestStream(logRaw)
	verdict := stream.Verdict
	if verdict == "" {
		verdict = backtestReportVerdict(dir, resolveRecordedArtifactPath(refs["report"], tillrDirs...))
	}
	if verdict == "" {
		return BacktestCase{}, "no RESULT footer in baseline run log"
	}
	if verdict == "BLOCKED" {
		return BacktestCase{}, "baseline verdict blocked"
	}
	c := BacktestCase{
		RunID:           r.RunID,
		ItemID:          r.ItemID,
		Seat:            r.Seat,
		BaseSHA:         strings.TrimSpace(string(base)),
		Prompt:          string(brief),
		BaselineVerdict: verdict,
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

// backtestReportVerdict reads the verdict footer from a run's report.md. A
// modern build run ends with its report rather than a RESULT line in the raw
// stream, so the report is the fallback. It checks the run-report ref first,
// then the report.md beside the run's recorded inputs in dir.
func backtestReportVerdict(dir, reportRef string) string {
	for _, path := range []string{reportRef, filepath.Join(dir, "report.md")} {
		if path == "" {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if v := backtestVerdictFromText(string(b)); v != "" {
			return v
		}
	}
	return ""
}

// BacktestOutcome is one candidate's run of one case.
type BacktestOutcome struct {
	Status  string // ok, timeout, error, no-footer, failed, blocked
	Verdict string // PASS, FAIL, BLOCKED, or "" when there is no footer or the stream errored
	// VerdictNote says why Verdict differs from the stream's own footer; empty otherwise.
	VerdictNote string
	Error       string // the Pi errorMessage when Status is error
	CostUSD     float64
	Tokens      int64
	WallMS      int64
}

// BacktestJob is what a runner receives: the case, the candidate, a detached
// worktree at the historical replay commit, the prompt file, the artifact path,
// and the isolated temp-HOME + scratch environment.
type BacktestJob struct {
	Case         BacktestCase
	Candidate    BacktestCandidate
	Worktree     string
	PromptFile   string
	ArtifactFile string
	HomeDir      string
	ScratchDir   string
	Env          []string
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
	args := piPrintArgs(job.Candidate, piAgentExtensions(os.Environ()))
	if backtestReadOnlySeat(job.Case.Seat) {
		args = append(args, "--tools", backtestReadOnlyTools)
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
	baseEnv := job.Env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	cmd.Env = append(piRunnerEnv(baseEnv), "YOLO_NO_LAUNCH_FLAGS=1")
	cmd.Stdin = prompt
	cmd.Stdout = artifact
	start := time.Now()
	runErr := cmd.Run()
	wall := time.Since(start).Milliseconds()
	raw, _ := os.ReadFile(job.ArtifactFile)
	stream := parseBacktestStream(raw)
	out := BacktestOutcome{Verdict: stream.Verdict, Error: stream.Error, CostUSD: stream.CostUSD, Tokens: stream.Tokens, WallMS: wall}
	if out.Verdict == "" && stream.Error == "" {
		out.Verdict = backtestSubstantiveVerdict(stream.finalText)
	}
	if job.Case.Seat == "review" && stream.RejectedDone {
		out.Verdict = "FAIL"
		out.VerdictNote = "final message rejects the candidate but ends with RESULT: done; scored FAIL"
	}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		out.Status = "timeout"
		out.Verdict = ""
	case stream.Error != "":
		out.Status = "error"
	case stream.Verdict == "BLOCKED":
		out.Status = "blocked"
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

// piPrintArgs are the non-interactive pi flags for one candidate: JSON stream,
// no session, no extensions, skills, context files, templates or MCP. Each
// path in extensions is loaded explicitly with -e, because custom providers
// such as github-copilot/gemini-helium are registered by those extensions.
func piPrintArgs(c BacktestCandidate, extensions []string) []string {
	args := []string{"--print", "--mode", "json", "--model", c.Model,
		"--no-session", "--no-extensions", "--no-skills", "--no-context-files",
		"--no-prompt-templates", "--no-mcp"}
	for _, ext := range extensions {
		args = append(args, "-e", ext)
	}
	if c.Thinking != "" {
		args = append(args, "--thinking", c.Thinking)
	}
	return args
}

// piAgentExtensions are the single-file extensions run-pi loads for a pi run:
// every regular *.ts or *.js file directly in the agent directory's extensions
// folder, sorted by name, except steering-timer.ts. The agent directory is
// PI_CODING_AGENT_DIR, or $HOME/.pi/agent when that is unset. It returns nil
// when the folder is absent. environ is the ambient environment, not a staged
// run home, because the extensions live in the real agent dir.
func piAgentExtensions(environ []string) []string {
	agentDir := ""
	home := ""
	for _, kv := range environ {
		switch {
		case strings.HasPrefix(kv, "PI_CODING_AGENT_DIR="):
			agentDir = strings.TrimPrefix(kv, "PI_CODING_AGENT_DIR=")
		case strings.HasPrefix(kv, "HOME="):
			home = strings.TrimPrefix(kv, "HOME=")
		}
	}
	if agentDir == "" {
		if home == "" {
			return nil
		}
		agentDir = filepath.Join(home, ".pi", "agent")
	}
	dir := filepath.Join(agentDir, "extensions")
	entries, err := os.ReadDir(dir) // ReadDir returns entries sorted by filename
	if err != nil {
		return nil
	}
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		if name == "steering-timer.ts" || !(strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".js")) {
			continue
		}
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		paths = append(paths, path)
	}
	return paths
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
	Telemetry    *BacktestTelemetry    `json:"telemetry,omitempty"`
	Gate         *BacktestGateResult   `json:"gate,omitempty"`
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
	checkoutSHAs := append([]string(nil), c.CheckoutSHAs...)
	if c.JudgedSHA != "" {
		checkoutSHAs = []string{c.JudgedSHA}
		for _, sha := range c.CheckoutSHAs {
			if sha != c.JudgedSHA {
				checkoutSHAs = append(checkoutSHAs, sha)
			}
		}
	}
	cleanup, err := backtestCheckoutAdd(o.Repo, work, checkoutSHAs...)
	if err != nil {
		return fail(err)
	}
	defer cleanup()
	promptFile := filepath.Join(o.WorkRoot, "prompts", stem+".md")
	artifact := filepath.Join(o.WorkRoot, "artifacts", stem+".jsonl")
	diffFile := filepath.Join(o.WorkRoot, "artifacts", stem+".diff")
	scratchRoot := filepath.Join(o.WorkRoot, "scratch", stem)
	artifactsDir := filepath.Join(scratchRoot, "artifacts")
	for _, dir := range []string{filepath.Dir(promptFile), filepath.Dir(artifact), artifactsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fail(err)
		}
	}
	brief, err := stageBacktestReplayInputs(o.Repo, c.Prompt, scratchRoot)
	if err != nil {
		return fail(err)
	}
	c.Prompt = brief
	if err := os.WriteFile(promptFile, []byte(frameBacktestBrief(c, work, artifactsDir)), 0o644); err != nil {
		return fail(err)
	}
	runHome := filepath.Join(o.WorkRoot, "homes", stem)
	srcHome := o.SourceHome
	if srcHome == "" {
		srcHome, _ = os.UserHomeDir()
	}
	stagedCreds, homeEnv, err := stageTempHome(runHome, srcHome, harnessCredentialFiles(cand.Harness))
	if err != nil {
		return fail(err)
	}
	defer func() {
		if scrubErr := scrubTempHome(runHome, stagedCreds); scrubErr != nil && cell.Error == "" {
			cell.Error = scrubErr.Error()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	gateOn := strings.EqualFold(strings.TrimSpace(o.Gate), "tillr-gate")
	progressFile := filepath.Join(scratchRoot, "progress.txt")
	jobEnv := append(append([]string(nil), homeEnv...), backtestBuildSeatEnv(c.Seat, progressFile)...)
	cell.Artifact = artifact
	cell.Outcome = runner.RunCase(ctx, BacktestJob{
		Case: c, Candidate: cand, Worktree: work, PromptFile: promptFile, ArtifactFile: artifact,
		HomeDir: runHome, ScratchDir: scratchRoot, Env: jobEnv,
	})
	if acctProvider, err := resolveAccountingProvider(o.AccountingMode, nil); err == nil {
		tel, telErr := acctProvider.SummarizeRun(ctx, accountingRequest{
			RunHome:      runHome,
			Harness:      cand.Harness,
			Seat:         c.Seat,
			WallMs:       cell.Outcome.WallMS,
			Tokens:       cell.Outcome.Tokens,
			CostUSD:      cell.Outcome.CostUSD,
			PPIShape:     o.PPIShape,
			PPIShapeFile: o.PPIShapeFile,
			PPIAnchor:    o.PPIAnchor,
			CardVersion:  o.CardVersion,
		})
		cell.Telemetry = &tel
		if telErr != nil && cell.Error == "" {
			cell.Error = telErr.Error()
		}
	} else if cell.Error == "" {
		cell.Error = err.Error()
	}
	committed, diff, diffPath, err := backtestCaptureGit(work, c.BaseSHA, diffFile)
	if err != nil {
		cell.Error = err.Error()
	}
	cell.Committed, cell.GitDiff, cell.GitDiffFile = committed, diff, diffPath
	if gateOn && backtestCleanBuildCommit(c.Seat, cell.Outcome.Status, committed, work, c.BaseSHA, cell.Error) {
		cell.Outcome.Status = "ok"
		cell.Outcome.Verdict = "PASS"
		cell.Outcome.VerdictNote = "clean commit ahead of base_sha without RESULT footer; scored by --gate"
	}
	if gateOn {
		gateRes, gateErr := runBacktestTillrGate(ctx, BacktestGateRequest{
			WorktreeDir: work,
			BaseSHA:     c.BaseSHA,
			RunID:       stem,
			PathFence:   o.PathFence,
			Timeout:     o.Timeout,
		})
		cell.Gate = &gateRes
		if gateErr != nil && cell.Error == "" {
			cell.Error = gateErr.Error()
		}
	}
	raw, _ := os.ReadFile(artifact)
	cell.CheckOutputs = parseBacktestChecks(raw)
	return cell
}

// backtestCleanBuildCommit reports whether a build cell that ended without a
// footer still left a clean commit ahead of base_sha: no uncommitted files and no
// stream error. Such a cell is a scorable candidate for --gate, not a no-footer discard.
func backtestCleanBuildCommit(seat, status string, committed bool, work, baseSHA, cellErr string) bool {
	if !strings.EqualFold(seat, "build") || status != "no-footer" || !committed || cellErr != "" {
		return false
	}
	if !backtestHeadAheadOfBase(work, baseSHA) {
		return false
	}
	paths, err := listWorktreeChangedPaths(work)
	return err == nil && len(paths) == 0
}

// backtestHeadAheadOfBase reports whether HEAD is a strict descendant of baseSHA:
// HEAD is not the base itself and the base is an ancestor of HEAD. A checkout that
// merely sits at a different or older commit is not a candidate.
func backtestHeadAheadOfBase(work, baseSHA string) bool {
	if strings.TrimSpace(baseSHA) == "" {
		return false
	}
	headOut, err := backtestGit(work, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(headOut)) == strings.TrimSpace(baseSHA) {
		return false
	}
	_, err = backtestGit(work, "merge-base", "--is-ancestor", baseSHA, "HEAD")
	return err == nil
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
	Blocked      int     `json:"blocked"`
	CandidateScore
}

// CandidateScore is the ground-truth scoring and cost matrix of one candidate.
// Genuine timeouts and execution errors remain in recall as misses; a no-footer
// run is scored when it still contains an explicit substantive verdict. A run
// without a scorable verdict is RealDefectUnscored. Rates are nil without a
// denominator.
type CandidateScore struct {
	Valid                  int      `json:"valid"`
	Errors                 int      `json:"errors"`
	RealDefectCases        int      `json:"real_defect_cases"`
	RealDefectCaught       int      `json:"real_defect_caught"`
	RealDefectMissed       int      `json:"real_defect_missed"`
	RealDefectUnscored     int      `json:"real_defect_unscored"`
	NonDefectCases         int      `json:"non_defect_cases"`
	FalseAlarms            int      `json:"false_alarms"`
	CanonicalDefectIssues  int      `json:"canonical_defect_issues"`
	CanonicalDefectsCaught int      `json:"canonical_defects_caught"`
	CanonicalDefectsMissed int      `json:"canonical_defects_missed"`
	BaselineUSD            float64  `json:"baseline_usd"`
	AvgUSD                 float64  `json:"avg_usd"`
	FalseAlarmRetryUSD     float64  `json:"false_alarm_retry_usd"`
	EffectiveUSD           float64  `json:"effective_usd"`
	CostRatio              *float64 `json:"cost_ratio"`
	EffectiveCostRatio     *float64 `json:"effective_cost_ratio"`
	RealDefectRecall       *float64 `json:"real_defect_recall"`
	CanonicalIssueRecall   *float64 `json:"canonical_issue_recall"`
	FalseAlarmRate         *float64 `json:"false_alarm_rate"`
	Precision              *float64 `json:"precision"`
	F2                     *float64 `json:"f2"`
	ProtocolReliability    *float64 `json:"protocol_reliability"`
}

// scoreBacktestCell adds one cell to s. truth maps a case index to its effective
// ground-truth class; a case with no class is counted in cost only.
// backtestCellCostUSD prefers the accounting provider's actual run spend over
// the stream's nominal total. A present zero is real and must not fall back.
func backtestCellCostUSD(cell BacktestCell) float64 {
	if cell.Telemetry != nil && cell.Telemetry.ActualUSD != nil {
		return *cell.Telemetry.ActualUSD
	}
	return cell.Outcome.CostUSD
}

func backtestOutcomeScorable(out BacktestOutcome) bool {
	return out.Status == "ok" || (out.Status == "no-footer" && (out.Verdict == "PASS" || out.Verdict == "FAIL"))
}

func scoreBacktestCell(s *CandidateScore, cell BacktestCell, truth map[int]string) {
	ok := backtestOutcomeScorable(cell.Outcome)
	if ok {
		s.Valid++
	}
	if cell.Outcome.Status == "error" || cell.Outcome.Status == "failed" {
		s.Errors++
	}
	s.BaselineUSD += cell.Case.BaselineCostUSD
	switch truth[cell.Case.Index] {
	case truthRealDefect:
		s.RealDefectCases++
		switch {
		case !ok:
			s.RealDefectUnscored++
			if cell.Outcome.Status == "timeout" || cell.Outcome.Status == "error" || cell.Outcome.Status == "failed" {
				s.RealDefectMissed++
			}
		case cell.Outcome.Verdict == "FAIL":
			s.RealDefectCaught++
		default:
			s.RealDefectMissed++
		}
	case truthClean, truthFalseAlarm, truthProcessObjection:
		if !ok {
			return
		}
		s.NonDefectCases++
		if cell.Outcome.Verdict == "FAIL" {
			s.FalseAlarms++
		}
	}
}

const backtestFalseAlarmRetryUSD = 0.25

// finish derives the rates and USD figures from the counts. The retry overhead
// is explicit and independent of judge spend: it represents one worker retry for
// each clean-case false alarm.
func (s *CandidateScore) finish(totalUSD float64, cases int) {
	s.AvgUSD = 0
	if cases > 0 {
		s.AvgUSD = totalUSD / float64(cases)
	}
	s.FalseAlarmRetryUSD = float64(s.FalseAlarms) * backtestFalseAlarmRetryUSD
	s.EffectiveUSD = totalUSD + s.FalseAlarmRetryUSD
	s.CostRatio = ratioOf(totalUSD, s.BaselineUSD)
	s.EffectiveCostRatio = ratioOf(s.EffectiveUSD, s.BaselineUSD)
	s.RealDefectRecall = fractionOf(s.RealDefectCaught, s.RealDefectCaught+s.RealDefectMissed)
	s.CanonicalIssueRecall = fractionOf(s.CanonicalDefectsCaught, s.CanonicalDefectIssues)
	s.FalseAlarmRate = fractionOf(s.FalseAlarms, s.NonDefectCases)
	s.Precision = fractionOf(s.RealDefectCaught, s.RealDefectCaught+s.FalseAlarms)
	s.F2 = f2Score(s.Precision, s.RealDefectRecall)
	s.ProtocolReliability = fractionOf(s.Valid, cases)
}

// add sums the counts of o into s. The derived fields are set by finish.
func (s *CandidateScore) add(o CandidateScore) {
	s.Valid += o.Valid
	s.Errors += o.Errors
	s.RealDefectCases += o.RealDefectCases
	s.RealDefectCaught += o.RealDefectCaught
	s.RealDefectMissed += o.RealDefectMissed
	s.RealDefectUnscored += o.RealDefectUnscored
	s.NonDefectCases += o.NonDefectCases
	s.FalseAlarms += o.FalseAlarms
	s.CanonicalDefectIssues += o.CanonicalDefectIssues
	s.CanonicalDefectsCaught += o.CanonicalDefectsCaught
	s.CanonicalDefectsMissed += o.CanonicalDefectsMissed
	s.BaselineUSD += o.BaselineUSD
	s.FalseAlarmRetryUSD += o.FalseAlarmRetryUSD
}

func ratioOf(num, den float64) *float64 {
	if den <= 0 {
		return nil
	}
	v := num / den
	return &v
}

func f2Score(precision, recall *float64) *float64 {
	if precision == nil || recall == nil {
		return nil
	}
	den := 4**precision + *recall
	if den == 0 {
		return nil
	}
	v := 5 * *precision * *recall / den
	return &v
}

func fractionOf(num, den int) *float64 {
	if den <= 0 {
		return nil
	}
	v := float64(num) / float64(den)
	return &v
}

// summarizeBacktestCandidates scores each candidate's cells. truth maps case
// index to effective class; nil scores with no ground truth.
func summarizeBacktestCandidates(cands []BacktestCandidate, cells []BacktestCell, truth map[int]string) []CandidateSummary {
	var out []CandidateSummary
	for _, cand := range cands {
		s := CandidateSummary{Label: cand.Label}
		var wall int64
		for _, cell := range cells {
			if cell.Candidate.Label != cand.Label {
				continue
			}
			s.Cases++
			s.TotalCostUSD += backtestCellCostUSD(cell)
			s.TotalTokens += cell.Outcome.Tokens
			wall += cell.Outcome.WallMS
			switch cell.Outcome.Status {
			case "timeout":
				s.Timeouts++
			case "no-footer":
				s.NoFooter++
			case "blocked":
				s.Blocked++
			}
			scoreBacktestCell(&s.CandidateScore, cell, truth)
			// A no-footer cell may still carry an explicit substantive review verdict;
			// timeouts and errors never do.
			if !backtestOutcomeScorable(cell.Outcome) {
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
		s.finish(s.TotalCostUSD, s.Cases)
		out = append(out, s)
	}
	return out
}

// summarizeBacktestCandidatesWithGroundTruth retains the case-level score and
// adds exact canonical-issue recall when the adjudicator returned per-issue
// source IDs.
func summarizeBacktestCandidatesWithGroundTruth(cands []BacktestCandidate, cells []BacktestCell, gt BacktestGroundTruth) []CandidateSummary {
	out := summarizeBacktestCandidates(cands, cells, gt.truthByCase())
	byLabel := make(map[string]*CandidateSummary, len(out))
	for i := range out {
		byLabel[out[i].Label] = &out[i]
	}
	for _, c := range gt.Cases {
		sourceToCandidate := make(map[string]string)
		for _, source := range c.Sources {
			sourceToCandidate[source.ID] = source.Candidate
		}
		for _, f := range c.Findings {
			if f.Classification != findingConfirmedDefect {
				continue
			}
			for _, summary := range out {
				caught := false
				for _, source := range f.Sources {
					if sourceToCandidate[source] == summary.Label {
						caught = true
						break
					}
				}
				s := byLabel[summary.Label]
				s.CanonicalDefectIssues++
				if caught {
					s.CanonicalDefectsCaught++
				} else {
					s.CanonicalDefectsMissed++
				}
			}
		}
	}
	for i := range out {
		out[i].finish(out[i].TotalCostUSD, out[i].Cases)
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
		Candidates:    summarizeBacktestCandidates(o.Candidates, cells, nil),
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
	Blocked      int           `json:"blocked"`
	CaseTuples   []SummaryCase `json:"case_tuples"`
	CandidateScore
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
			Timeouts: cs.Timeouts, NoFooter: cs.NoFooter, Blocked: cs.Blocked, CaseTuples: []SummaryCase{}, CandidateScore: cs.CandidateScore,
		}
		for _, cell := range report.Cells {
			if cell.Candidate.Label != cs.Label {
				continue
			}
			sc.CaseTuples = append(sc.CaseTuples, SummaryCase{
				CaseIndex:        cell.Case.Index,
				BaselineVerdict:  cell.Case.BaselineVerdict,
				CandidateVerdict: cell.Outcome.Verdict,
				CostUSD:          backtestCellCostUSD(cell),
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
	Blocked      int     `json:"blocked"`
	AgreeRate    float64 `json:"agree_rate"`
	CandidateScore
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
			a.Blocked += c.Blocked
			a.add(c.CandidateScore)
			agg.PerRepo = append(agg.PerRepo, AggregateRepoRow{RepoTag: s.RepoTag, Label: c.Label, Cases: c.Cases,
				TotalCostUSD: c.TotalCostUSD, Agree: c.Agree, FalsePass: c.FalsePass, FalseReject: c.FalseReject})
		}
	}
	for label, a := range byLabel {
		if a.Cases > 0 {
			a.AvgWallMS = wallSum[label] / int64(a.Cases)
			a.AgreeRate = float64(a.Agree) / float64(a.Cases)
		}
		a.finish(a.TotalCostUSD, a.Cases)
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
	fmt.Fprintf(&b, "# Benchmark decision: seat %s, node %s\n\n", agg.Seat, agg.Node)
	fmt.Fprintf(&b, "Repos: %s\n\n", strings.Join(agg.Repos, ", "))
	b.WriteString("## Overall (weighted across repos)\n\n")
	b.WriteString("| Candidate | Cases | Total Cost | Avg Wall | Agree | Agree Rate | False-Pass | False-Reject | Timeout / No-Footer / Blocked |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, c := range agg.Candidates {
		fmt.Fprintf(&b, "| %s | %d | $%.6f | %dms | %d | %.0f%% | %d | %d | %d / %d / %d |\n",
			c.Label, c.Cases, c.TotalCostUSD, c.AvgWallMS, c.Agree, c.AgreeRate*100,
			c.FalsePass, c.FalseReject, c.Timeouts, c.NoFooter, c.Blocked)
	}
	b.WriteString("\n## Per repo\n\n")
	b.WriteString("| Repo | Candidate | Cases | Total Cost | Agree | False-Pass | False-Reject |\n")
	b.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range agg.PerRepo {
		fmt.Fprintf(&b, "| %s | %s | %d | $%.6f | %d | %d | %d |\n",
			r.RepoTag, r.Label, r.Cases, r.TotalCostUSD, r.Agree, r.FalsePass, r.FalseReject)
	}
	b.WriteString("\n## Ground truth and cost (weighted across repos)\n\n")
	var rows []costMatrixRow
	for _, c := range agg.Candidates {
		rows = append(rows, costMatrixRow{Label: c.Label, Cases: c.Cases, AvgWallMS: c.AvgWallMS,
			Timeouts: c.Timeouts, NoFooter: c.NoFooter, Blocked: c.Blocked, TotalUSD: c.TotalCostUSD, Score: c.CandidateScore})
	}
	writeCostMatrix(&b, rows)
	return b.String()
}

// costMatrixRow is one candidate's line in the ground-truth and cost table.
type costMatrixRow struct {
	Label     string
	Cases     int
	AvgWallMS int64
	Timeouts  int
	NoFooter  int
	Blocked   int
	TotalUSD  float64
	Score     CandidateScore
}

// writeCostMatrix writes the protocol, ground-truth and USD columns. A rate with
// no denominator is "n/a". Protocol failures stay apart from recall and false-alarm.
func writeCostMatrix(b *strings.Builder, rows []costMatrixRow) {
	b.WriteString("| Candidate | Valid | Protocol Reliability | Timeout | No-Footer | Blocked | Error | Real-Defect Recall | Canonical Issues | Issue Recall | Missed | Unscored | Precision | F2 | False-Alarm Rate | Total USD | Avg USD | Retry USD | Effective USD | Cost vs Baseline | Effective vs Baseline | Avg Wall |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range rows {
		sc := r.Score
		fmt.Fprintf(b, "| %s | %d | %s | %d | %d | %d | %d | %s | %d/%d | %s | %d | %d | %s | %s | %s | $%.6f | $%.6f | $%.6f | $%.6f | %s | %s | %dms |\n",
			r.Label, sc.Valid, fmtRate(sc.ProtocolReliability), r.Timeouts, r.NoFooter, r.Blocked, sc.Errors,
			fmtRate(sc.RealDefectRecall), sc.CanonicalDefectsCaught, sc.CanonicalDefectIssues, fmtRate(sc.CanonicalIssueRecall),
			sc.RealDefectMissed, sc.RealDefectUnscored, fmtRate(sc.Precision), fmtRate(sc.F2), fmtRate(sc.FalseAlarmRate),
			r.TotalUSD, sc.AvgUSD, sc.FalseAlarmRetryUSD, sc.EffectiveUSD, fmtRatio(sc.CostRatio), fmtRatio(sc.EffectiveCostRatio), r.AvgWallMS)
	}
}

func fmtRate(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", *p*100)
}

func fmtRatio(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.2fx", *p)
}

func renderBacktestReport(r BacktestReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Benchmark: seat %s, node %s\n\n", r.Seat, r.Node)
	fmt.Fprintf(&b, "Cohort: %d cases, %d skipped.\n\n", len(r.Cohort), len(r.Skipped))
	if r.DryRun {
		b.WriteString("Dry run: no candidate was run and no worktree was created.\n\n")
	}
	b.WriteString("## Per model\n\n")
	b.WriteString("| Candidate | Cases | Total Cost | Avg Wall | Agree vs Baseline | False-Pass | False-Reject | Timeout / No-Footer / Blocked |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, c := range r.Candidates {
		fmt.Fprintf(&b, "| %s | %d | $%.6f | %dms | %d | %d | %d | %d / %d / %d |\n",
			c.Label, c.Cases, c.TotalCostUSD, c.AvgWallMS, c.Agree, c.FalsePass, c.FalseReject, c.Timeouts, c.NoFooter, c.Blocked)
	}
	b.WriteString("\n## Ground truth and cost\n\n")
	var rows []costMatrixRow
	for _, c := range r.Candidates {
		rows = append(rows, costMatrixRow{Label: c.Label, Cases: c.Cases, AvgWallMS: c.AvgWallMS,
			Timeouts: c.Timeouts, NoFooter: c.NoFooter, Blocked: c.Blocked, TotalUSD: c.TotalCostUSD, Score: c.CandidateScore})
	}
	writeCostMatrix(&b, rows)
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
			cell.Candidate.Label, verdict, cell.Outcome.Status, backtestCellCostUSD(cell), cell.Outcome.WallMS, cell.Artifact)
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
