package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func sqlStrings(t *testing.T, db, query string) []string {
	t.Helper()
	s, err := store.OpenRead(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var values []string
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value *string
			if err := rows.Scan(&value); err != nil {
				return err
			}
			if value != nil {
				values = append(values, *value)
			}
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func clearGitRepoEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
			"GIT_PREFIX", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

type judgeCandidateRepo struct {
	root, head, tree string
}

// Use a private candidate: a shared clone may store its objects outside the test's sandbox.
var openJudgeCandidate = sync.OnceValues(func() (judgeCandidateRepo, error) {
	root, err := os.MkdirTemp(scratchRoot(), "judge-candidate-")
	if err != nil {
		return judgeCandidateRepo{}, err
	}
	repo := judgeCandidateRepo{root: root}
	for _, args := range [][]string{
		{"init", "--object-format=sha1", "-q"},
		{"-c", "user.name=Test Judge", "-c", "user.email=judge@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "candidate"},
		{"rev-parse", "--verify", "HEAD"},
		{"rev-parse", "--verify", "HEAD^{tree}"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = clearGitRepoEnv(os.Environ())
		out, err := cmd.CombinedOutput()
		if err != nil {
			_ = os.RemoveAll(root)
			return judgeCandidateRepo{}, fmt.Errorf("git %v: %w: %s", args, err, out)
		}
		if args[0] == "rev-parse" {
			if args[2] == "HEAD" {
				repo.head = strings.TrimSpace(string(out))
			} else {
				repo.tree = strings.TrimSpace(string(out))
			}
		}
	}
	judgeCandidateRoot = root
	return repo, nil
})

var judgeCandidateRoot string

func judgeCandidate(t *testing.T) judgeCandidateRepo {
	t.Helper()
	repo, err := openJudgeCandidate()
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func runWithJudgeCandidate(t *testing.T, args ...string) (int, []byte) {
	t.Helper()
	root := judgeCandidate(t).root
	return runWithIO(t, "", map[string]string{
		"GIT_DIR":       filepath.Join(root, ".git"),
		"GIT_WORK_TREE": root,
	}, false, args...)
}

func judgeFixture(t *testing.T) (string, map[string]any) {
	t.Helper()
	db, fresh := judgeSharedFixture(t)
	return db, fresh()
}

// judgeSharedFixture builds the store once and returns a maker of fresh verdict files
// over it, for a table of refusals: a refused judge writes nothing, so every case can
// share one store, and each case still asserts that no verdict was written.
func judgeSharedFixture(t *testing.T) (string, func() map[string]any) {
	t.Helper()
	db := filepath.Join(scratch(t, "judge"), "state.db")
	p := base("item_042", "judge intake")
	p.Criteria = []criterion{{CriterionID: "c1", Text: frozenText}, {CriterionID: "c2", Text: "second criterion"}}
	if code, out := apply(t, db, envelope(t, "item.record", "judge-item", p)); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	selectEvaluator(t, db, selectedGraph)
	candidate := judgeCandidate(t)
	head, tree := candidate.head, candidate.tree
	return db, func() map[string]any {
		entries := []any{}
		for _, c := range p.Criteria {
			entries = append(entries, map[string]any{"criterion_id": c.CriterionID, "criterion_hash": hashOf(c.Text), "claim_class": "verification-only", "verdict": "done", "reason": "tests pass", "evidence": []string{"commit:" + head}})
		}
		return map[string]any{"evaluated_head": head, "evaluated_tree": tree, "outcome": "pass", "verdicts": entries}
	}
}

func judgeRun(t *testing.T, db string, file map[string]any, extra ...string) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"judge", "--store", db, "--item", "item_042", "--input", input(t, string(raw)), "--head", judgeCandidate(t).head, "--actor", "review:run-judge:session-judge:route", "--judged-actor", "write:run-writer:session-writer:route", "--workflow", "review@v1", "--evaluator-node", "verify", "--graph-sha256", hashOf(selectedGraph), "--now", issuedAt}
	return runWithJudgeCandidate(t, append(args, extra...)...)
}

func TestJudgeIntakeRefusalsAreAtomic(t *testing.T) {
	cases := []struct {
		name, rule string
		mutate     func(map[string]any)
		extra      []string
	}{
		{"head", "evaluated-head", func(f map[string]any) { f["evaluated_head"] = "other" }, nil},
		{"tree", "evaluated-tree", func(f map[string]any) { f["evaluated_tree"] = "other" }, nil},
		{"missing", "criterion-missing", func(f map[string]any) { f["verdicts"] = f["verdicts"].([]any)[:1] }, nil},
		{"unknown", "criterion-unknown", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["criterion_id"] = "cx" }, nil},
		{"duplicate", "criterion-duplicate", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["criterion_id"] = "c1" }, nil},
		{"hash", "criterion-hash", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["criterion_hash"] = "wrong" }, nil},
		{"reason", "verdict-reason", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["reason"] = "  " }, nil},
		{"evidence", "verdict-evidence", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["evidence"] = []string{} }, nil},
		{"blank-evidence", "verdict-evidence", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["evidence"] = []string{" "} }, nil},
		{"class", "claim-class-mismatch", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["claim_class"] = "direction" }, nil},
		{"false-pass", "outcome-pass", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["verdict"] = "not-done" }, nil},
		{"actor", "actor-in-output", func(f map[string]any) { f["actor"] = nil }, nil},
		{"judged-actor", "actor-in-output", func(f map[string]any) { f["judged_actor"] = "" }, nil},
		{"entry-actor", "actor-in-output", func(f map[string]any) { f["verdicts"].([]any)[1].(map[string]any)["actor"] = "writer" }, nil},
		{"same-run", "self-judging", nil, []string{"--actor", "review:run-writer:session-other:route"}},
		{"same-session", "self-judging", nil, []string{"--actor", "review:run-other:session-writer:route"}},
		{"binding", "evaluator-binding", nil, []string{"--evaluator-node", "absent"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, file := judgeFixture(t)
			if tc.mutate != nil {
				tc.mutate(file)
			}
			code, out := judgeRun(t, db, file, tc.extra...)
			assertRefused(t, code, out, tc.rule)
			dryCode, dryOut := judgeRun(t, db, file, append(tc.extra, "--dry-run")...)
			assertRefused(t, dryCode, dryOut, tc.rule)
			if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
				t.Fatalf("refusal wrote %d verdicts", n)
			}
			for _, c := range showItem(t, db, "item_042").Payload.Criteria {
				if c.State != "" {
					t.Fatalf("refusal changed %s to %s", c.CriterionID, c.State)
				}
			}
		})
	}
}

