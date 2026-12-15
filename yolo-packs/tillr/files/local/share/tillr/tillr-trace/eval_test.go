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
	env, hooks, cleanup, err := evalGitEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + hooks, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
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

func TestEvalDiffRejectsWrongAnswerAtExitZero(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "answer-key.json")
	key := `{"tasks":{"t1":{"answer":{"result":"pass","destination":"land","verdict":"approve","objection_ids":["o1"],"disposition":"accept"},"evidence":[{"id":"e1","revision":"r1"}]}}}`
	if err := os.WriteFile(keyPath, []byte(key), 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256Hex([]byte(key))
	mk := func(answer EvalAnswer, evidence []EvalEvidence) *EvalManifest {
		return &EvalManifest{Config: "candidate", Provenance: EvalProvenance{CommitSHA: "abc", CorpusSHA: "c1", KeySHA256: digest, ModelProvider: "p", ModelID: "m", Effort: "high", PolicySHA256: "tools1"}, Tasks: []EvalTaskResult{{TaskID: "t1", ItemID: "i1", Seat: "build", BaseSHA: "base1", Answer: &answer, Evidence: evidence, ExecutionStatus: "success", Attempts: []EvalAttempt{{Status: "success", Answer: &answer, Evidence: evidence}}, Metrics: EvalMetrics{Outcome: "completed"}}}}
	}
	wrong := EvalAnswer{Result: "fail", Destination: "land", Verdict: "approve", ObjectionIDs: []string{"o1"}, Disposition: "accept"}
	a := mk(EvalAnswer{Result: "pass", Destination: "land", Verdict: "approve", ObjectionIDs: []string{"o1"}, Disposition: "accept"}, []EvalEvidence{{ID: "e1", Revision: "r1"}})
	b := mk(wrong, []EvalEvidence{{ID: "e1", Revision: "r1"}})
	var buf bytes.Buffer
	if err := compareEvalDiff(a, b, keyPath, &buf); err == nil || !strings.Contains(buf.String()+err.Error(), "wrong result") {
		t.Fatalf("wrong answer should fail even on exit zero: err=%v output=%s", err, buf.String())
	}

	b.Tasks[0].Answer = nil
	b.Tasks[0].Attempts = nil
	b.Tasks[0].Evidence = nil
	buf.Reset()
	if err := compareEvalDiff(a, b, keyPath, &buf); err == nil || !strings.Contains(buf.String()+err.Error(), "missing answer") {
		t.Fatalf("missing answer should fail: err=%v output=%s", err, buf.String())
	}

	b = mk(EvalAnswer{Result: "pass", Destination: "land", Verdict: "approve", ObjectionIDs: []string{"o1"}, Disposition: "accept"}, []EvalEvidence{{ID: "e1", Revision: "old"}})
	buf.Reset()
	if err := compareEvalDiff(a, b, keyPath, &buf); err == nil || !strings.Contains(buf.String()+err.Error(), "stale citation") {
		t.Fatalf("stale citation should fail: err=%v output=%s", err, buf.String())
	}
}

func TestEvalDiffRequiresExactObjections(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "answer-key.json")
	key := `{"tasks":{"r1":{"answer":{"verdict":"reject","objection_ids":["o1","o2"]},"evidence":[{"id":"e1","revision":"r1"}]}}}`
	os.WriteFile(keyPath, []byte(key), 0o644)
	digest := sha256Hex([]byte(key))
	answer := EvalAnswer{Verdict: "reject", ObjectionIDs: []string{"o1"}}
	task := EvalTaskResult{TaskID: "r1", ItemID: "i", Seat: "review", BaseSHA: "b", ExecutionStatus: "success", Answer: &answer}
	task.Evidence = []EvalEvidence{{ID: "e1", Revision: "r1"}}
	task.Attempts = []EvalAttempt{{Status: "success", Answer: &answer, Evidence: task.Evidence}}
	m := &EvalManifest{Config: "c", Provenance: EvalProvenance{CorpusSHA: "c", KeySHA256: digest, ModelProvider: "p", ModelID: "m", Effort: "h", PolicySHA256: "tool"}, Tasks: []EvalTaskResult{task}}
	var buf bytes.Buffer
	if err := compareEvalDiff(m, m, keyPath, &buf); err == nil || !strings.Contains(buf.String()+err.Error(), "omitted objection") {
		t.Fatalf("omitted objection should fail: err=%v output=%s", err, buf.String())
	}
}

