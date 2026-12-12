package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func evalFixtureStore(t *testing.T, dir string) (store, loop string) {
	t.Helper()
	store = filepath.Join(dir, "state.db")
	loop = filepath.Join(dir, "loop")
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, seat TEXT, state TEXT, exit_code INTEGER,
		started_at INTEGER, finished_at INTEGER, usage_tokens INTEGER, usage_cost_usd REAL, parent_search_bash_calls INTEGER);
		INSERT INTO runs VALUES ('run-b','item-1','build','done',0,1000,1060,500,0.5,7);
		INSERT INTO runs VALUES ('run-a','item-2','review','done',0,2000,2010,100,0.1,2);
		INSERT INTO runs VALUES ('run-c','item-3','design','done',0,2000,2010,100,0.1,2);
		INSERT INTO runs VALUES ('run-d','item-4','build','failed',1,2000,2010,100,0.1,2);
		INSERT INTO runs VALUES ('run-e','item-5','build','done',0,2000,2010,100,0.1,2);`); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"run-a", "run-b", "run-c"} {
		d := filepath.Join(loop, r)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "base_sha"), []byte("deadbeef\n"), 0o644)
		os.WriteFile(filepath.Join(d, "brief.md"), []byte("brief for "+r), 0o644)
	}
	return store, loop // run-e has no artifacts: not replayable
}

func TestEvalMineIsDeterministicAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	store, loop := evalFixtureStore(t, dir)
	before, _ := os.ReadFile(store)
	c1, err := mineEval(store, loop, evalSeats, 0)
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := mineEval(store, loop, evalSeats, 0)
	j1, _ := json.Marshal(c1)
	j2, _ := json.Marshal(c2)
	if !bytes.Equal(j1, j2) || c1.CorpusSHA == "" {
		t.Fatalf("corpus not deterministic: %s vs %s", j1, j2)
	}
	if len(c1.Tasks) != 2 || c1.Tasks[0].RunID != "run-a" || c1.Tasks[1].RunID != "run-b" {
		t.Fatalf("tasks = %+v (want run-a, run-b: ordered, only evaluated seats, completed, replayable)", c1.Tasks)
	}
	b := c1.Tasks[1]
	if b.BaseSHA != "deadbeef" || b.Prompt != "brief for run-b" || b.Seat != "build" ||
		*b.Baseline.WallMS != 60000 || *b.Baseline.Tokens != 500 || *b.Baseline.SearchCalls != 7 {
		t.Fatalf("task fields: %+v", b)
	}
	after, _ := os.ReadFile(store)
	if !bytes.Equal(before, after) {
		t.Fatal("eval-mine mutated the store")
	}
	if one, _ := mineEval(store, loop, evalSeats, 1); len(one.Tasks) != 1 {
		t.Fatal("limit not applied")
	}
}

func evalGitRepo(t *testing.T) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("briefing"), 0o644)
	sha, _ = gitOut(dir, "rev-parse", "HEAD")
	return dir, sha
}

func TestEvalRunWritesProvenanceManifest(t *testing.T) {
	repo, sha := evalGitRepo(t)
	out := t.TempDir()
	policy := filepath.Join(out, "policy.json")
	os.WriteFile(policy, []byte(`{}`), 0o644)
	skills := filepath.Join(out, "skills", "s")
	os.MkdirAll(skills, 0o755)
	os.WriteFile(filepath.Join(skills, "SKILL.md"), []byte("skill"), 0o644)
	corpus := &EvalCorpus{CorpusSHA: "c0", Tasks: []EvalTask{{TaskID: "t1", Seat: "build", BaseSHA: sha, Prompt: "do it"}}}
	m, err := runEval(corpus, evalRunOpts{
		Repo: repo, Config: "candidate", OutDir: filepath.Join(out, "run"), PolicyFile: policy,
		Provider: "p", Model: "m", Effort: "high", ContextDAG: "dag1", SkillDirs: []string{filepath.Join(out, "skills")},
		AgentCmd: `test -f "$EVAL_PROMPT_FILE" && test -d "$EVAL_WORKTREE/.git" || test -f "$EVAL_WORKTREE/.git"; echo '{"turns":3,"outcome":"landed"}' > "$EVAL_METRICS_FILE"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := m.Provenance
	if p.CommitSHA != sha || p.BinarySHA256 == "" || p.BinarySHA256 == "missing" || p.ModelID != "m" || p.ModelProvider != "p" ||
		p.Effort != "high" || p.PolicySHA256 != sha256Hex([]byte(`{}`)) || p.ContextDAGSHA != "dag1" || p.CorpusSHA != "c0" ||
		p.BriefingHashes[filepath.Join(repo, "AGENTS.md")] != sha256Hex([]byte("briefing")) ||
		len(p.SkillHashes) != 1 || p.Environment["go_version"] == "" {
		t.Fatalf("provenance incomplete: %+v", p)
	}
	r := m.Tasks[0].Metrics
	if r.Outcome != "landed" || r.Turns == nil || *r.Turns != 3 || r.WallMS == nil {
		t.Fatalf("metrics: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(out, "run", "worktrees", "t1")); err == nil {
		t.Fatal("worktree not cleaned up")
	}
	// Baseline default is "disabled".
	m2, _ := runEval(corpus, evalRunOpts{Repo: repo, Config: "baseline", OutDir: filepath.Join(out, "r2"), AgentCmd: "exit 1"})
	if m2.Provenance.ContextDAGSHA != "disabled" || m2.Tasks[0].Metrics.Outcome != "failed" {
		t.Fatalf("baseline: %+v", m2)
	}
}

