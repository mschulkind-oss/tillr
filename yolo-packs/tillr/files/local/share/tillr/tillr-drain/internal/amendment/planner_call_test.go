package amendment

import (
	"errors"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestParsePlannerFlawCall(t *testing.T) {
	t.Parallel()
	t.Run("valid-multiple", func(t *testing.T) {
		raw := []byte(`{"flaws":[{"flaw":"F3","quote":"the count is 3","evidence":"the tree has 4"},{"flaw":"F1","quote":"","evidence":"design owns docs/"}]}`)
		got, err := ParsePlannerFlawCall(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got.Flaws) != 2 {
			t.Fatalf("got %d flaws, want 2", len(got.Flaws))
		}
		ids := got.FlawIDs()
		if len(ids) != 2 || ids[0] != "F1" || ids[1] != "F3" {
			t.Fatalf("FlawIDs = %v, want [F1 F3]", ids)
		}
		ev := got.FormatEvidence()
		if !strings.Contains(ev, `[F3] "the count is 3": the tree has 4`) || !strings.Contains(ev, `[F1]: design owns docs/`) {
			t.Fatalf("unexpected formatted evidence: %q", ev)
		}
	})

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"empty-list", `{"flaws":[]}`},
		{"unknown-flaw", `{"flaws":[{"flaw":"F99","quote":"x","evidence":"y"}]}`},
		{"missing-evidence", `{"flaws":[{"flaw":"F2","quote":"x","evidence":"  "}]}`},
		{"unknown-field", `{"flaws":[{"flaw":"F1","quote":"x","evidence":"y"}],"extra":1}`},
		{"invalid-json", `{not json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePlannerFlawCall([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var flawErr PlannerFlawCallError
			if !errors.As(err, &flawErr) {
				t.Fatalf("expected PlannerFlawCallError, got %T: %v", err, err)
			}
		})
	}
}

func TestAmendmentAltersPlan(t *testing.T) {
	t.Parallel()
	readingsOnly := item.AmendmentStatement{
		Reasons:  []item.AmendmentReason{{Flaw: "F3", Evidence: "ev"}},
		Readings: []item.AmendmentReading{{Quote: "q", Reading: "r"}},
		Criteria: map[string]item.AmendmentCriterion{
			"c5": {Action: item.AmendActionKeep},
		},
	}
	if AmendmentAltersPlan(readingsOnly) {
		t.Fatal("readings-only amendment with keep criteria should not alter plan")
	}

	withScope := readingsOnly
	withScope.Scope = []string{"narrow scope"}
	if !AmendmentAltersPlan(withScope) {
		t.Fatal("amendment with non-empty Scope should alter plan")
	}

	withReplace := readingsOnly
	withReplace.Criteria = map[string]item.AmendmentCriterion{
		"c5": {Action: item.AmendActionReplace, NewText: "new", Reason: "F3"},
	}
	if !AmendmentAltersPlan(withReplace) {
		t.Fatal("amendment replacing a criterion should alter plan")
	}

	withMove := readingsOnly
	withMove.Criteria = map[string]item.AmendmentCriterion{
		"c5": {Action: item.AmendActionMove, Followup: "defer-a", Reason: "F5"},
	}
	if !AmendmentAltersPlan(withMove) {
		t.Fatal("amendment moving a criterion should alter plan")
	}

	withDefer := readingsOnly
	withDefer.DeferredCases = []item.AmendmentDeferredCase{{Label: "d1", CaseText: "case"}}
	if !AmendmentAltersPlan(withDefer) {
		t.Fatal("amendment with deferred cases should alter plan")
	}
}
