package item_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Direct package calls must not bypass persisted-selection checks used by CLI intake.
func TestRecordVerdictAndCheckJudgeShareEvaluatorBinding(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "item.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	text := "criterion"
	graph := `{"stages":[{"id":"verify","kind":"agent","access":"read_only","judge_classes":["verification-only"]}],"exit":{"evaluator_slot":"verify","requires_nodes":["verify"]}}`
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO items(item_id,title,state,body_ref,updated_at) VALUES('test','test','not-started','',0)`,
			`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('test','c1','criterion','','verification-only')`,
			`CREATE TABLE workflow_selections(item_id TEXT PRIMARY KEY, workflow TEXT,source TEXT,graph TEXT)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections VALUES('test','review@v1','block',?)`, graph)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	output, _ := json.Marshal(item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: "pass", Verdicts: []item.JudgeEntry{{CriterionID: "c1", CriterionHash: item.CriterionHash(text), Verdict: "done", ClaimClass: item.ClaimVerification, Reason: "checked", Evidence: []string{"commit:" + head}}}})
	for _, wrong := range []bool{false, true} {
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			binding, err := item.ReadEvaluatorBinding(tx.Reader(), "test")
			if err != nil {
				return err
			}
			if wrong {
				binding.GraphSHA256 = item.CriterionHash(graph + " ")
			}
			options := item.JudgeOptions{EvaluatorBinding: binding, ItemID: "test", Head: head, Tree: tree, Actor: "judge-run", JudgedActor: "writer-run", At: at}
			result, checkErr := item.CheckJudge(ctx, tx.Reader(), output, options)
			payload := map[string]any{"item_id": "test", "criterion_id": "c1", "criterion_hash": item.CriterionHash(text), "claim_class": item.ClaimVerification, "verdict": "done", "reason": "checked", "evidence": []string{"commit:" + head}, "actor_kind": "agent", "actor": "judge-run", "judged_actor": "writer-run", "evaluated_head": head, "evaluated_tree": tree, "workflow": binding.Workflow, "evaluator_node": binding.EvaluatorNode, "graph_sha256": binding.GraphSHA256}
			raw, _ := json.Marshal(payload)
			_, writeErr := item.RecordVerdict(ctx, tx, record.Envelope{Kind: item.VerdictRecordKind, CreatedAt: at, Payload: raw})
			if wrong {
				for _, err := range []error{checkErr, writeErr} {
					if rejection, ok := item.RejectionOf(err); !ok || rejection.Rule != "evaluator-binding" {
						t.Fatalf("shared refusal: %v", err)
					}
				}
			} else {
				if checkErr != nil || writeErr != nil || len(result.Records) != 1 {
					t.Fatalf("valid intake: %v %v", checkErr, writeErr)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestEvaluatedDigestCheckJudgeAndRecordVerdict(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(scratch(t), "item.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	text := "criterion"
	graph := `{"stages":[{"id":"verify","kind":"agent","access":"read_only","judge_classes":["verification-only"]}],"exit":{"evaluator_slot":"verify","requires_nodes":["verify"]}}`
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO items(item_id,title,state,body_ref,updated_at) VALUES('test','test','not-started','',0)`,
			`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('test','c1','criterion','','verification-only')`,
			`CREATE TABLE workflow_selections(item_id TEXT PRIMARY KEY, workflow TEXT,source TEXT,graph TEXT)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO workflow_selections VALUES('test','review@v1','block',?)`, graph)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("c", 64)
	otherDigest := "sha256:" + strings.Repeat("d", 64)

	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		binding, err := item.ReadEvaluatorBinding(tx.Reader(), "test")
		if err != nil {
			return err
		}
		baseOpts := item.JudgeOptions{
			EvaluatorBinding: binding,
			ItemID:           "test",
			EvaluatedDigest:  digest,
			ArtifactLocators: []string{"scout/findings"},
			WorkPaths:        []string{"out/report.txt"},
			Actor:            "run=judge-run;session=session-judge",
			JudgedActor:      "run=writer-run;session=session-writer",
			At:               at,
		}

		// Valid artifact: and work: locators + matching evaluated_digest.
		validOut, _ := json.Marshal(item.JudgeOutput{
			EvaluatedDigest: digest,
			Outcome:         "pass",
			Verdicts: []item.JudgeEntry{{
				CriterionID:   "c1",
				CriterionHash: item.CriterionHash(text),
				Verdict:       "done",
				ClaimClass:    item.ClaimVerification,
				Reason:        "checked",
				Evidence:      []string{"artifact:scout/findings", "work:out/report.txt"},
			}},
		})
		res, checkErr := item.CheckJudge(ctx, tx.Reader(), validOut, baseOpts)
		if checkErr != nil || len(res.Records) != 1 {
			t.Fatalf("valid evaluated_digest CheckJudge: %v", checkErr)
		}

		// Mismatched evaluated_digest.
		mismatchOut, _ := json.Marshal(item.JudgeOutput{
			EvaluatedDigest: otherDigest,
			Outcome:         "pass",
			Verdicts: []item.JudgeEntry{{
				CriterionID:   "c1",
				CriterionHash: item.CriterionHash(text),
				Verdict:       "done",
				ClaimClass:    item.ClaimVerification,
				Reason:        "checked",
				Evidence:      []string{"artifact:scout/findings"},
			}},
		})
		if _, err := item.CheckJudge(ctx, tx.Reader(), mismatchOut, baseOpts); err == nil {
			t.Fatalf("expected evaluated-digest mismatch rejection")
		} else if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "evaluated-digest" {
			t.Fatalf("expected evaluated-digest rejection, got: %v", err)
		}

		// Mutual exclusivity with Git Head/Tree.
		mixedOpts := baseOpts
		mixedOpts.Head = strings.Repeat("a", 40)
		if _, err := item.CheckJudge(ctx, tx.Reader(), validOut, mixedOpts); err == nil {
			t.Fatalf("expected error when both Head and EvaluatedDigest are set")
		}
		mixedPayload, _ := json.Marshal(map[string]any{
			"item_id":          "test",
			"criterion_id":     "c1",
			"criterion_hash":   item.CriterionHash(text),
			"claim_class":      item.ClaimVerification,
			"verdict":          "done",
			"reason":           "checked",
			"evidence":         []string{"artifact:scout/findings"},
			"actor_kind":       "agent",
			"actor":            "run=judge-run;session=session-judge",
			"judged_actor":     "run=writer-run;session=session-writer",
			"evaluated_head":   strings.Repeat("a", 40),
			"evaluated_digest": digest,
			"workflow":         binding.Workflow,
			"evaluator_node":   binding.EvaluatorNode,
			"graph_sha256":     binding.GraphSHA256,
		})
		if _, err := item.RecordVerdict(ctx, tx, record.Envelope{Kind: item.VerdictRecordKind, CreatedAt: at, Payload: mixedPayload}); err == nil {
			t.Fatalf("expected RecordVerdict rejection when evaluated_head and evaluated_digest are both set")
		}

		// Producer/judge independence check.
		selfOpts := baseOpts
		selfOpts.Actor = selfOpts.JudgedActor
		if _, err := item.CheckJudge(ctx, tx.Reader(), validOut, selfOpts); err == nil {
			t.Fatalf("expected self-judging rejection")
		} else if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "self-judging" {
			t.Fatalf("expected self-judging rejection, got: %v", err)
		}

		// Dangling artifact: locator.
		badArtOut, _ := json.Marshal(item.JudgeOutput{
			EvaluatedDigest: digest,
			Outcome:         "pass",
			Verdicts: []item.JudgeEntry{{
				CriterionID:   "c1",
				CriterionHash: item.CriterionHash(text),
				Verdict:       "done",
				ClaimClass:    item.ClaimVerification,
				Reason:        "checked",
				Evidence:      []string{"artifact:scout/missing"},
			}},
		})
		if _, err := item.CheckJudge(ctx, tx.Reader(), badArtOut, baseOpts); err == nil {
			t.Fatalf("expected dangling artifact locator rejection")
		} else if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "verdict-evidence" {
			t.Fatalf("expected verdict-evidence rejection, got: %v", err)
		}

		// Dangling work: locator.
		badWorkOut, _ := json.Marshal(item.JudgeOutput{
			EvaluatedDigest: digest,
			Outcome:         "pass",
			Verdicts: []item.JudgeEntry{{
				CriterionID:   "c1",
				CriterionHash: item.CriterionHash(text),
				Verdict:       "done",
				ClaimClass:    item.ClaimVerification,
				Reason:        "checked",
				Evidence:      []string{"work:missing.txt"},
			}},
		})
		if _, err := item.CheckJudge(ctx, tx.Reader(), badWorkOut, baseOpts); err == nil {
			t.Fatalf("expected dangling work locator rejection")
		} else if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "verdict-evidence" {
			t.Fatalf("expected verdict-evidence rejection, got: %v", err)
		}

		// RecordJudge persists the verdict with evaluated_digest.
		if _, err := item.RecordJudge(ctx, tx, validOut, baseOpts); err != nil {
			t.Fatalf("RecordJudge with evaluated_digest: %v", err)
		}
		var storedDigest string
		if err := tx.QueryRow(`SELECT json_extract(payload, '$.evaluated_digest') FROM events WHERE kind=? AND object_id='test' ORDER BY seq DESC LIMIT 1`, item.VerdictRecordKind).Scan(&storedDigest); err != nil {
			t.Fatal(err)
		}
		if storedDigest != digest {
			t.Fatalf("stored evaluated_digest = %q, want %q", storedDigest, digest)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