func TestJudgeIntakeRecordsAllAndLandedEvidence(t *testing.T) {
	db, file := judgeFixture(t)
	code, out := judgeRun(t, db, file, "--landed", judgeCandidate(t).head)
	if code != 0 || strings.TrimSpace(string(out)) != "pass" {
		t.Fatalf("judge: %d %s", code, out)
	}
	if n := eventsOfKind(t, db, "item.verdict"); n != 2 {
		t.Fatalf("got %d verdicts", n)
	}
	for _, c := range showItem(t, db, "item_042").Payload.Criteria {
		if c.State != "done" {
			t.Fatalf("not retired: %+v", c)
		}
	}
	// Read the stored event payloads, not the command's outcome, for provenance.
	bodies := sqlStrings(t, db, `SELECT payload FROM events WHERE kind='item.verdict' ORDER BY seq`)
	for _, body := range bodies {
		var v verdictInput
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		if v.Actor != "review:run-judge:session-judge:route" || v.JudgedActor != "write:run-writer:session-writer:route" || v.EvaluatedHead != judgeCandidate(t).head || len(v.Landed) != 1 || v.Landed[0] != judgeCandidate(t).head || len(v.Evidence) != 2 || !strings.Contains(strings.Join(v.Evidence, " "), "commit:"+judgeCandidate(t).head) {
			t.Fatalf("bad provenance: %+v", v)
		}
	}
}

