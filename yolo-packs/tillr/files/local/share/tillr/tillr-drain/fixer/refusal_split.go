package fixer

import (
	"slices"
	"strings"
)

// RefusalSplitCase classifies a trunk fixer's gate refusal under D-TFS2.
type RefusalSplitCase string

const (
	RefusalSplitNone                RefusalSplitCase = ""
	RefusalSplitPreExisting         RefusalSplitCase = "pre-existing"
	RefusalSplitUnpinnableNarrowed  RefusalSplitCase = "unpinnable-narrowed"
	RefusalSplitCandidateRegression RefusalSplitCase = "candidate-regression"
	RefusalSplitDisjointSwapS11     RefusalSplitCase = "disjoint-swap-s11"
)

// RefusalSplitInput is the pure input to ClassifyFixerRefusal.
type RefusalSplitInput struct {
	// TOwn are the checks/tests assigned to this fixer.
	TOwn []string
	// TOwnPassed reports whether T_own passed on the candidate (e.g., Phase 1 passed
	// and none of TRef overlaps TOwn).
	TOwnPassed bool
	// TRef are the failing checks/tests named by the current gate refusal.
	TRef []string
	// NewCasesOnTip maps each case in T_new = TRef \ TOwn to true if it is confirmed
	// red on current_tip (via focused tip replay or an open fixer-main-* item), or
	// false if it passed on current_tip. Cases absent from NewCasesOnTip are unknown.
	NewCasesOnTip map[string]bool
	// PriorRefusalCases are the failing cases from the previous RefusalGate on this fixer.
	PriorRefusalCases []string
	// PinnedScopes is the GroupFailureScopes result when an unpinnable whole-suite
	// refusal pins cleanly to concrete named tests.
	PinnedScopes []FailureScope
}

// RefusalSplitDecision is the classification result from ClassifyFixerRefusal.
type RefusalSplitDecision struct {
	Case     RefusalSplitCase
	NewCases []string       // T_new = TRef \ TOwn
	Scopes   []FailureScope // Populated for Case 2 (unpinnable-narrowed)
}

// HasNamedGoTests reports whether checks contains at least one concrete
// go-test:<module>:<pkg>:<TestName> selector.
func HasNamedGoTests(checks []string) bool {
	for _, id := range checks {
		if _, ok := ParseGoTestSelector(id); ok {
			return true
		}
	}
	return false
}

// SubtractOwnChecks returns T_new = T_ref \ T_own, preserving order and deduplicating.
func SubtractOwnChecks(tRef, tOwn []string, root string, declID func(kind, label, root string) string) []string {
	if len(tRef) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(tRef))
	var out []string
	for _, id := range tRef {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		overlapsOwn := false
		for _, own := range tOwn {
			own = strings.TrimSpace(own)
			if own == "" {
				continue
			}
			if id == own || FixerCheckOverlaps(id, own, root, declID) {
				overlapsOwn = true
				break
			}
		}
		if !overlapsOwn {
			out = append(out, id)
		}
	}
	return out
}

// IsDisjointSwapS11 reports whether prevCases and curCases are both non-empty and
// completely disjoint (no overlapping checks or test selectors).
func IsDisjointSwapS11(prevCases, curCases []string) bool {
	if len(prevCases) == 0 || len(curCases) == 0 {
		return false
	}
	for _, cur := range curCases {
		cur = strings.TrimSpace(cur)
		if cur == "" {
			continue
		}
		for _, prev := range prevCases {
			prev = strings.TrimSpace(prev)
			if prev == "" {
				continue
			}
			if cur == prev || FixerCheckOverlaps(cur, prev, "", nil) {
				return false
			}
		}
	}
	return true
}

func scopesAllPinnedGoTests(scopes []FailureScope) bool {
	if len(scopes) == 0 {
		return false
	}
	for _, sc := range scopes {
		if len(sc.Checks) == 0 {
			return false
		}
		for _, ch := range sc.Checks {
			if _, ok := ParseGoTestSelector(ch); !ok {
				return false
			}
		}
	}
	return true
}

// ClassifyFixerRefusal classifies a trunk fixer's gate refusal into one of the four
// mutually exclusive D-TFS2 cases:
//  1. Pre-existing trunk failure (T_own passed, every case in T_new is confirmed red on current_tip)
//  2. Unpinnable-to-pinnable narrowing (T_own has no named Go tests, refusal pins to >= 2 scopes)
//  4. Non-converging disjoint swap S11 (consecutive gate refusals with disjoint non-empty failing sets,
//     not resolved by Cases 1-2)
//  3. Candidate-introduced regression (any T_new passes on current_tip or is not resolved above)
func ClassifyFixerRefusal(in RefusalSplitInput, root string, declID func(kind, label, root string) string) RefusalSplitDecision {
	// Case 2: Unpinnable-to-pinnable narrowing across two or more packages or failure signatures.
	if !HasNamedGoTests(in.TOwn) && len(in.PinnedScopes) >= 2 && scopesAllPinnedGoTests(in.PinnedScopes) {
		return RefusalSplitDecision{
			Case:   RefusalSplitUnpinnableNarrowed,
			Scopes: slices.Clone(in.PinnedScopes),
		}
	}

	tNew := SubtractOwnChecks(in.TRef, in.TOwn, root, declID)
	if len(tNew) == 0 {
		if IsDisjointSwapS11(in.PriorRefusalCases, in.TRef) {
			return RefusalSplitDecision{Case: RefusalSplitDisjointSwapS11}
		}
		return RefusalSplitDecision{Case: RefusalSplitNone}
	}

	// Case 1: T_own passed on the candidate, and every case in T_new is confirmed red on current_tip.
	if in.TOwnPassed && len(tNew) == len(in.TRef) {
		allRedOnTip := true
		for _, c := range tNew {
			if red, known := in.NewCasesOnTip[c]; !known || !red {
				allRedOnTip = false
				break
			}
		}
		if allRedOnTip {
			return RefusalSplitDecision{
				Case:     RefusalSplitPreExisting,
				NewCases: tNew,
			}
		}
	}

	// Case 4: S11 non-converging disjoint swap when not resolved by Cases 1-2.
	if IsDisjointSwapS11(in.PriorRefusalCases, in.TRef) {
		return RefusalSplitDecision{
			Case:     RefusalSplitDisjointSwapS11,
			NewCases: tNew,
		}
	}

	// Case 3: Candidate-introduced regression (or unconfirmed tip status).
	return RefusalSplitDecision{
		Case:     RefusalSplitCandidateRegression,
		NewCases: tNew,
	}
}
