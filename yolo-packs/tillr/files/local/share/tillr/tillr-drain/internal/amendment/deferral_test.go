package amendment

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

func TestFormatVerifierAmendmentSectionWithDeferrals(t *testing.T) {
	t.Parallel()
	am := item.Amendment{
		AmendmentID: "amend-item-1-1",
		Seq:         1,
		DesignRunID: "run-design-1",
		Statement: item.AmendmentStatement{
			Reasons: []item.AmendmentReason{{Flaw: "F4", Evidence: "Unbounded reach."}},
			Scope:   []string{"Deliver core gate case only."},
			DeferredCases: []item.AmendmentDeferredCase{
				{Label: "edge-a", Title: "Edge A", CaseText: "Handle edge case A."},
			},
			RemainingFollowup: &item.AmendmentRemaining{
				Label:    "remaining",
				Title:    "Remaining",
				CaseText: "Handle remaining unnamed cases.",
			},
		},
	}
	reps := map[string][]item.CriterionReplacement{
		am.AmendmentID: {
			{CriterionID: "c5", Action: item.AmendActionMove, OldText: "Edge A criterion.", FollowupID: "item-request-edge-a", Reason: "Deferred to edge-a."},
		},
	}
	out := FormatVerifierAmendmentSection([]item.Amendment{am}, reps)
	for _, want := range []string{
		"Deliver core gate case only.",
		"Deferred cases:",
		"edge-a: Handle edge case A.",
		"Remaining followup: remaining (Remaining): Handle remaining unnamed cases.",
		"Deferred-case gap routing",
		`"deferred_gaps"`,
		"c5 (*moved* to item-request-edge-a)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("verifier section missing %q:\n%s", want, out)
		}
	}
}

func TestFormatAmendmentGapsBrief(t *testing.T) {
	t.Parallel()
	out := FormatAmendmentGapsBrief([]item.RecordedAmendmentGap{
		{
			GapID:         "agap-1",
			AmendmentID:   "amend-orig-1",
			ItemID:        "item-orig",
			FollowupID:    "item-followup",
			FollowupLabel: "edge-a",
			Case:          "Edge A still matches trunk.",
			Evidence:      []string{"diff:candidate.diff"},
		},
	})
	if !strings.Contains(out, "Edge A still matches trunk.") || !strings.Contains(out, "item-orig") {
		t.Fatalf("FormatAmendmentGapsBrief = %q", out)
	}
}

func TestReadDeferralSummariesAndOrigins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "item.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	var origID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Handle all cases."),
			Title:       "Handle all cases",
			Destination: item.Destination{To: "last"},
			At:          t0,
		})
		if err != nil {
			return err
		}
		origID = env.ID
		rawStmt, _ := json.Marshal(map[string]any{
			"reasons": []map[string]string{{"flaw": "F4", "evidence": "Deferring."}},
			"scope":   []string{"Core only."},
			"deferred_cases": []map[string]string{
				{"label": "edge-a", "title": "Edge A", "case_text": "Handle edge A."},
			},
			"remaining_followup": map[string]string{
				"label": "remaining", "title": "Remaining", "case_text": "Handle remaining.",
			},
		})
		_, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: origID, DesignRunID: "run-1", Statement: rawStmt, At: t0.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sums, err := ReadDeferralSummariesForItems(r, []string{origID})
		if err != nil {
			return err
		}
		sum := sums[origID]
		if sum == nil || sum.Total != 2 {
			t.Fatalf("summaries = %+v", sums)
		}
		fid := sum.Cases[0].FollowupID
		origs, err := ReadDeferralOriginsForItems(r, []string{fid})
		if err != nil {
			return err
		}
		if origs[fid] == nil || origs[fid].OriginItemID != origID {
			t.Fatalf("origins = %+v", origs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