func TestJudgeRecordsFindings(t *testing.T) {
	db, file := judgeFixture(t)
	file["outcome"] = "fail"
	entry := file["verdicts"].([]any)[1].(map[string]any)
	entry["verdict"] = "not-done"
	entry["reason"] = "The base also skips empty input; only the candidate breaks retries and changes the default port."
	entry["evidence"] = []string{"check:base", "check:candidate"}
	type finding struct {
		Kind  string   `json:"kind"`
		Case  string   `json:"case"`
		Paths []string `json:"paths"`
	}
	want := []finding{
		{"gap", "Empty input still skips validation.", []string{"file:input.go:42", "file:input_test.go"}},
		{"regression", "A retry now drops the second request.", []string{"file:retry.go:88"}},
		{"unasked-change", "The default port changed.", []string{"file:config.go:9"}},
	}
	entry["findings"] = want
	code, out := judgeRun(t, db, file)
	if code != 12 || strings.TrimSpace(string(out)) != "not-done" {
		t.Fatalf("judge: %d %s", code, out)
	}
	bodies := sqlStrings(t, db, `SELECT payload FROM events WHERE kind='item.verdict' AND json_extract(payload, '$.criterion_id')='c2'`)
	if len(bodies) != 1 {
		t.Fatalf("want one verdict for c2, got %v", bodies)
	}
	var stored struct {
		Findings []finding `json:"findings"`
		Reason   string    `json:"reason"`
		Evidence []string  `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Findings, want) || stored.Reason != entry["reason"] || !reflect.DeepEqual(stored.Evidence, entry["evidence"]) {
		t.Fatalf("stored verdict lost finding or justification: %+v", stored)
	}
}

func TestJudgeRefusesMalformedFindings(t *testing.T) {
	db, fresh := judgeSharedFixture(t)
	for _, tc := range []struct{ name, raw string }{
		{"null", `null`},
		{"empty-array", `[]`},
		{"not-array", `{}`},
		{"null-entry", `[null]`},
		{"unknown-field", `[{"kind":"gap","case":"Still absent.","paths":["file:code.go"],"detail":"extra"}]`},
		{"unknown-kind", `[{"kind":"bug","case":"Still absent.","paths":["file:code.go"]}]`},
		{"missing-case", `[{"kind":"gap","paths":["file:code.go"]}]`},
		{"blank-case", `[{"kind":"gap","case":"  ","paths":["file:code.go"]}]`},
		{"missing-paths", `[{"kind":"gap","case":"Still absent."}]`},
		{"empty-paths", `[{"kind":"gap","case":"Still absent.","paths":[]}]`},
		{"wrong-locator", `[{"kind":"gap","case":"Still absent.","paths":["commit:abc"]}]`},
		{"absolute-path", `[{"kind":"gap","case":"Still absent.","paths":["file:/code.go"]}]`},
		{"escaping-path", `[{"kind":"gap","case":"Still absent.","paths":["file:../code.go"]}]`},
		{"invalid-line", `[{"kind":"gap","case":"Still absent.","paths":["file:code.go:zero"]}]`},
		{"invalid-second-locator", `[{"kind":"gap","case":"Still absent.","paths":["file:code.go","file:"]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := fresh()
			file["outcome"] = "fail"
			entry := file["verdicts"].([]any)[1].(map[string]any)
			entry["verdict"] = "not-done"
			entry["findings"] = json.RawMessage(tc.raw)
			code, out := judgeRun(t, db, file)
			assertRefused(t, code, out, "judge-output")
			if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
				t.Fatalf("refusal wrote %d verdicts", n)
			}
		})
	}
}

