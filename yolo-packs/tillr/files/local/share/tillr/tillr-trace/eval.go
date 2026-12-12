package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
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

// EvalTask is one replayable unit of past work.
type EvalTask struct {
	TaskID   string      `json:"task_id"`
	RunID    string      `json:"run_id"`
	ItemID   string      `json:"item_id"`
	Seat     string      `json:"seat"`
	BaseSHA  string      `json:"base_sha"`
	Prompt   string      `json:"prompt"`
	Baseline EvalMetrics `json:"baseline"`
}

// EvalCorpus is the eval-mine output. CorpusSHA hashes the tasks so two
// manifests can say whether they replayed the same corpus.
type EvalCorpus struct {
	Version   int        `json:"version"`
	CorpusSHA string     `json:"corpus_sha"`
	Tasks     []EvalTask `json:"tasks"`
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
		WHERE item_id IS NOT NULL AND seat IS NOT NULL AND exit_code = 0 ORDER BY run_id`)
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
		corpus.Tasks = append(corpus.Tasks, EvalTask{
			TaskID: runID, RunID: runID, ItemID: itemID, Seat: seat,
			BaseSHA: strings.TrimSpace(string(base)), Prompt: string(brief), Baseline: m,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate runs in %s: %w", storePath, err)
	}
	if limit > 0 && len(corpus.Tasks) > limit {
		corpus.Tasks = corpus.Tasks[len(corpus.Tasks)-limit:]
	}
	b, _ := json.Marshal(corpus.Tasks)
	corpus.CorpusSHA = sha256Hex(b)
	return corpus, nil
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
	CorpusSHA      string            `json:"corpus_sha"`
	Environment    map[string]string `json:"environment"`
}

// EvalTaskResult is one replayed task's measurements.
type EvalTaskResult struct {
	TaskID  string      `json:"task_id"`
	Seat    string      `json:"seat"`
	Metrics EvalMetrics `json:"metrics"`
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
	Briefings, SkillDirs                               []string
	Timeout                                            time.Duration
}

func gitOut(repo string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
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
		PolicySHA256: "none", ContextDAGSHA: dag, CorpusSHA: corpus.CorpusSHA,
		BriefingHashes: map[string]string{}, SkillHashes: map[string]string{},
		Environment: map[string]string{
			"go_version": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
			"cpus": fmt.Sprint(runtime.NumCPU()), "cache_state": o.CacheState,
			"image": os.Getenv("YOLO_IMAGE"),
		},
	}
	if o.PolicyFile != "" {
		p.PolicySHA256 = hashFile(o.PolicyFile)
	}
	for _, f := range append([]string{filepath.Join(o.Repo, "AGENTS.md")}, o.Briefings...) {
		p.BriefingHashes[f] = hashFile(f)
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
	res := EvalTaskResult{TaskID: t.TaskID, Seat: t.Seat}
	work := filepath.Join(o.OutDir, "worktrees", t.TaskID)
	if err := os.MkdirAll(filepath.Dir(work), 0o755); err != nil {
		res.Metrics.Outcome = "error: " + err.Error()
		return res
	}
	if out, err := exec.Command("git", "-C", o.Repo, "worktree", "add", "--detach", work, t.BaseSHA).CombinedOutput(); err != nil {
		res.Metrics.Outcome = "error: worktree: " + strings.TrimSpace(string(out))
		return res
	}
	defer func() {
		_ = exec.Command("git", "-C", o.Repo, "worktree", "remove", "--force", work).Run()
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
	cmd.Env = append(os.Environ(),
		"EVAL_TASK_ID="+t.TaskID, "EVAL_SEAT="+t.Seat, "EVAL_CONFIG="+o.Config,
		"EVAL_PROMPT_FILE="+promptFile, "EVAL_WORKTREE="+work, "EVAL_METRICS_FILE="+metricsFile,
		"EVAL_MODEL="+o.Model, "EVAL_PROVIDER="+o.Provider, "EVAL_EFFORT="+o.Effort,
		"EVAL_CONTEXT_DAG="+o.ContextDAG)
	start := time.Now()
	err := cmd.Run()
	wall := time.Since(start).Milliseconds()
	if raw, rerr := os.ReadFile(metricsFile); rerr == nil {
		_ = json.Unmarshal(raw, &res.Metrics)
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
		"corpus_sha": p.CorpusSHA,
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
		fs.StringVar(&o.CacheState, "cache-state", "unknown", "cache state label recorded in the environment snapshot")
		fs.DurationVar(&o.Timeout, "timeout", 0, "per-task timeout (0 = none)")
		fs.Var(&briefs, "briefing", "extra briefing file to hash (repeatable; AGENTS.md is always hashed)")
		fs.Var(&skills, "skill-dir", "directory whose SKILL.md files are hashed (repeatable)")
		if err := fs.Parse(args); err != nil {
			return 2
		}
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
		renderEvalDiff(&a, &b, os.Stdout)
	}
	return 0
}
