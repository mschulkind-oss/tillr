package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// effectivePinVerdict applies the build-attempt scope gate before the retry origin check
// (D-ISD1, D-ISD3). An out-of-scope spec is exempt whatever its available retry holds, so it
// returns without any lookup. An in-scope spec with an available retry and an empty origin is an
// error, returned before any lookup or change.
func TestEffectivePinVerdictScopeGateBeforeRetryOrigin(t *testing.T) {
	ctx := context.Background()
	// A zero LaneStager has no root or store, so any pin lookup would fail: a verdict or error
	// that returns here came from the gate or the origin check alone.
	s := &LaneStager{}
	retry := &RetryCandidate{RunID: "run-x", Available: true}

	outOfScope := map[string]StageSpec{
		"raised conflict":    {ItemID: "item-a", BlockConflict: &item.Conflict{}, RetryCandidate: retry},
		"left_undone":        {ItemID: "item-a", LeftUndone: []item.LeftUndoneEntry{{}}, RetryCandidate: retry},
		"explicit exemption": {ItemID: "item-a", PinVerdict: PinVerdict{Kind: PinVerdictExempt}, RetryCandidate: retry},
	}
	for name, spec := range outOfScope {
		v, err := s.effectivePinVerdict(ctx, spec)
		if err != nil {
			t.Fatalf("%s: effectivePinVerdict returned %v, want no error", name, err)
		}
		if v.Kind != PinVerdictExempt {
			t.Fatalf("%s: verdict = %v, want PinVerdictExempt", name, v.Kind)
		}
	}

	inScope := StageSpec{ItemID: "item-a", RetryCandidate: retry}
	_, err := s.effectivePinVerdict(ctx, inScope)
	if err == nil {
		t.Fatal("in-scope available retry with empty origin returned no error")
	}
	if !strings.Contains(err.Error(), "no origin") {
		t.Fatalf("in-scope error = %v, want the empty-origin refusal", err)
	}
}