func TestJudgeAcceptsSavedVerdictWithoutFindings(t *testing.T) {
	db, file := judgeFixture(t)
	// A saved verdict file from before findings were recorded still checks and
	// writes, and the resulting event retains its historical shape.
	file["outcome"] = "fail"
	file["verdicts"].([]any)[1].(map[string]any)["verdict"] = "not-done"
	code, out := judgeRun(t, db, file)
	if code != 12 || strings.TrimSpace(string(out)) != "not-done" {
		t.Fatalf("judge: %d %s", code, out)
	}
	bodies := sqlStrings(t, db, `SELECT payload FROM events WHERE kind='item.verdict' ORDER BY seq`)
	if len(bodies) != 2 {
		t.Fatalf("want two verdicts, got %v", bodies)
	}
	for _, body := range bodies {
		var stored map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &stored); err != nil {
			t.Fatal(err)
		}
		if _, exists := stored["findings"]; exists {
			t.Fatalf("invented findings: %s", body)
		}
	}
	if state := showItem(t, db, "item_042").Payload.Criteria[1].State; state != "not-done" {
		t.Fatalf("historical not-done verdict read as %q", state)
	}
}

func judgeExec(t *testing.T, db, query string) {
	t.Helper()
	s, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { _, err := tx.Exec(query); return err }); err != nil {
		t.Fatal(err)
	}
}

func TestJudgeWriteFailureRollsBackTheWholeFile(t *testing.T) {
	db, file := judgeFixture(t)
	judgeExec(t, db, `CREATE TRIGGER reject_second_verdict BEFORE INSERT ON events WHEN NEW.kind='item.verdict' AND json_extract(NEW.payload,'$.criterion_id')='c2' BEGIN SELECT RAISE(ABORT,'second verdict write failed'); END`)
	code, out := judgeRun(t, db, file)
	if code != 5 {
		t.Fatalf("got %d %s, want internal failure", code, out)
	}
	if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
		t.Fatalf("partial batch: %d", n)
	}
	for _, c := range showItem(t, db, "item_042").Payload.Criteria {
		if c.State != "" {
			t.Fatalf("partial criterion: %+v", c)
		}
	}
}

func TestJudgeDryRunDoesNotMigrateLegacyStore(t *testing.T) {
	db, file := judgeFixture(t)
	judgeExec(t, db, `ALTER TABLE items DROP COLUMN judge_mode`)
	code, out := judgeRun(t, db, file, "--dry-run")
	if code != 0 || strings.TrimSpace(string(out)) != "pass" {
		t.Fatalf("legacy dry-run: %d %s", code, out)
	}
	if got := sqlStrings(t, db, `SELECT name FROM pragma_table_info('items') WHERE name='judge_mode'`); len(got) != 0 {
		t.Fatal("dry-run migrated store")
	}
}

func TestJudgeJSONAndOpaqueIndependence(t *testing.T) {
	for _, tc := range []struct{ actor, writer, rule string }{
		{"run=opaque-1;session=opaque-2", "run=opaque-1;session=opaque-3", "self-judging"},
		{"run=opaque-1;session=opaque-2", "run=opaque-3;session=opaque-2", "self-judging"},
		{"review:12345678-abcd-1234-abcd-123456789abc:route", "write:12345678-abcd-1234-abcd-123456789abc:route", "self-judging"},
		{"run=run-shared", "write:run-shared:route", "self-judging"},
		{"run=review;session=s1;route=one", "run=write;session=s2;route=one", ""},
		{"review:writer1:run-model", "write:writer2:run-model", ""},
		{"review:writer1:session-model", "write:writer2:session-model", ""},
		{"review:writer1:ambiguous:route", "write:writer2:route", "actor-provenance"},
	} {
		t.Run(tc.actor+tc.writer, func(t *testing.T) {
			db, file := judgeFixture(t)
			code, out := judgeRun(t, db, file, "--actor", tc.actor, "--judged-actor", tc.writer)
			if tc.rule != "" {
				assertRefused(t, code, out, tc.rule)
			} else if code != 0 {
				t.Fatalf("route equality refused: %d %s", code, out)
			}
		})
	}
	db, file := judgeFixture(t)
	for _, mutate := range []func(map[string]any){
		func(f map[string]any) { f["unexpected"] = true },
		func(f map[string]any) { f["outcome"] = "unknown" },
		func(f map[string]any) { f["verdicts"].([]any)[0].(map[string]any)["verdict"] = "unknown" },
	} {
		raw, _ := json.Marshal(file)
		var f map[string]any
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		mutate(f)
		code, out := judgeRun(t, db, f)
		if code != 1 {
			t.Fatalf("malformed output accepted: %d %s", code, out)
		}
	}
}

