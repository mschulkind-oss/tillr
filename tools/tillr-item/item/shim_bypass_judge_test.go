package item_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestJudgeShimBypassReview(t *testing.T) {
	head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	done := item.JudgeEntry{CriterionID: "c1", CriterionHash: item.CriterionHash("criterion"), Verdict: "done", ClaimClass: item.ClaimVerification, Reason: "met", Evidence: []string{"a.go:1"}}
	rec := []item.RecordedShimBypass{{Tool: "go", Rule: "whole-suite"}}
	just := item.ShimBypassReview{Tool: "go", Rule: "whole-suite", Disposition: item.ShimBypassJustified, Note: "needed: shard runner was broken"}
	cases := []struct {
		name    string
		outcome string
		rec     []item.RecordedShimBypass
		review  []item.ShimBypassReview
		rule    string
	}{
		{"zero bypass pass", "pass", nil, nil, ""},
		{"justified and acknowledged", "pass", rec, []item.ShimBypassReview{just}, ""},
		{"unacknowledged pass refused", "pass", rec, nil, "shim-bypass-review"},
		{"unjustified pass refused", "pass", rec, []item.ShimBypassReview{{Tool: "go", Rule: "whole-suite", Disposition: item.ShimBypassUnjustified, Note: "hides a bug"}}, "shim-bypass-review"},
		{"blank note refused", "pass", rec, []item.ShimBypassReview{{Tool: "go", Rule: "whole-suite", Disposition: item.ShimBypassJustified, Note: " "}}, "shim-bypass-review"},
		{"other bypass acknowledged only", "pass", rec, []item.ShimBypassReview{{Tool: "git", Rule: "push", Disposition: item.ShimBypassJustified, Note: "n"}}, "shim-bypass-review"},
		{"bad disposition refused", "pass", nil, []item.ShimBypassReview{{Tool: "go", Rule: "x", Disposition: "maybe", Note: "n"}}, "shim-bypass-review"},
		{"fail unaffected", "fail", rec, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reviewFixture(t, defaultGraph, []string{item.ClaimVerification}, func(r *store.Reader) {
				entry := done
				if tc.outcome == "fail" {
					entry.Verdict = "not-done"
					entry.Findings = item.VerdictFindings{{Kind: "gap", Case: "c", Paths: []string{"file:a.go"}}}
				}
				out := item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: tc.outcome, Verdicts: []item.JudgeEntry{entry}, Examined: &item.VerdictExamined{Whole: true}, ShimBypassReview: tc.review}
				raw, _ := json.Marshal(out)
				opts := reviewOptions(t, r, head, tree, nil)
				opts.RecordedShimBypasses = tc.rec
				_, err := item.CheckJudge(context.Background(), r, raw, opts)
				if tc.rule == "" {
					if err != nil {
						t.Fatalf("refused: %v", err)
					}
					return
				}
				if rj, ok := item.RejectionOf(err); !ok || rj.Rule != tc.rule {
					t.Fatalf("want rule %q, got %v", tc.rule, err)
				}
			})
		})
	}
}