func TestEvalAccountingCountsRetriesAndRepeatedReads(t *testing.T) {
	answer := EvalAnswer{Result: "pass"}
	attempt1 := int64(30)
	attempt2 := int64(20)
	m := &EvalManifest{Tasks: []EvalTaskResult{{TaskID: "t1", ExecutionStatus: "success", Answer: &answer, Attempts: []EvalAttempt{
		{Status: "failed", Tokens: &attempt1, ToolLog: []EvalToolCall{{Kind: "read", Status: "success", Path: "a.go", Revision: "r1", Range: "1-10"}}},
		{Status: "success", Tokens: &attempt2, Answer: &answer, ToolLog: []EvalToolCall{{Kind: "read", Status: "success", Path: "a.go", Revision: "r1", Range: "1-10"}, {Kind: "bash", Status: "success", Path: "go test"}}},
	}}}}
	key := &EvalAnswerKey{Tasks: map[string]EvalAnswerKeyEntry{"t1": {Answer: answer, Evidence: []EvalEvidence{}}}}
	tokens, complete, correct, calls, repeated, toolsComplete := evalAccounting(m, key)
	if tokens != 50 || !complete || correct != 1 || calls != 3 || repeated != 1 || !toolsComplete {
		t.Fatalf("accounting tokens=%d complete=%v correct=%d calls=%d repeated=%d tools=%v", tokens, complete, correct, calls, repeated, toolsComplete)
	}
}