func TestJudgeModeSurvivesRerank(t *testing.T) {
	db := filepath.Join(scratch(t, "judge-rank"), "state.db")
	p := base("item-judge", "judge requested")
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var initial map[string]any
	if err := json.Unmarshal(raw, &initial); err != nil {
		t.Fatal(err)
	}
	initial["judge_mode"] = "agent"
	if code, out := apply(t, db, envelope(t, "item.record", "judge-request", initial)); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	if code, out := rank(t, db, p.ItemID, "a"); code != 0 {
		t.Fatalf("rank: %d %s", code, out)
	}
	if got := sqlStrings(t, db, `SELECT judge_mode FROM items`); len(got) != 1 || got[0] != "agent" {
		t.Fatalf("rerank cleared judge: %v", got)
	}
}

func TestJudgeRefusesOpaqueStampedRuns(t *testing.T) {
	for _, tc := range []struct{ actor, writer string }{
		{"review:run_001:route-a", "write:run_001:route-b"},
		{"run=run_001;session=review", "write:run_001:route-b"},
		{"review:opaque:route-a", "opaque:route-b"},
	} {
		db, file := judgeFixture(t)
		code, out := judgeRun(t, db, file, "--actor", tc.actor, "--judged-actor", tc.writer)
		assertRefused(t, code, out, "self-judging")
	}
}

func TestJudgeRefusesMalformedJSON(t *testing.T) {
	db, file := judgeFixture(t)
	for _, tc := range []struct{ raw, rule string }{
		{`{"outcome":"pass","outcome":"fail"}`, "judge-output"},
		{`{"actor":null}`, "actor-in-output"},
		{`[]`, "judge-output"},
		{`{"evaluated_head":`, "judge-output"},
		{`{} {}`, "judge-output"},
	} {
		code, out := judgeRun(t, db, file, "--input", input(t, tc.raw))
		assertRefused(t, code, out, tc.rule)
	}
	if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
		t.Fatal("malformed JSON wrote verdicts")
	}
}

func TestJudgeDryRunOutcomes(t *testing.T) {
	for _, tc := range []struct {
		states  []string
		outcome string
		code    int
	}{
		{[]string{"done", "done"}, "pass", 0}, {[]string{"blocked", "defective"}, "defective", 10}, {[]string{"not-done", "blocked"}, "blocked", 11}, {[]string{"done", "not-done"}, "not-done", 12},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			db, file := judgeFixture(t)
			if tc.outcome != "pass" {
				file["outcome"] = "fail"
			}
			for i, state := range tc.states {
				file["verdicts"].([]any)[i].(map[string]any)["verdict"] = state
			}
			before := sqlStrings(t, db, `SELECT sql FROM sqlite_master ORDER BY name`)
			code, out := judgeRun(t, db, file, "--dry-run")
			if code != tc.code || strings.TrimSpace(string(out)) != tc.outcome {
				t.Fatalf("got %d %s", code, out)
			}
			if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
				t.Fatalf("dry-run wrote %d", n)
			}
			after := sqlStrings(t, db, `SELECT sql FROM sqlite_master ORDER BY name`)
			if strings.Join(before, "\n") != strings.Join(after, "\n") {
				t.Fatal("dry-run changed schema")
			}
		})
	}
	code, out := run(t, "judge", "--help")
	if code != 0 {
		t.Fatal(code)
	}
	for _, phrase := range []string{"10 defective", "11 blocked", "12 not-done", "0 pass"} {
		if !strings.Contains(string(out), phrase) {
			t.Fatalf("missing %q in help: %s", phrase, out)
		}
	}
}

