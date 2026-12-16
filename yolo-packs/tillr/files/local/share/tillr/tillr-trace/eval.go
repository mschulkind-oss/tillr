package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"
)

// The evaluation harness (pc7). It is operator-invoked, never a gate check:
// eval-mine reads the store read-only and emits a task corpus; eval-run replays
// the corpus in isolated git worktrees and writes a provenance manifest; eval-diff
// compares two manifests. Every artifact is a file the operator names, so nothing
// lands in the store or in tracked repo files unless the operator puts it there.

var evalSeats = []string{"build", "classify", "review", "triage"}

// EvalMetrics are the numbers a before/after comparison is made on.
type EvalMetrics struct {
	Turns       *int64   `json:"turns,omitempty"`
	SearchCalls *int64   `json:"search_calls,omitempty"`
	BashCalls   *int64   `json:"bash_calls,omitempty"`
	WallMS      *int64   `json:"wall_ms,omitempty"`
	Tokens      *int64   `json:"tokens,omitempty"`
	CostUSD     *float64 `json:"cost_usd,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
}

type EvalEvidence struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
}

type EvalAnswer struct {
	RequiredAcceptance string         `json:"required_acceptance,omitempty"`
	Result             string         `json:"result,omitempty"`
	Destination        string         `json:"destination,omitempty"`
	Verdict            string         `json:"verdict,omitempty"`
	ObjectionIDs       []string       `json:"objection_ids,omitempty"`
	Disposition        string         `json:"disposition,omitempty"`
	Answer             string         `json:"answer,omitempty"`
	NoDecision         bool           `json:"no_decision,omitempty"`
	Evidence           []EvalEvidence `json:"evidence,omitempty"`
}

type EvalToolCall struct {
	Status   string `json:"status,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Path     string `json:"path,omitempty"`
	Revision string `json:"revision,omitempty"`
	Range    string `json:"range,omitempty"`
}

type EvalAttempt struct {
	Status   string         `json:"status,omitempty"`
	Tokens   *int64         `json:"tokens,omitempty"`
	Answer   *EvalAnswer    `json:"answer,omitempty"`
	Evidence []EvalEvidence `json:"evidence,omitempty"`
	ToolLog  []EvalToolCall `json:"tool_log"`
}

// EvalCriterion is one pinned acceptance criterion of the mined item.
type EvalCriterion struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
}

// EvalLanded is the landed outcome of the mined run, read from landings.
type EvalLanded struct {
	Result      string `json:"result"`
	TrunkBefore string `json:"trunk_before"`
	TrunkAfter  string `json:"trunk_after"`
	LandedTree  string `json:"landed_tree"`
}

// EvalTask is one replayable unit of past work.
type EvalTask struct {
	TaskID   string          `json:"task_id"`
	RunID    string          `json:"run_id"`
	ItemID   string          `json:"item_id"`
	Seat     string          `json:"seat"`
	BaseSHA  string          `json:"base_sha"`
	Prompt   string          `json:"prompt"`
	Baseline EvalMetrics     `json:"baseline"`
	Criteria []EvalCriterion `json:"criteria,omitempty"`
	Landed   *EvalLanded     `json:"landed,omitempty"`
}

// EvalCorpus is the eval-mine output. CorpusSHA hashes the tasks so two
// manifests can say whether they replayed the same corpus.
type EvalCorpus struct {
	Version             int        `json:"version"`
	CorpusSHA           string     `json:"corpus_sha"`
	Tasks               []EvalTask `json:"tasks"`
	ExcludedFailures    int        `json:"excluded_failures,omitempty"`
	DiscardedDuplicates []string   `json:"discarded_duplicate_items,omitempty"`
	MissingSeats        []string   `json:"missing_seats_after_selection,omitempty"`
	MissingMetrics      []string   `json:"missing_metrics,omitempty"`
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func hashFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "missing"
	}
	return sha256Hex(b)
}

func intp(v int64) *int64 { return &v }