func TestEvalMinePC16CoverageReportsFailuresDuplicatesAndMissingSeats(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "state.db")
	loop := filepath.Join(dir, "loop")
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, seat TEXT, state TEXT, exit_code INTEGER, started_at INTEGER, finished_at INTEGER, usage_tokens INTEGER, usage_cost_usd REAL, parent_search_bash_calls INTEGER);
		INSERT INTO runs VALUES ('run-a','item-1','build','done',0,1,2,10,0.1,1);
		INSERT INTO runs VALUES ('run-b','item-1','build','done',0,1,2,10,0.1,1);
		INSERT INTO runs VALUES ('run-c','item-2','review','failed',1,1,2,NULL,NULL,NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"run-a", "run-b"} {
		d := filepath.Join(loop, r)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "base_sha"), []byte("base"), 0o644)
		os.WriteFile(filepath.Join(d, "brief.md"), []byte("brief"), 0o755)
	}
	c, err := mineEval(store, loop, []string{"build", "classify", "review", "triage"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c.ExcludedFailures != 1 || len(c.DiscardedDuplicates) != 1 || c.DiscardedDuplicates[0] != "item-1" {
		t.Fatalf("coverage report = %+v", c)
	}
	if len(c.Tasks) != 1 || c.Tasks[0].RunID != "run-a" {
		t.Fatalf("dedup/first run = %+v", c.Tasks)
	}
	missing := strings.Join(c.MissingSeats, ",")
	if missing != "classify,review,triage" {
		t.Fatalf("missing seats = %q", missing)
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

func TestEvalMineCoversAllSeatsAndAppliesLimitAfterDedup(t *testing.T) {
	dir := t.TempDir()
	storePath, loop := filepath.Join(dir, "state.db"), filepath.Join(dir, "loop")
	db, err := sql.Open("sqlite", storePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, seat TEXT, state TEXT, exit_code INTEGER, started_at INTEGER, finished_at INTEGER, usage_tokens INTEGER, usage_cost_usd REAL, parent_search_bash_calls INTEGER);
		INSERT INTO runs VALUES ('run-1','item-1','build','done',0,1,2,10,1,1);
		INSERT INTO runs VALUES ('run-2','item-1','build','done',0,1,2,10,1,1);
		INSERT INTO runs VALUES ('run-3','item-2','classify','done',0,1,2,10,1,1);
		INSERT INTO runs VALUES ('run-4','item-3','review','done',0,1,2,NULL,1,1);
		INSERT INTO runs VALUES ('run-5','item-4','triage','done',0,1,2,10,1,1);
		INSERT INTO runs VALUES ('run-6','item-5','build','failed',9,1,2,10,1,1);
		INSERT INTO runs VALUES ('run-7','item-6','review','running',NULL,1,0,NULL,NULL,NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"run-1", "run-2", "run-3", "run-4", "run-5"} {
		d := filepath.Join(loop, run)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "base_sha"), []byte("base"), 0o644)
		os.WriteFile(filepath.Join(d, "brief.md"), []byte("brief"), 0o644)
	}
	corpus, err := mineEval(storePath, loop, evalSeats, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(corpus.Tasks) != 4 || len(corpus.MissingSeats) != 0 || corpus.ExcludedFailures != 1 || len(corpus.DiscardedDuplicates) != 1 {
		t.Fatalf("coverage: %+v", corpus)
	}
	if len(corpus.MissingMetrics) != 1 || corpus.MissingMetrics[0] != "item-3" {
		t.Fatalf("missing metrics: %v", corpus.MissingMetrics)
	}
	limited, err := mineEval(storePath, loop, evalSeats, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Tasks) != 3 || strings.Join(limited.MissingSeats, ",") != "triage" {
		t.Fatalf("post-dedup limit: tasks=%v missing=%v", limited.Tasks, limited.MissingSeats)
	}
}

func TestEvalGitRepoIgnoresHostileInheritedGitEnvironment(t *testing.T) {
	hookDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hookDir, "pre-commit"), []byte("#!/bin/sh\nexit 91\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	template := t.TempDir()
	if err := os.WriteFile(filepath.Join(template, "poison"), []byte("poison"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", hookDir)
	t.Setenv("GIT_CONFIG_KEY_1", "commit.gpgsign")
	t.Setenv("GIT_CONFIG_VALUE_1", "true")
	t.Setenv("GIT_TEMPLATE_DIR", template)
	t.Setenv("GIT_AUTHOR_DATE", "not-a-date")
	t.Setenv("GIT_COMMITTER_DATE", "not-a-date")
	repo, _ := evalGitRepo(t)
	if _, err := os.Stat(filepath.Join(repo, ".git", "poison")); !os.IsNotExist(err) {
		t.Fatal("hostile inherited template was used")
	}
	if got, err := gitOut(repo, "log", "-1", "--format=%aI"); err != nil || got != "2000-01-01T00:00:00Z" {
		t.Fatalf("fixed isolated commit date: got=%q err=%v", got, err)
	}
}

func TestEvalAnswerKeyArrayAndEvidenceIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key.json")
	keyJSON := `{"tasks":[{"task_id":"t1","answer":{"result":"pass"},"evidence":[{"id":"e1","revision":"r1"}]}]}`
	os.WriteFile(path, []byte(keyJSON), 0o644)
	key, err := readAnswerKey(path)
	if err != nil || len(key.Tasks) != 1 {
		t.Fatalf("array key: key=%+v err=%v", key, err)
	}
	for _, bad := range []string{`{"tasks":{}}`, `{"tasks":{"":{"answer":{"result":"pass"}}}}`, `{"tasks":{"x":{}}}`} {
		os.WriteFile(path, []byte(bad), 0o644)
		if _, err := readAnswerKey(path); err == nil {
			t.Fatalf("accepted invalid key %s", bad)
		}
	}
	if ok, _ := answerEqual(EvalAnswer{Result: "pass", Evidence: []EvalEvidence{{ID: "wrong", Revision: "old"}}}, EvalAnswer{Result: "pass"}); !ok {
		t.Fatal("answerEqual compared evidence instead of leaving evidence to evidenceEqual")
	}
}

func validEvalManifest(taskID string, answer EvalAnswer, evidence []EvalEvidence, digest string) *EvalManifest {
	lastTokens := int64(4)
	return &EvalManifest{Config: "candidate", Provenance: EvalProvenance{
		CorpusSHA: "corpus", KeySHA256: digest, ModelProvider: "provider", ModelID: "model", Effort: "high", PolicySHA256: "policy",
	}, Tasks: []EvalTaskResult{{
		TaskID: taskID, ItemID: "item-" + taskID, Seat: "build", BaseSHA: "base", ExecutionStatus: "success",
		Answer: &answer, Evidence: evidence,
		Attempts: []EvalAttempt{{Status: "success", Tokens: &lastTokens, Answer: &answer, Evidence: evidence, ToolLog: []EvalToolCall{}}},
	}}}
}

func TestEvalDiffUsesOnlyLastSuccessfulAttempt(t *testing.T) {
	answer := EvalAnswer{Result: "pass"}
	wrong := EvalAnswer{Result: "fail"}
	keyPath := filepath.Join(t.TempDir(), "key.json")
	keyJSON := `{"tasks":{"t":{"answer":{"result":"pass"},"evidence":[{"id":"e","revision":"r"}]}}}`
	os.WriteFile(keyPath, []byte(keyJSON), 0o644)
	digest := sha256Hex([]byte(keyJSON))
	m := validEvalManifest("t", answer, []EvalEvidence{{ID: "e", Revision: "r"}}, digest)
	m.Tasks[0].Answer = &wrong
	m.Tasks[0].Evidence = []EvalEvidence{{ID: "e", Revision: "old"}}
	var out bytes.Buffer
	if err := compareEvalDiff(m, m, keyPath, &out); err != nil {
		t.Fatalf("top-level result overrode successful last attempt: %v\n%s", err, out.String())
	}
	m.Tasks[0].Attempts[len(m.Tasks[0].Attempts)-1].Status = "failed"
	out.Reset()
	if err := compareEvalDiff(m, m, keyPath, &out); err == nil || !strings.Contains(out.String(), "failed last attempt") {
		t.Fatalf("failed last attempt accepted: err=%v output=%s", err, out.String())
	}
}

func TestEvalDiffValidatesControlsBeforeScoring(t *testing.T) {
	answer := EvalAnswer{NoDecision: true}
	keyPath := filepath.Join(t.TempDir(), "key.json")
	keyJSON := `{"tasks":{"t":{"answer":{"no_decision":true},"evidence":[{"id":"left","revision":"1"},{"id":"right","revision":"1"}]}}}`
	os.WriteFile(keyPath, []byte(keyJSON), 0o644)
	digest := sha256Hex([]byte(keyJSON))
	m := validEvalManifest("t", answer, []EvalEvidence{{ID: "left", Revision: "1"}, {ID: "right", Revision: "1"}}, digest)
	var validOut bytes.Buffer
	if err := compareEvalDiff(m, m, keyPath, &validOut); err != nil {
		t.Fatalf("no-decision with both conflicting facts failed: %v\n%s", err, validOut.String())
	}
	for name, mutate := range map[string]func(*EvalManifest){
		"corpus":   func(x *EvalManifest) { x.Provenance.CorpusSHA = "none" },
		"item":     func(x *EvalManifest) { x.Tasks[0].ItemID = "missing" },
		"provider": func(x *EvalManifest) { x.Provenance.ModelProvider = "" },
		"seat":     func(x *EvalManifest) { x.Tasks[0].Seat = "none" },
	} {
		n := validEvalManifest("t", answer, []EvalEvidence{{ID: "left", Revision: "1"}, {ID: "right", Revision: "1"}}, digest)
		mutate(n)
		var out bytes.Buffer
		err := compareEvalDiff(m, n, keyPath, &out)
		if err == nil || !strings.Contains(err.Error(), "incomparable pair") || strings.Contains(out.String(), "accounting") {
			t.Errorf("%s control failed closed: err=%v output=%s", name, err, out.String())
		}
	}
}

func TestEvalAccountingRejectsIncompleteLogsAndScopesReadsPerItem(t *testing.T) {
	answer := EvalAnswer{Disposition: "accept"}
	tokens := int64(2)
	m := &EvalManifest{Tasks: []EvalTaskResult{
		{TaskID: "a", ExecutionStatus: "success", Attempts: []EvalAttempt{{Status: "success", Tokens: &tokens, Answer: &answer, ToolLog: []EvalToolCall{{Kind: "read", Status: "", Path: "x", Revision: "r"}}}}},
		{TaskID: "b", ExecutionStatus: "success", Attempts: []EvalAttempt{{Status: "success", Tokens: &tokens, Answer: &answer, ToolLog: []EvalToolCall{{Kind: "read", Status: "success", Path: "x", Revision: "r"}, {Kind: "read", Status: "success", Path: "x", Revision: "r"}}}}},
	}}
	key := &EvalAnswerKey{Tasks: map[string]EvalAnswerKeyEntry{"a": {Answer: answer}, "b": {Answer: answer}}}
	_, complete, correct, _, repeated, toolsComplete := evalAccounting(m, key)
	if !complete || correct != 2 || toolsComplete || repeated != 1 {
		t.Fatalf("accounting complete=%v correct=%d tools=%v repeated=%d", complete, correct, toolsComplete, repeated)
	}
	encoded, err := json.Marshal(EvalAttempt{ToolLog: []EvalToolCall{}})
	if err != nil || !bytes.Contains(encoded, []byte(`"tool_log":[]`)) {
		t.Fatalf("measured empty tool log did not round trip: %s err=%v", encoded, err)
	}
}

func TestEvalRunThenDiffWithKeyRecordsActualStatusAndUnavailableMetrics(t *testing.T) {
	repo, sha := evalGitRepo(t)
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy")
	corpusPath, keyPath := filepath.Join(dir, "corpus.json"), filepath.Join(dir, "key.json")
	os.WriteFile(policy, []byte("{}"), 0o644)
	corpus := EvalCorpus{CorpusSHA: "corpus", Tasks: []EvalTask{{TaskID: "t", ItemID: "i", Seat: "classify", BaseSHA: sha, Prompt: "classify"}}}
	writeJSONFile(corpusPath, &corpus)
	keyJSON := `{"tasks":{"t":{"answer":{"destination":"land"},"evidence":[{"id":"rule","revision":"r1"}]}}}`
	os.WriteFile(keyPath, []byte(keyJSON), 0o644)
	digest := sha256Hex([]byte(keyJSON))
	script := `printf '%s' '{"outcome":"completed","answer":{"destination":"land"},"evidence":[{"id":"rule","revision":"r1"}],"attempts":[{"status":"success","tokens":7,"answer":{"destination":"land"},"evidence":[{"id":"rule","revision":"r1"}],"tool_log":[]}]}' > "$EVAL_METRICS_FILE"`
	baseArgs := []string{"eval-run", "--repo", repo, "--corpus", corpusPath, "--config", "x", "--policy", policy, "--provider", "p", "--model", "m", "--effort", "h", "--answer-key-digest", digest, "--agent-cmd", script}
	baseOut, failOut := filepath.Join(dir, "base"), filepath.Join(dir, "fail")
	if code := runCLI(append(append([]string{}, baseArgs...), "--out", baseOut)); code != 0 {
		t.Fatalf("baseline eval-run exit %d", code)
	}
	failScript := script + "\nexit 7"
	failArgs := append([]string{}, baseArgs...)
	failArgs[len(failArgs)-1] = failScript
	if code := runCLI(append(failArgs, "--out", failOut)); code != 0 {
		t.Fatalf("eval-run should retain failed execution, exit %d", code)
	}
	var b EvalManifest
	if err := readJSONFile(filepath.Join(baseOut, "manifest.json"), &b); err != nil {
		t.Fatal(err)
	}
	if b.Tasks[0].ExecutionStatus != "success" || b.Tasks[0].Attempts[0].ToolLog == nil {
		t.Fatalf("scripted result not recorded: %+v", b.Tasks[0])
	}
	var failed EvalManifest
	readJSONFile(filepath.Join(failOut, "manifest.json"), &failed)
	if failed.Tasks[0].ExecutionStatus != "failed" || failed.Tasks[0].Metrics.Outcome != "completed" {
		t.Fatalf("actual versus claimed status: %+v", failed.Tasks[0])
	}
	var out bytes.Buffer
	if err := compareEvalDiff(&b, &b, keyPath, &out); err != nil || !strings.Contains(out.String(), "tokens_per_correct 7.00") {
		t.Fatalf("keyed diff failed: err=%v output=%s", err, out.String())
	}
	if code := runCLI([]string{"eval-diff", "--key", keyPath, baseOut, baseOut}); code != 0 {
		t.Fatalf("eval-diff --key exit %d", code)
	}
	if code := runCLI([]string{"eval-diff", "--key", keyPath, baseOut, failOut}); code != 1 {
		t.Fatalf("eval-diff --key accepted failed execution, exit %d", code)
	}
	out.Reset()
	if err := compareEvalDiff(&b, &failed, keyPath, &out); err == nil || !strings.Contains(out.String(), "failed execution") {
		t.Fatalf("claimed completion masked command failure: err=%v output=%s", err, out.String())
	}
	b.Tasks[0].Attempts[0].Tokens = nil
	b.Tasks[0].Attempts[0].ToolLog = nil
	out.Reset()
	_ = compareEvalDiff(&b, &b, keyPath, &out)
	if !strings.Contains(out.String(), "tokens=unavailable") || !strings.Contains(out.String(), "tool_calls=unavailable") ||
		!strings.Contains(out.String(), "repeated_reads=unavailable") || !strings.Contains(out.String(), "tokens_per_correct unavailable") {
		t.Fatalf("missing metrics rendered as zero: %s", out.String())
	}
}

func TestEvalAccountingChargesRetriesBeforeCheaperWrongAnswer(t *testing.T) {
	right, wrong := EvalAnswer{Verdict: "approve"}, EvalAnswer{Verdict: "reject"}
	failedTokens, rightTokens, wrongTokens := int64(30), int64(20), int64(3)
	manifest := &EvalManifest{Tasks: []EvalTaskResult{
		{TaskID: "right", ExecutionStatus: "success", Attempts: []EvalAttempt{
			{Status: "failed", Tokens: &failedTokens, ToolLog: []EvalToolCall{}},
			{Status: "success", Tokens: &rightTokens, Answer: &right, ToolLog: []EvalToolCall{}},
		}},
		{TaskID: "wrong", ExecutionStatus: "success", Attempts: []EvalAttempt{{Status: "success", Tokens: &wrongTokens, Answer: &wrong, ToolLog: []EvalToolCall{}}}},
	}}
	key := &EvalAnswerKey{Tasks: map[string]EvalAnswerKeyEntry{"right": {Answer: right}, "wrong": {Answer: right}}}
	tokens, complete, correct, _, _, tools := evalAccounting(manifest, key)
	if tokens != 53 || !complete || correct != 1 || !tools {
		t.Fatalf("tokens=%d complete=%v correct=%d tools=%v", tokens, complete, correct, tools)
	}
}

func TestEvalReplaySynthesizesAttemptWithMeasuredTokens(t *testing.T) {
	repo, sha := evalGitRepo(t)
	m := replayTask(evalRunOpts{Repo: repo, OutDir: t.TempDir(), Config: "c", AgentCmd: `printf '%s' '{"outcome":"completed","tokens":9,"answer":{"result":"pass"}}' > "$EVAL_METRICS_FILE"`}, EvalTask{TaskID: "t", BaseSHA: sha})
	if len(m.Attempts) != 1 || m.Attempts[0].Tokens == nil || *m.Attempts[0].Tokens != 9 || m.Attempts[0].ToolLog != nil {
		t.Fatalf("synthesized attempt: %+v", m.Attempts)
	}
	explicit := replayTask(evalRunOpts{Repo: repo, OutDir: t.TempDir(), Config: "c", AgentCmd: `printf '%s' '{"outcome":"completed","tokens":9,"answer":{"result":"pass"},"tool_log":[]}' > "$EVAL_METRICS_FILE"`}, EvalTask{TaskID: "t", BaseSHA: sha})
	if len(explicit.Attempts) != 1 || explicit.Attempts[0].ToolLog == nil {
		t.Fatalf("explicit empty tool_log must stay non-nil: %+v", explicit.Attempts)
	}
}
func TestEvalDiffKeylessLegacyManifestRemainsDescriptive(t *testing.T) {
	m := &EvalManifest{Config: "legacy", Tasks: []EvalTaskResult{{TaskID: "t", Metrics: EvalMetrics{Outcome: "completed"}}}}
	var out bytes.Buffer
	if err := compareEvalDiff(m, m, "", &out); err != nil {
		t.Fatalf("keyless diff became scoring comparison: %v", err)
	}
}
