package item_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	defaultGraph  = `{"stages":[{"id":"build","kind":"agent","access":"write"}],"exit":{"requires_nodes":["build"]}}`
	declaredGraph = `{"stages":[{"id":"verify","kind":"agent","access":"read_only","judge_classes":["red-gate-triage"]}],"exit":{"evaluator_slot":"verify","requires_nodes":["verify"]}}`
)

// reviewFixture opens a store holding one item with the given criteria classes and
// workflow graph, then calls check with its reader inside a transaction.
func reviewFixture(t *testing.T, graph string, classes []string, check func(r *store.Reader)) {
	t.Helper()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "item.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`INSERT INTO items(item_id,title,state,body_ref,updated_at) VALUES('test','test','not-started','',0)`,
			`CREATE TABLE workflow_selections(item_id TEXT PRIMARY KEY, workflow TEXT,source TEXT,graph TEXT)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		for i, class := range classes {
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('test',?,?,'',?)`, "c"+string(rune('1'+i)), "criterion", class); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections VALUES('test','review@v1','block',?)`, graph)
		check2 := tx.Reader()
		check(check2)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func reviewOptions(t *testing.T, r *store.Reader, head, tree string, paths []string) item.JudgeOptions {
	t.Helper()
	binding, err := item.ReadEvaluatorBinding(r, "test")
	if err != nil {
		t.Fatal(err)
	}
	return item.JudgeOptions{EvaluatorBinding: binding, ItemID: "test", Head: head, Tree: tree, Actor: "judge-run", JudgedActor: "writer-run", At: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), ChangedPaths: paths, LandingReview: true}
}

func TestLandingReviewVerdict(t *testing.T) {
	head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	paths := []string{"tools/x/x.go", "README.md"}
	done := item.JudgeEntry{CriterionID: "c1", CriterionHash: item.CriterionHash("criterion"), Verdict: "done", ClaimClass: item.ClaimVerification, Reason: "met", Evidence: []string{"tools/x/x.go:1"}}
	notDone := done
	notDone.Verdict = "not-done"
	whole := &item.VerdictExamined{Whole: true}
	finding := item.DiffFinding{Category: item.DiffBug, Path: "tools/x/x.go", Line: 3, What: "off by one", Why: "drops last row"}
	cases := []struct {
		name    string
		classes []string
		out     item.JudgeOutput
		rule    string
	}{
		{"pass", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{done}, Examined: whole}, ""},
		{"zero criteria pass", nil, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{}, Examined: whole}, ""},
		{"zero criteria unknown entry", nil, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{done}, Examined: whole}, "criterion-unknown"},
		{"pass with criterion not done", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{notDone}, Examined: whole}, "outcome-pass"},
		{"pass with finding", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{done}, Examined: whole, Findings: []item.DiffFinding{finding}}, "outcome-pass"},
		{"pass with unread paths", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{done}, Examined: &item.VerdictExamined{UnexaminedPaths: []string{"file:README.md"}}}, "outcome-pass"},
		{"pass without examined", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "pass", Verdicts: []item.JudgeEntry{done}}, "outcome-pass"},
		{"fail on findings alone", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "fail", Verdicts: []item.JudgeEntry{done}, Examined: whole, Findings: []item.DiffFinding{finding}}, ""},
		{"unknown category", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "fail", Verdicts: []item.JudgeEntry{done}, Findings: []item.DiffFinding{{Category: "style", Path: "README.md", Line: 1, What: "w", Why: "y"}}}, "finding-category"},
		{"zero line", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "fail", Verdicts: []item.JudgeEntry{done}, Findings: []item.DiffFinding{{Category: "bug", Path: "README.md", Line: 0, What: "w", Why: "y"}}}, "finding-field"},
		{"blank why", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "fail", Verdicts: []item.JudgeEntry{done}, Findings: []item.DiffFinding{{Category: "bug", Path: "README.md", Line: 1, What: "w", Why: " "}}}, "finding-field"},
		{"path not changed", []string{item.ClaimVerification}, item.JudgeOutput{Outcome: "fail", Verdicts: []item.JudgeEntry{done}, Findings: []item.DiffFinding{{Category: "bug", Path: "other.go", Line: 1, What: "w", Why: "y"}}}, "finding-path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reviewFixture(t, defaultGraph, tc.classes, func(r *store.Reader) {
				tc.out.EvaluatedHead, tc.out.EvaluatedTree = head, tree
				raw, _ := json.Marshal(tc.out)
				result, err := item.CheckJudge(context.Background(), r, raw, reviewOptions(t, r, head, tree, paths))
				if tc.rule == "" {
					if err != nil {
						t.Fatalf("refused: %v", err)
					}
					if tc.out.Outcome == "fail" && result.Outcome == "pass" {
						t.Fatal("findings must not leave the result a pass")
					}
					return
				}
				if rejection, ok := item.RejectionOf(err); !ok || rejection.Rule != tc.rule {
					t.Fatalf("want rule %q, got %v", tc.rule, err)
				}
			})
		})
	}
}

func TestDefaultLandingReviewEvaluator(t *testing.T) {
	head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	entry := func(class string) item.JudgeEntry {
		return item.JudgeEntry{CriterionID: "c1", CriterionHash: item.CriterionHash("criterion"), Verdict: "done", ClaimClass: class, Reason: "met", Evidence: []string{"a.go:1"}}
	}
	run := func(graph, class string) error {
		var got error
		reviewFixture(t, graph, []string{class}, func(r *store.Reader) {
			raw, _ := json.Marshal(item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: "pass", Verdicts: []item.JudgeEntry{entry(class)}, Examined: &item.VerdictExamined{Whole: true}})
			opts := item.JudgeOptions{ItemID: "test", Head: head, Tree: tree, Actor: "judge-run", JudgedActor: "writer-run", At: time.Now(), LandingReview: true}
			binding, err := item.ReadEvaluatorBinding(r, "test")
			if err != nil {
				got = err
				return
			}
			opts.EvaluatorBinding = binding
			_, got = item.CheckJudge(context.Background(), r, raw, opts)
		})
		return got
	}
	if err := run(defaultGraph, item.ClaimVerification); err != nil {
		t.Fatalf("default review refused verification-only: %v", err)
	}
	if err := run(defaultGraph, item.ClaimRedGateTriage); err == nil {
		t.Fatal("default review retired a red-gate-triage criterion")
	} else if rejection, ok := item.RejectionOf(err); !ok || rejection.Rule != "evaluator-class" {
		t.Fatalf("want evaluator-class, got %v", err)
	}
	if err := run(defaultGraph, item.ClaimOwnerOnly); err == nil {
		t.Fatal("agent retired an owner-only criterion")
	}
	// A workflow-declared judge_classes list still governs.
	if err := run(declaredGraph, item.ClaimVerification); err == nil {
		t.Fatal("declared judge_classes not enforced")
	}
	if err := run(declaredGraph, item.ClaimRedGateTriage); err != nil {
		t.Fatalf("declared class refused: %v", err)
	}
}