func TestJudgeRecordsEarlierFindingFatesAndExamined(t *testing.T) {
	t.Run("fates-and-whole-examined", func(t *testing.T) {
		db, file := judgeFixture(t)
		file["outcome"] = "fail"
		entry := file["verdicts"].([]any)[1].(map[string]any)
		entry["verdict"] = "not-done"
		fates := []map[string]any{
			{"criterion_id": "c1", "finding": "Empty input skipped.", "paths": []any{"file:input.go:10"}, "fate": "fixed"},
			{"finding": "Retry drops request.", "paths": []any{"file:retry.go"}, "fate": "not-fixed"},
		}
		file["earlier_finding_fates"] = fates
		file["examined"] = map[string]any{"whole": true}
		code, out := judgeRun(t, db, file)
		if code != 12 || strings.TrimSpace(string(out)) != "not-done" {
			t.Fatalf("judge: %d %s", code, out)
		}
		bodies := sqlStrings(t, db, `SELECT payload FROM events WHERE kind='item.verdict' AND json_extract(payload, '$.criterion_id')='c2'`)
		if len(bodies) != 1 {
			t.Fatalf("want one verdict for c2, got %v", bodies)
		}
		var stored struct {
			EarlierFindingFates []map[string]any `json:"earlier_finding_fates"`
			Examined            struct {
				Whole           bool     `json:"whole"`
				UnexaminedPaths []string `json:"unexamined_paths"`
			} `json:"examined"`
		}
		if err := json.Unmarshal([]byte(bodies[0]), &stored); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stored.EarlierFindingFates, fates) {
			t.Fatalf("stored earlier_finding_fates = %+v, want %+v", stored.EarlierFindingFates, fates)
		}
		if !stored.Examined.Whole || len(stored.Examined.UnexaminedPaths) != 0 {
			t.Fatalf("stored examined = %+v, want whole=true", stored.Examined)
		}
	})

	t.Run("empty-fates-and-unexamined-paths", func(t *testing.T) {
		db, file := judgeFixture(t)
		file["outcome"] = "fail"
		file["verdicts"].([]any)[0].(map[string]any)["verdict"] = "not-done"
		file["earlier_finding_fates"] = []any{}
		file["examined"] = map[string]any{"whole": false, "unexamined_paths": []string{"file:slow_test.go", "file:docs/guide.md:12"}}
		code, out := judgeRun(t, db, file)
		if code != 12 || strings.TrimSpace(string(out)) != "not-done" {
			t.Fatalf("judge: %d %s", code, out)
		}
		bodies := sqlStrings(t, db, `SELECT payload FROM events WHERE kind='item.verdict' AND json_extract(payload, '$.criterion_id')='c1'`)
		if len(bodies) != 1 {
			t.Fatalf("want one verdict for c1, got %v", bodies)
		}
		var stored struct {
			Examined struct {
				Whole           bool     `json:"whole"`
				UnexaminedPaths []string `json:"unexamined_paths"`
			} `json:"examined"`
		}
		if err := json.Unmarshal([]byte(bodies[0]), &stored); err != nil {
			t.Fatal(err)
		}
		wantPaths := []string{"file:slow_test.go", "file:docs/guide.md:12"}
		if stored.Examined.Whole || !reflect.DeepEqual(stored.Examined.UnexaminedPaths, wantPaths) {
			t.Fatalf("stored examined = %+v, want whole=false paths=%v", stored.Examined, wantPaths)
		}
	})
}