func TestEvalDiffPrintsDeltasAndProvenanceDifferences(t *testing.T) {
	mk := func(cfg, dag string, turns int64, cost float64, outcome string) *EvalManifest {
		w := int64(1000 * turns)
		return &EvalManifest{Config: cfg, Provenance: EvalProvenance{CommitSHA: "abc", ContextDAGSHA: dag, ModelID: "m"},
			Tasks: []EvalTaskResult{{TaskID: "t1", Seat: "build", Metrics: EvalMetrics{Turns: &turns, WallMS: &w, CostUSD: &cost, Outcome: outcome}}}}
	}
	var buf bytes.Buffer
	renderEvalDiff(mk("baseline", "disabled", 40, 1.0, "failed"), mk("candidate", "dag1", 3, 0.25, "completed"), &buf)
	got := buf.String()
	for _, want := range []string{
		`context_dag_snapshot_sha: "disabled" -> "dag1"`,
		"turns         40 -> 3 (-37)",
		"cost_usd      1 -> 0.2500 (-0.7500)",
		"outcome failed -> completed",
		"AGGREGATE (1 shared tasks)",
		"successful 0/1 -> 1/1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diff missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "commit_sha") {
		t.Errorf("identical commit_sha reported as a difference:\n%s", got)
	}
}

func TestEvalCommandsRunThroughCLI(t *testing.T) {
	dir := t.TempDir()
	store, loop := evalFixtureStore(t, dir)
	corpus := filepath.Join(dir, "corpus.json")
	if code := runCLI([]string{"--store", store, "--loop-dir", loop, "eval-mine", "--out", corpus}); code != 0 {
		t.Fatalf("eval-mine exit %d", code)
	}
	if code := runCLI([]string{"eval-run"}); code != 2 {
		t.Fatalf("eval-run without flags exit %d, want 2", code)
	}
	if code := runCLI([]string{"eval-diff", "only-one"}); code != 2 {
		t.Fatalf("eval-diff one arg exit %d, want 2", code)
	}
}

func TestEvalRunResolvesRelativeOutAndRepo(t *testing.T) {
	repo, sha := evalGitRepo(t)
	cwd := t.TempDir()
	t.Chdir(cwd)
	corpus := &EvalCorpus{CorpusSHA: "c0", Tasks: []EvalTask{{TaskID: "t1", Seat: "build", BaseSHA: sha, Prompt: "do it"}}}
	m, err := runEval(corpus, evalRunOpts{
		Repo: repo, Config: "c", OutDir: "evals/base",
		AgentCmd: `test -f "$EVAL_PROMPT_FILE" && echo '{"turns":2,"outcome":"landed"}' > "$EVAL_METRICS_FILE"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := m.Tasks[0].Metrics
	if r.Outcome != "landed" || r.Turns == nil || *r.Turns != 2 {
		t.Fatalf("relative --out lost metrics: %+v", r)
	}
}