// mineEval selects completed runs of the named seats from a read-only store.
func mineEval(storePath, loopDir string, seats []string, limit int) (*EvalCorpus, error) {
	st := openStore(storePath)
	defer st.Close()
	if st.State != "ok" {
		return nil, fmt.Errorf("store %s %s: %s", st.Path, st.State, st.Detail)
	}
	want := map[string]bool{}
	for _, s := range seats {
		want[s] = true
	}
	rows, err := st.DB.Query(`SELECT run_id, item_id, seat, state, exit_code, started_at, finished_at,
		usage_tokens, usage_cost_usd, parent_search_bash_calls FROM runs
		WHERE item_id IS NOT NULL AND seat IS NOT NULL AND exit_code IS NOT NULL AND finished_at > 0 ORDER BY run_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query runs in %s: %w", storePath, err)
	}
	defer rows.Close()
	corpus := &EvalCorpus{Version: 1, Tasks: []EvalTask{}}
	for rows.Next() {
		var runID, itemID, seat, state string
		var exit, started, finished int64
		var tokens *int64
		var cost *float64
		var sb *int64
		if err := rows.Scan(&runID, &itemID, &seat, &state, &exit, &started, &finished, &tokens, &cost, &sb); err != nil {
			return nil, fmt.Errorf("scan runs in %s: %w", storePath, err)
		}
		if !want[seat] {
			continue
		}
		if exit != 0 {
			corpus.ExcludedFailures++
			continue
		}
		dir := filepath.Join(loopDir, runID)
		base, err := os.ReadFile(filepath.Join(dir, "base_sha"))
		if err != nil || strings.TrimSpace(string(base)) == "" {
			continue // not replayable without its original base
		}
		brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
		if err != nil {
			continue
		}
		m := EvalMetrics{Tokens: tokens, CostUSD: cost, SearchCalls: sb, Outcome: state}
		if finished >= started {
			m.WallMS = intp((finished - started) * wallUnit(started))
		}
		task := EvalTask{
			TaskID: runID, RunID: runID, ItemID: itemID, Seat: seat,
			BaseSHA: strings.TrimSpace(string(base)), Prompt: string(brief), Baseline: m,
		}
		found := false
		for _, existing := range corpus.Tasks {
			if existing.ItemID == itemID {
				found = true
				corpus.DiscardedDuplicates = append(corpus.DiscardedDuplicates, itemID)
				break
			}
		}
		if found {
			continue
		}
		corpus.Tasks = append(corpus.Tasks, task)
		if tokens == nil || cost == nil || sb == nil {
			corpus.MissingMetrics = append(corpus.MissingMetrics, itemID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate runs in %s: %w", storePath, err)
	}
	if limit > 0 && len(corpus.Tasks) > limit {
		corpus.Tasks = corpus.Tasks[:limit]
	}
	for i := range corpus.Tasks {
		if err := attachEvalAnchors(st, &corpus.Tasks[i]); err != nil {
			return nil, fmt.Errorf("read item anchors in %s: %w", storePath, err)
		}
	}
	selected := map[string]bool{}
	for _, task := range corpus.Tasks {
		selected[task.Seat] = true
	}
	for _, seat := range seats {
		if !selected[seat] {
			corpus.MissingSeats = append(corpus.MissingSeats, seat)
		}
	}
	b, _ := json.Marshal(corpus.Tasks)
	corpus.CorpusSHA = sha256Hex(b)
	return corpus, nil
}

// attachEvalAnchors adds the item's criteria and landed outcome when the store
// has those tables. It only reads; stores without them keep the run-only task.
func attachEvalAnchors(st *Store, t *EvalTask) error {
	if st.Tables["item_criteria"] {
		rows, err := st.DB.Query(`SELECT criterion_id, text FROM item_criteria WHERE item_id = ? ORDER BY criterion_id ASC`, t.ItemID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var c EvalCriterion
			if err := rows.Scan(&c.CriterionID, &c.Text); err != nil {
				rows.Close()
				return err
			}
			t.Criteria = append(t.Criteria, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	if !st.Tables["landings"] {
		return nil
	}
	const cols = `SELECT result, trunk_before, trunk_after, landed_tree FROM landings `
	var l EvalLanded
	err := st.DB.QueryRow(cols+`WHERE item_id = ? AND run_id = ? ORDER BY event_seq DESC, landing_id DESC LIMIT 1`, t.ItemID, t.RunID).
		Scan(&l.Result, &l.TrunkBefore, &l.TrunkAfter, &l.LandedTree)
	if err == sql.ErrNoRows {
		err = st.DB.QueryRow(cols+`WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC, landing_id DESC LIMIT 1`, t.ItemID).
			Scan(&l.Result, &l.TrunkBefore, &l.TrunkAfter, &l.LandedTree)
		if err == sql.ErrNoRows {
			return nil
		}
	}
	if err != nil {
		return err
	}
	t.Landed = &l
	return nil
}

// wallUnit converts the store's timestamp unit to milliseconds: epoch values
// above 1e11 are already milliseconds, smaller ones are seconds.
func wallUnit(started int64) int64 {
	if started > 100_000_000_000 {
		return 1
	}
	return 1000
}

// EvalProvenance is everything needed to tell a real improvement from drift.
type EvalProvenance struct {
	CommitSHA      string            `json:"commit_sha"`
	BinarySHA256   string            `json:"binary_sha256"`
	ModelProvider  string            `json:"model_provider"`
	ModelID        string            `json:"model_id"`
	Effort         string            `json:"effort"`
	PolicySHA256   string            `json:"backend_policy_sha256"`
	BriefingHashes map[string]string `json:"briefing_sha256"`
	SkillHashes    map[string]string `json:"skill_sha256"`
	ContextDAGSHA  string            `json:"context_dag_snapshot_sha"`
	CompactionMode string            `json:"compaction_mode,omitempty"`
	CorpusSHA      string            `json:"corpus_sha"`
	KeySHA256      string            `json:"answer_key_sha256,omitempty"`
	Environment    map[string]string `json:"environment"`
}

// EvalTaskResult is one replayed task's measurements.
type EvalTaskResult struct {
	TaskID          string         `json:"task_id"`
	ItemID          string         `json:"item_id,omitempty"`
	Seat            string         `json:"seat"`
	BaseSHA         string         `json:"base_sha,omitempty"`
	Metrics         EvalMetrics    `json:"metrics"`
	ExecutionStatus string         `json:"execution_status,omitempty"`
	Answer          *EvalAnswer    `json:"answer,omitempty"`
	Evidence        []EvalEvidence `json:"evidence,omitempty"`
	Attempts        []EvalAttempt  `json:"attempts,omitempty"`
}

// EvalManifest is the eval-run output and the eval-diff input.
type EvalManifest struct {
	Version    int              `json:"version"`
	Config     string           `json:"config"`
	StartedAt  string           `json:"started_at"`
	Provenance EvalProvenance   `json:"provenance"`
	Tasks      []EvalTaskResult `json:"tasks"`
}

type evalRunOpts struct {
	Repo, Config, OutDir, AgentCmd, Binary, PolicyFile string
	Provider, Model, Effort, ContextDAG, CacheState    string
	KeyDigest, CompactionMode, BriefTemplate           string
	Briefings, SkillDirs                               []string
	Timeout                                            time.Duration
}

func evalGitEnv() ([]string, string, func(), error) {
	root, err := os.MkdirTemp("", "tillr-trace-git-")
	if err != nil {
		return nil, "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(root) }
	template := filepath.Join(root, "template")
	hooks := filepath.Join(root, "hooks")
	for _, dir := range []string{template, hooks} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			cleanup()
			return nil, "", nil, err
		}
	}
	env := make([]string, 0, len(os.Environ())+7)
	for _, setting := range os.Environ() {
		name, _, _ := strings.Cut(setting, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			env = append(env, setting)
		}
	}
	env = append(env,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TEMPLATE_DIR="+template,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	)
	return env, hooks, cleanup, nil
}

func gitOut(repo string, args ...string) (string, error) {
	return gitOutWithConfig(repo, nil, args...)
}

func gitOutWithConfig(repo string, configs []string, args ...string) (string, error) {
	env, hooks, cleanup, err := evalGitEnv()
	if err != nil {
		return "", err
	}
	defer cleanup()
	cmdArgs := []string{"-C", repo, "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + hooks}
	for _, config := range configs {
		cmdArgs = append(cmdArgs, "-c", config)
	}
	cmdArgs = append(cmdArgs, args...)
	cmd := exec.Command("git", cmdArgs...)
	cmd.Env = env
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// resolveCompactionMode returns the explicit compaction mode, or the default:
// "disabled" when the Context DAG is off, "unspecified" otherwise.
func resolveCompactionMode(explicit, contextDAG string) string {
	if explicit != "" {
		return explicit
	}
	if contextDAG == "" || contextDAG == "disabled" {
		return "disabled"
	}
	return "unspecified"
}

// cgroupLimit reads a cgroup v2 limit file (cpu.max or memory.max). A first
// field of "max" means unlimited; otherwise the trimmed content is kept. An
// unreadable, empty or non-Linux input degrades to "unknown".
func cgroupLimit(path string) string {
	if runtime.GOOS != "linux" {
		return "unknown"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "unknown"
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "unknown"
	}
	if strings.Fields(v)[0] == "max" {
		return "unlimited"
	}
	return v
}

func collectProvenance(o evalRunOpts, corpus *EvalCorpus) (EvalProvenance, error) {
	head, err := gitOut(o.Repo, "rev-parse", "HEAD")
	if err != nil {
		return EvalProvenance{}, fmt.Errorf("git rev-parse HEAD in %s: %w", o.Repo, err)
	}
	bin := o.Binary
	if bin == "" {
		bin, _ = os.Executable()
	}
	dag := o.ContextDAG
	if dag == "" {
		dag = "disabled"
	}
	p := EvalProvenance{
		CommitSHA: head, BinarySHA256: hashFile(bin),
		ModelProvider: o.Provider, ModelID: o.Model, Effort: o.Effort,
		PolicySHA256: "none", ContextDAGSHA: dag, CorpusSHA: corpus.CorpusSHA, KeySHA256: o.KeyDigest,
		CompactionMode: resolveCompactionMode(o.CompactionMode, o.ContextDAG),
		BriefingHashes: map[string]string{}, SkillHashes: map[string]string{},
		Environment: map[string]string{
			"go_version": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
			"cpus": fmt.Sprint(runtime.NumCPU()), "cache_state": o.CacheState,
			"image":        os.Getenv("YOLO_IMAGE"),
			"cpu_limit":    cgroupLimit("/sys/fs/cgroup/cpu.max"),
			"memory_limit": cgroupLimit("/sys/fs/cgroup/memory.max"),
		},
	}
	if o.PolicyFile != "" {
		p.PolicySHA256 = hashFile(o.PolicyFile)
	}
	for _, f := range append([]string{filepath.Join(o.Repo, "AGENTS.md")}, o.Briefings...) {
		p.BriefingHashes[f] = hashFile(f)
	}
	if o.BriefTemplate != "" {
		p.BriefingHashes[o.BriefTemplate] = hashFile(o.BriefTemplate)
	} else if tmpl := filepath.Join(o.Repo, "config", "tillr", "brief-template.md"); fileExists(tmpl) {
		p.BriefingHashes[tmpl] = hashFile(tmpl)
	}
	for _, d := range o.SkillDirs {
		_ = filepath.Walk(d, func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && info.Name() == "SKILL.md" {
				p.SkillHashes[path] = hashFile(path)
			}
			return nil
		})
	}
	return p, nil
}

// replayTask runs the agent command in a detached worktree at the task's base.
func replayTask(o evalRunOpts, t EvalTask) EvalTaskResult {
	res := EvalTaskResult{TaskID: t.TaskID, ItemID: t.ItemID, Seat: t.Seat, BaseSHA: t.BaseSHA}
	work := filepath.Join(o.OutDir, "worktrees", t.TaskID)
	if err := os.MkdirAll(filepath.Dir(work), 0o755); err != nil {
		res.Metrics.Outcome = "error: " + err.Error()
		return res
	}
	gitEnv, hooks, cleanupGitEnv, err := evalGitEnv()
	if err != nil {
		res.Metrics.Outcome = "error: git environment: " + err.Error()
		return res
	}
	defer cleanupGitEnv()
	gitArgs := []string{"-C", o.Repo, "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + hooks}
	worktreeCmd := exec.Command("git", append(gitArgs, "worktree", "add", "--detach", work, t.BaseSHA)...)
	worktreeCmd.Env = gitEnv
	if out, err := worktreeCmd.CombinedOutput(); err != nil {
		res.Metrics.Outcome = "error: worktree: " + strings.TrimSpace(string(out))
		return res
	}
	defer func() {
		removeCmd := exec.Command("git", append(gitArgs, "worktree", "remove", "--force", work)...)
		removeCmd.Env = gitEnv
		_ = removeCmd.Run()
	}()
	promptFile := filepath.Join(o.OutDir, "prompts", t.TaskID+".md")
	metricsFile := filepath.Join(o.OutDir, "metrics", t.TaskID+".json")
	for _, f := range []string{promptFile, metricsFile} {
		_ = os.MkdirAll(filepath.Dir(f), 0o755)
	}
	if err := os.WriteFile(promptFile, []byte(t.Prompt), 0o644); err != nil {
		res.Metrics.Outcome = "error: " + err.Error()
		return res
	}
	ctx := context.Background()
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", o.AgentCmd)
	cmd.Dir = work
	cmd.Env = gitEnv
	cmd.Env = append(cmd.Env,
		"EVAL_TASK_ID="+t.TaskID, "EVAL_SEAT="+t.Seat, "EVAL_CONFIG="+o.Config,
		"EVAL_PROMPT_FILE="+promptFile, "EVAL_WORKTREE="+work, "EVAL_METRICS_FILE="+metricsFile,
		"EVAL_MODEL="+o.Model, "EVAL_PROVIDER="+o.Provider, "EVAL_EFFORT="+o.Effort,
		"EVAL_CONTEXT_DAG="+o.ContextDAG, "EVAL_COMPACTION_MODE="+resolveCompactionMode(o.CompactionMode, o.ContextDAG))
	start := time.Now()
	err = cmd.Run()
	wall := time.Since(start).Milliseconds()
	var extra struct {
		Answer   *EvalAnswer    `json:"answer,omitempty"`
		Evidence []EvalEvidence `json:"evidence,omitempty"`
		Attempts []EvalAttempt  `json:"attempts,omitempty"`
		ToolLog  []EvalToolCall `json:"tool_log"`
	}
	if raw, rerr := os.ReadFile(metricsFile); rerr == nil {
		_ = json.Unmarshal(raw, &res.Metrics)
		if merr := json.Unmarshal(raw, &extra); merr == nil {
			res.Answer = extra.Answer
			res.Evidence = extra.Evidence
			res.Attempts = extra.Attempts
		}
	}
	if res.ExecutionStatus == "" {
		if err != nil || ctx.Err() != nil {
			res.ExecutionStatus = "failed"
		} else {
			res.ExecutionStatus = "success"
		}
	}
	if len(res.Attempts) == 0 && res.Answer != nil {
		res.Attempts = []EvalAttempt{{Status: res.ExecutionStatus, Tokens: res.Metrics.Tokens, Answer: res.Answer, Evidence: res.Evidence, ToolLog: extra.ToolLog}}
	}
	res.Metrics.WallMS = &wall
	if res.Metrics.Outcome == "" {
		switch {
		case ctx.Err() != nil:
			res.Metrics.Outcome = "timeout"
		case err != nil:
			res.Metrics.Outcome = "failed"
		default:
			res.Metrics.Outcome = "completed"
		}
	}
	return res
}

func runEval(corpus *EvalCorpus, o evalRunOpts) (*EvalManifest, error) {
	// The agent runs with its own working directory and git resolves worktree
	// paths against --repo, so every path handed to them must be absolute.
	for _, p := range []*string{&o.OutDir, &o.Repo, &o.PolicyFile} {
		if *p != "" {
			abs, err := filepath.Abs(*p)
			if err != nil {
				return nil, err
			}
			*p = abs
		}
	}
	prov, err := collectProvenance(o, corpus)
	if err != nil {
		return nil, err
	}
	m := &EvalManifest{Version: 1, Config: o.Config, StartedAt: time.Now().UTC().Format(time.RFC3339), Provenance: prov, Tasks: []EvalTaskResult{}}
	for _, t := range corpus.Tasks {
		m.Tasks = append(m.Tasks, replayTask(o, t))
	}
	return m, nil
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// EvalDelta is b minus a for one numeric metric; nil when either side lacks it.
type EvalDelta struct {
	A, B  *float64
	Delta *float64
}

func delta(a, b *float64) EvalDelta {
	d := EvalDelta{A: a, B: b}
	if a != nil && b != nil {
		v := *b - *a
		d.Delta = &v
	}
	return d
}

func i2f(p *int64) *float64 {
	if p == nil {
		return nil
	}
	v := float64(*p)
	return &v
}

type evalMetricRow struct {
	Name string
	EvalDelta
}

func metricRows(a, b EvalMetrics) []evalMetricRow {
	return []evalMetricRow{
		{"turns", delta(i2f(a.Turns), i2f(b.Turns))},
		{"search_calls", delta(i2f(a.SearchCalls), i2f(b.SearchCalls))},
		{"bash_calls", delta(i2f(a.BashCalls), i2f(b.BashCalls))},
		{"wall_ms", delta(i2f(a.WallMS), i2f(b.WallMS))},
		{"tokens", delta(i2f(a.Tokens), i2f(b.Tokens))},
		{"cost_usd", delta(a.CostUSD, b.CostUSD)},
	}
}

func fmtNum(p *float64) string {
	if p == nil {
		return "-"
	}
	if *p == math.Trunc(*p) {
		return fmt.Sprintf("%d", int64(*p))
	}
	return fmt.Sprintf("%.4f", *p)
}

func fmtDelta(d EvalDelta) string {
	if d.Delta == nil {
		return "-"
	}
	s := fmtNum(d.Delta)
	if *d.Delta > 0 {
		s = "+" + s
	}
	return s
}

func provenanceFields(p EvalProvenance) map[string]string {
	out := map[string]string{
		"commit_sha": p.CommitSHA, "binary_sha256": p.BinarySHA256,
		"model_provider": p.ModelProvider, "model_id": p.ModelID, "effort": p.Effort,
		"backend_policy_sha256": p.PolicySHA256, "context_dag_snapshot_sha": p.ContextDAGSHA,
		"corpus_sha": p.CorpusSHA, "compaction_mode": p.CompactionMode,
	}
	for k, v := range p.BriefingHashes {
		out["briefing:"+k] = v
	}
	for k, v := range p.SkillHashes {
		out["skill:"+k] = v
	}
	for k, v := range p.Environment {
		out["env:"+k] = v
	}
	return out
}

// renderEvalDiff prints per-task and aggregate deltas (b minus a) and every
// provenance field that differs.
func renderEvalDiff(a, b *EvalManifest, w io.Writer) {
	fmt.Fprintf(w, "eval-diff: %s -> %s (deltas are b minus a)\n\nPROVENANCE DIFFERENCES\n", a.Config, b.Config)
	pa, pb := provenanceFields(a.Provenance), provenanceFields(b.Provenance)
	keys := map[string]bool{}
	for k := range pa {
		keys[k] = true
	}
	for k := range pb {
		keys[k] = true
	}
	var names []string
	for k := range keys {
		if pa[k] != pb[k] {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		fmt.Fprintln(w, "  none")
	}
	for _, k := range names {
		fmt.Fprintf(w, "  %s: %q -> %q\n", k, pa[k], pb[k])
	}
	bt := map[string]EvalTaskResult{}
	for _, t := range b.Tasks {
		bt[t.TaskID] = t
	}
	sum := map[string]float64{}
	n := map[string]int{}
	fmt.Fprintln(w, "\nPER TASK")
	matched := 0
	for _, ta := range a.Tasks {
		tb, ok := bt[ta.TaskID]
		if !ok {
			fmt.Fprintf(w, "  %s (%s): only in a\n", ta.TaskID, ta.Seat)
			continue
		}
		matched++
		fmt.Fprintf(w, "  %s (%s): outcome %s -> %s\n", ta.TaskID, ta.Seat, ta.Metrics.Outcome, tb.Metrics.Outcome)
		for _, r := range metricRows(ta.Metrics, tb.Metrics) {
			fmt.Fprintf(w, "    %-13s %s -> %s (%s)\n", r.Name, fmtNum(r.A), fmtNum(r.B), fmtDelta(r.EvalDelta))
			if r.Delta != nil {
				sum[r.Name] += *r.Delta
				n[r.Name]++
			}
		}
		delete(bt, ta.TaskID)
	}
	var rest []string
	for id := range bt {
		rest = append(rest, id)
	}
	sort.Strings(rest)
	for _, id := range rest {
		fmt.Fprintf(w, "  %s (%s): only in b\n", id, bt[id].Seat)
	}
	fmt.Fprintf(w, "\nAGGREGATE (%d shared tasks)\n", matched)
	for _, name := range []string{"turns", "search_calls", "bash_calls", "wall_ms", "tokens", "cost_usd"} {
		if n[name] == 0 {
			fmt.Fprintf(w, "  %-13s -\n", name)
			continue
		}
		total := sum[name]
		fmt.Fprintf(w, "  %-13s total %s, mean %s over %d tasks\n", name, fmtDelta(EvalDelta{Delta: &total}), fmtNum(ptrF(total/float64(n[name]))), n[name])
	}
	okA, okB := 0, 0
	for _, t := range a.Tasks {
		if t.Metrics.Outcome == "completed" || t.Metrics.Outcome == "landed" {
			okA++
		}
	}
	for _, t := range b.Tasks {
		if t.Metrics.Outcome == "completed" || t.Metrics.Outcome == "landed" {
			okB++
		}
	}
	fmt.Fprintf(w, "  outcome       successful %d/%d -> %d/%d\n", okA, len(a.Tasks), okB, len(b.Tasks))
}

func ptrF(v float64) *float64 { return &v }

// EvalAnswerKey is the pinned, local answer key used only by eval-diff.
type EvalAnswerKey struct {
	Tasks map[string]EvalAnswerKeyEntry `json:"tasks"`
}

type EvalAnswerKeyEntry struct {
	Answer   EvalAnswer     `json:"answer"`
	Evidence []EvalEvidence `json:"evidence"`
}

func readAnswerKey(path string) (*EvalAnswerKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Tasks json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(b, &envelope); err != nil {
		return nil, err
	}
	key := &EvalAnswerKey{Tasks: map[string]EvalAnswerKeyEntry{}}
	type rawEntry struct {
		TaskID         string         `json:"task_id"`
		Answer         EvalAnswer     `json:"answer"`
		ExpectedAnswer EvalAnswer     `json:"expected_answer"`
		Evidence       []EvalEvidence `json:"evidence"`
	}
	add := func(id string, raw rawEntry) error {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("answer key contains empty task id")
		}
		if _, exists := key.Tasks[id]; exists {
			return fmt.Errorf("answer key contains duplicate task %s", id)
		}
		answer := raw.Answer
		if reflect.DeepEqual(answer, EvalAnswer{}) {
			answer = raw.ExpectedAnswer
		}
		if reflect.DeepEqual(answer, EvalAnswer{}) {
			return fmt.Errorf("answer key task %s has empty answer", id)
		}
		key.Tasks[id] = EvalAnswerKeyEntry{Answer: answer, Evidence: raw.Evidence}
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Tasks, &object); err == nil {
		for id, b := range object {
			var entry rawEntry
			if err := json.Unmarshal(b, &entry); err != nil {
				return nil, fmt.Errorf("decode answer key task %s: %w", id, err)
			}
			if err := add(id, entry); err != nil {
				return nil, err
			}
		}
	} else {
		var array []rawEntry
		if err := json.Unmarshal(envelope.Tasks, &array); err != nil {
			return nil, fmt.Errorf("answer key tasks must be an object or array: %w", err)
		}
		for _, entry := range array {
			if err := add(entry.TaskID, entry); err != nil {
				return nil, err
			}
		}
	}
	if len(key.Tasks) == 0 {
		return nil, fmt.Errorf("answer key is empty")
	}
	return key, nil
}

func evidenceEqual(a, b []EvalEvidence) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]EvalEvidence{}, a...)
	bb := append([]EvalEvidence{}, b...)
	cmp := func(x EvalEvidence) string { return x.ID + "\x00" + x.Revision }
	sort.Slice(aa, func(i, j int) bool { return cmp(aa[i]) < cmp(aa[j]) })
	sort.Slice(bb, func(i, j int) bool { return cmp(bb[i]) < cmp(bb[j]) })
	return reflect.DeepEqual(aa, bb)
}

func answerEqual(a, b EvalAnswer) (bool, string) {
	if !reflect.DeepEqual(normalizeObjections(a.ObjectionIDs), normalizeObjections(b.ObjectionIDs)) {
		want, got := normalizeObjections(b.ObjectionIDs), normalizeObjections(a.ObjectionIDs)
		if len(got) < len(want) {
			for _, id := range want {
				found := false
				for _, gid := range got {
					if id == gid {
						found = true
					}
				}
				if !found {
					return false, "omitted objection " + id
				}
			}
		}
		return false, "wrong objection set"
	}
	aa, bb := a, b
	aa.ObjectionIDs, bb.ObjectionIDs = nil, nil
	aa.Evidence, bb.Evidence = nil, nil
	if reflect.DeepEqual(aa, bb) {
		return true, ""
	}
	return false, "wrong result"
}

func normalizeObjections(ids []string) []string {
	out := append([]string{}, ids...)
	sort.Strings(out)
	return out
}

func taskMap(tasks []EvalTaskResult) (map[string]EvalTaskResult, error) {
	m := map[string]EvalTaskResult{}
	for _, t := range tasks {
		if _, exists := m[t.TaskID]; exists {
			return nil, fmt.Errorf("multiple results for task %s", t.TaskID)
		}
		m[t.TaskID] = t
	}
	return m, nil
}

func answerKeyEvidence(entry EvalAnswerKeyEntry) []EvalEvidence {
	if len(entry.Evidence) != 0 {
		return entry.Evidence
	}
	return entry.Answer.Evidence
}

func scoreTask(t EvalTaskResult, entry EvalAnswerKeyEntry) (bool, string) {
	if t.ExecutionStatus != "success" {
		return false, "failed execution"
	}
	if len(t.Attempts) == 0 {
		return false, "missing answer"
	}
	last := t.Attempts[len(t.Attempts)-1]
	if last.Status != "success" {
		return false, "failed last attempt"
	}
	if last.Answer == nil {
		return false, "missing answer"
	}
	ok, reason := answerEqual(*last.Answer, entry.Answer)
	if !ok {
		return false, reason
	}
	if !evidenceEqual(last.Evidence, answerKeyEvidence(entry)) {
		return false, "stale citation"
	}
	return true, ""
}

func completeControl(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "none", "missing":
		return false
	default:
		return true
	}
}

func validateEvalManifest(side string, m *EvalManifest, digest string) error {
	p := m.Provenance
	for name, value := range map[string]string{
		"corpus_sha":            p.CorpusSHA,
		"model_provider":        p.ModelProvider,
		"model_id":              p.ModelID,
		"effort":                p.Effort,
		"backend_policy_sha256": p.PolicySHA256,
		"answer_key_sha256":     p.KeySHA256,
	} {
		if !completeControl(value) {
			return fmt.Errorf("incomparable pair: %s manifest lacks %s", side, name)
		}
	}
	if p.KeySHA256 != digest {
		return fmt.Errorf("incomparable pair: %s manifest key digest does not match answer key", side)
	}
	for _, task := range m.Tasks {
		for name, value := range map[string]string{
			"task_id":  task.TaskID,
			"item_id":  task.ItemID,
			"base_sha": task.BaseSHA,
			"seat":     task.Seat,
		} {
			if !completeControl(value) {
				return fmt.Errorf("incomparable pair: %s task lacks %s", side, name)
			}
		}
	}
	return nil
}

func evalAccounting(m *EvalManifest, key *EvalAnswerKey) (totalTokens int64, tokenComplete bool, correct int, toolCalls int, repeatedReads int, toolComplete bool) {
	tokenComplete = len(m.Tasks) > 0
	toolComplete = len(m.Tasks) > 0
	for _, t := range m.Tasks {
		entry, keyed := key.Tasks[t.TaskID]
		if keyed {
			ok, _ := scoreTask(t, entry)
			if ok {
				correct++
			}
		}
		if len(t.Attempts) == 0 {
			tokenComplete = false
			toolComplete = false
			continue
		}
		seenReads := map[string]bool{}
		for _, attempt := range t.Attempts {
			if attempt.Tokens == nil {
				tokenComplete = false
			} else {
				totalTokens += *attempt.Tokens
			}
			if attempt.ToolLog == nil {
				toolComplete = false
				continue
			}
			toolCalls += len(attempt.ToolLog)
			for _, call := range attempt.ToolLog {
				if !strings.EqualFold(call.Kind, "read") {
					continue
				}
				if strings.TrimSpace(call.Status) == "" || strings.TrimSpace(call.Path) == "" || strings.TrimSpace(call.Revision) == "" {
					toolComplete = false
					continue
				}
				if !strings.EqualFold(call.Status, "success") && !strings.EqualFold(call.Status, "ok") {
					continue
				}
				readKey := call.Path + "\x00" + call.Revision + "\x00" + call.Range
				if seenReads[readKey] {
					repeatedReads++
				} else {
					seenReads[readKey] = true
				}
			}
		}
	}
	return
}

func compareEvalDiff(a, b *EvalManifest, keyPath string, w io.Writer) error {
	renderEvalDiff(a, b, w)
	if keyPath == "" {
		return nil
	}
	key, err := readAnswerKey(keyPath)
	if err != nil {
		return fmt.Errorf("incomparable pair: cannot read answer key: %w", err)
	}
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("incomparable pair: cannot read answer key: %w", err)
	}
	digest := sha256Hex(keyBytes)
	if err := validateEvalManifest("a", a, digest); err != nil {
		return err
	}
	if err := validateEvalManifest("b", b, digest); err != nil {
		return err
	}
	if a.Provenance.CorpusSHA != b.Provenance.CorpusSHA {
		return fmt.Errorf("incomparable pair: corpus_sha differs")
	}
	for name, values := range map[string][2]string{
		"provider":    {a.Provenance.ModelProvider, b.Provenance.ModelProvider},
		"model":       {a.Provenance.ModelID, b.Provenance.ModelID},
		"effort":      {a.Provenance.Effort, b.Provenance.Effort},
		"tool policy": {a.Provenance.PolicySHA256, b.Provenance.PolicySHA256},
	} {
		if values[0] != values[1] {
			return fmt.Errorf("incomparable pair: %s differs", name)
		}
	}
	am, err := taskMap(a.Tasks)
	if err != nil {
		return fmt.Errorf("incomparable pair: %w", err)
	}
	bm, err := taskMap(b.Tasks)
	if err != nil {
		return fmt.Errorf("incomparable pair: %w", err)
	}
	if len(am) != len(key.Tasks) || len(bm) != len(key.Tasks) {
		return fmt.Errorf("incomparable pair: task count differs from answer key")
	}
	for id := range key.Tasks {
		at, okA := am[id]
		bt, okB := bm[id]
		if !okA || !okB {
			return fmt.Errorf("incomparable pair: keyed task %s missing from one or both manifests", id)
		}
		if at.Seat != bt.Seat || at.ItemID != bt.ItemID || at.BaseSHA != bt.BaseSHA {
			return fmt.Errorf("incomparable pair: item, base, or seat differs for %s", id)
		}
	}

	wrong := false
	for id, entry := range key.Tasks {
		for side, t := range map[string]EvalTaskResult{"a": am[id], "b": bm[id]} {
			if ok, reason := scoreTask(t, entry); !ok {
				fmt.Fprintf(w, "  WRONG %s/%s: %s\n", side, id, reason)
				wrong = true
			}
		}
	}

	ta, aComplete, ac, atCalls, ar, atTool := evalAccounting(a, key)
	tb, bComplete, bc, btCalls, br, btTool := evalAccounting(b, key)
	fmt.Fprintf(w, "  accounting a: tokens=%s, correct=%d, tool_calls=%s, repeated_reads=%s\n",
		accountingInt(ta, aComplete), ac, accountingInt(int64(atCalls), atTool), accountingInt(int64(ar), atTool))
	fmt.Fprintf(w, "  accounting b: tokens=%s, correct=%d, tool_calls=%s, repeated_reads=%s\n",
		accountingInt(tb, bComplete), bc, accountingInt(int64(btCalls), btTool), accountingInt(int64(br), btTool))
	if aComplete && ac > 0 {
		fmt.Fprintf(w, "  a tokens_per_correct %.2f\n", float64(ta)/float64(ac))
	} else {
		fmt.Fprintln(w, "  a tokens_per_correct unavailable")
	}
	if bComplete && bc > 0 {
		fmt.Fprintf(w, "  b tokens_per_correct %.2f\n", float64(tb)/float64(bc))
	} else {
		fmt.Fprintln(w, "  b tokens_per_correct unavailable")
	}
	if !atTool {
		fmt.Fprintln(w, "  a repeated_reads unavailable for incomplete tool/read log")
	}
	if !btTool {
		fmt.Fprintln(w, "  b repeated_reads unavailable for incomplete tool/read log")
	}
	if wrong {
		return fmt.Errorf("wrong result on one or both sides")
	}
	return nil
}

func accountingInt(value int64, complete bool) string {
	if !complete {
		return "unavailable"
	}
	return fmt.Sprint(value)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// runEvalCommand handles eval-mine, eval-run and eval-diff.
func runEvalCommand(cmd string, args []string, storePath, loopDir string) int {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}
	switch cmd {
	case "eval-mine":
		var seats multiFlag
		limit := fs.Int("limit", 0, "keep only the N most recent tasks (0 keeps all)")
		out := fs.String("out", "", "write the corpus here instead of stdout")
		fs.Var(&seats, "seat", "seat to mine (repeatable; default build, classify, review, triage)")
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if len(seats) == 0 {
			seats = evalSeats
		}
		if loopDir == "" {
			loopDir = filepath.Join(filepath.Dir(storePath), "loop")
		}
		c, err := mineEval(storePath, loopDir, seats, *limit)
		if err != nil {
			return fail(err)
		}
		if *out != "" {
			if err := writeJSONFile(*out, c); err != nil {
				return fail(err)
			}
			fmt.Printf("eval-mine: %d tasks, corpus %s\n", len(c.Tasks), c.CorpusSHA)
			return 0
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(c); err != nil {
			return fail(err)
		}
	case "eval-run":
		var o evalRunOpts
		var briefs, skills multiFlag
		corpusPath := fs.String("corpus", "", "corpus file from eval-mine (required)")
		fs.StringVar(&o.Config, "config", "", "configuration name, e.g. baseline or candidate (required)")
		fs.StringVar(&o.OutDir, "out", "", "output directory for the manifest and replay artifacts (required)")
		fs.StringVar(&o.AgentCmd, "agent-cmd", "", "shell command run in each worktree; sees EVAL_PROMPT_FILE, EVAL_WORKTREE, EVAL_METRICS_FILE (required)")
		fs.StringVar(&o.Repo, "repo", ".", "repository to replay against")
		fs.StringVar(&o.Binary, "binary", "", "binary to hash for provenance (default: this binary)")
		fs.StringVar(&o.PolicyFile, "policy", "", "backend policy file to hash")
		fs.StringVar(&o.Provider, "provider", "", "model provider")
		fs.StringVar(&o.Model, "model", "", "model id")
		fs.StringVar(&o.Effort, "effort", "", "thinking/effort level")
		fs.StringVar(&o.ContextDAG, "context-dag", "", "Context DAG snapshot SHA (default: disabled)")
		keyDigest := fs.String("key-digest", "", "SHA-256 digest of the separate answer key (never the key itself)")
		fs.StringVar(keyDigest, "answer-key-digest", "", "SHA-256 digest of the separate answer key")
		fs.StringVar(&o.CompactionMode, "compaction-mode", "", "context compaction mode label (default: disabled when Context DAG is off, else unspecified)")
		fs.StringVar(&o.BriefTemplate, "brief-template", "", "brief template file to hash (default: config/tillr/brief-template.md under --repo when present)")
		fs.StringVar(&o.CacheState, "cache-state", "unknown", "cache state label recorded in the environment snapshot")
		fs.DurationVar(&o.Timeout, "timeout", 0, "per-task timeout (0 = none)")
		fs.Var(&briefs, "briefing", "extra briefing file to hash (repeatable; AGENTS.md is always hashed)")
		fs.Var(&skills, "skill-dir", "directory whose SKILL.md files are hashed (repeatable)")
		if err := fs.Parse(args); err != nil {
			return 2
		}
		o.KeyDigest = *keyDigest
		if *corpusPath == "" || o.Config == "" || o.OutDir == "" || o.AgentCmd == "" {
			return dieUsage("eval-run requires --corpus, --config, --out and --agent-cmd")
		}
		o.Briefings, o.SkillDirs = briefs, skills
		var c EvalCorpus
		if err := readJSONFile(*corpusPath, &c); err != nil {
			return fail(err)
		}
		m, err := runEval(&c, o)
		if err != nil {
			return fail(err)
		}
		mp := filepath.Join(o.OutDir, "manifest.json")
		if err := writeJSONFile(mp, m); err != nil {
			return fail(err)
		}
		fmt.Printf("eval-run: %d tasks, manifest %s\n", len(m.Tasks), mp)
	case "eval-diff":
		keyPath := fs.String("key", "", "local answer-key JSON file")
		fs.StringVar(keyPath, "answer-key", "", "local answer-key JSON file")
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if fs.NArg() != 2 {
			return dieUsage("eval-diff requires two manifest paths (run-a run-b)")
		}
		var a, b EvalManifest
		for i, m := range []*EvalManifest{&a, &b} {
			p := fs.Arg(i)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				p = filepath.Join(p, "manifest.json")
			}
			if err := readJSONFile(p, m); err != nil {
				return fail(err)
			}
		}
		if err := compareEvalDiff(&a, &b, *keyPath, os.Stdout); err != nil {
			return fail(err)
		}
	}
	return 0
}