func TestJudgeRefusesMalformedEarlierFindingFatesAndExamined(t *testing.T) {
	db, fresh := judgeSharedFixture(t)
	t.Run("fates", func(t *testing.T) {
		for _, tc := range []struct{ name, raw string }{
			{"null", `null`},
			{"not-array", `{}`},
			{"unknown-field", `[{"finding":"x","fate":"fixed","extra":1}]`},
			{"unknown-fate", `[{"finding":"x","fate":"ignored"}]`},
			{"missing-fate", `[{"finding":"x"}]`},
			{"blank-finding", `[{"finding":"   ","fate":"fixed"}]`},
			{"bad-locator", `[{"finding":"x","paths":["commit:abc"],"fate":"fixed"}]`},
			{"abs-locator", `[{"finding":"x","paths":["file:/abs.go"],"fate":"not-fixed"}]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				file := fresh()
				file["outcome"] = "fail"
				file["verdicts"].([]any)[1].(map[string]any)["verdict"] = "not-done"
				file["earlier_finding_fates"] = json.RawMessage(tc.raw)
				code, out := judgeRun(t, db, file)
				assertRefused(t, code, out, "judge-output")
				if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
					t.Fatalf("refusal wrote %d verdicts", n)
				}
			})
		}
	})

	t.Run("examined", func(t *testing.T) {
		for _, tc := range []struct{ name, raw string }{
			{"string", `"whole"`},
			{"not-object", `[]`},
			{"unknown-field", `{"whole":true,"extra":1}`},
			{"whole-with-paths", `{"whole":true,"unexamined_paths":["file:a.go"]}`},
			{"partial-without-paths", `{"whole":false}`},
			{"partial-empty-paths", `{"whole":false,"unexamined_paths":[]}`},
			{"bad-locator", `{"whole":false,"unexamined_paths":["commit:abc"]}`},
			{"escaping-locator", `{"whole":false,"unexamined_paths":["file:../a.go"]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				file := fresh()
				file["outcome"] = "fail"
				file["verdicts"].([]any)[1].(map[string]any)["verdict"] = "not-done"
				file["examined"] = json.RawMessage(tc.raw)
				code, out := judgeRun(t, db, file)
				assertRefused(t, code, out, "judge-output")
				if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
					t.Fatalf("refusal wrote %d verdicts", n)
				}
			})
		}
	})
}

// TestJudgeEmptyFindingsFollowTheVerdict pins the findings rule on closing-check
// verdicts: a passing (done) verdict may carry findings: [] (zero defects found), while
// null is refused on any verdict and a refusing verdict must not carry an empty array.
// Refusals write nothing, so they run first on the shared store; the passing case,
// which writes, runs last.
func TestJudgeEmptyFindingsFollowTheVerdict(t *testing.T) {
	db, fresh := judgeSharedFixture(t)
	setFindings := func(file map[string]any, index int, raw string, verdict string) {
		entry := file["verdicts"].([]any)[index].(map[string]any)
		entry["findings"] = json.RawMessage(raw)
		if verdict != "" {
			entry["verdict"] = verdict
			file["outcome"] = "fail"
		}
	}
	for _, tc := range []struct{ name, raw, verdict string }{
		{"null-on-done", `null`, ""},
		{"empty-on-not-done", `[]`, "not-done"},
		{"empty-on-blocked", `[]`, "blocked"},
		{"empty-on-defective", `[]`, "defective"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := fresh()
			setFindings(file, 1, tc.raw, tc.verdict)
			code, out := judgeRun(t, db, file)
			assertRefused(t, code, out, "judge-output")
			if n := eventsOfKind(t, db, "item.verdict"); n != 0 {
				t.Fatalf("refusal wrote %d verdicts", n)
			}
		})
	}
	file := fresh()
	setFindings(file, 0, `[]`, "")
	setFindings(file, 1, `[]`, "")
	code, out := judgeRun(t, db, file)
	if code != 0 || strings.TrimSpace(string(out)) != "pass" {
		t.Fatalf("passing verdicts with findings [] were refused: %d %s", code, out)
	}
}
