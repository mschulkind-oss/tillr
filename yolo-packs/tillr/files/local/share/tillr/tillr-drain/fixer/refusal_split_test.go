package fixer

import (
	"slices"
	"testing"
)

func TestClassifyFixerRefusal(t *testing.T) {
	testA := "go-test:tools/tillr-drain:./drain:TestA"
	testB := "go-test:tools/tillr-drain:./drain:TestB"
	testC := "go-test:tools/tillr-drain:./fixer:TestC"
	testD := "go-test:tools/tillr-drain:./fixer:TestD"

	t.Run("Case 1: pre-existing trunk failure splits T_new when T_own passed and T_new red on tip", func(t *testing.T) {
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:          []string{testA},
			TOwnPassed:    true,
			TRef:          []string{testB, testC},
			NewCasesOnTip: map[string]bool{testB: true, testC: true},
		}, "", nil)
		if got.Case != RefusalSplitPreExisting {
			t.Fatalf("Case = %q, want %q", got.Case, RefusalSplitPreExisting)
		}
		if !slices.Equal(got.NewCases, []string{testB, testC}) {
			t.Fatalf("NewCases = %v, want [%s %s]", got.NewCases, testB, testC)
		}
	})

	t.Run("Case 1 precedence over S11 when T_new is confirmed red on tip", func(t *testing.T) {
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:              []string{testA},
			TOwnPassed:        true,
			TRef:              []string{testC},
			NewCasesOnTip:     map[string]bool{testC: true},
			PriorRefusalCases: []string{testB},
		}, "", nil)
		if got.Case != RefusalSplitPreExisting {
			t.Fatalf("Case = %q, want %q (Case 1 takes precedence over Case 4)", got.Case, RefusalSplitPreExisting)
		}
	})

	t.Run("Case 2: unpinnable whole-suite fixer narrows to >= 2 scopes across packages or signatures", func(t *testing.T) {
		scopes := GroupFailureScopes([]FailureInput{
			{CheckID: testA, LogText: "a_test.go:10: boom"},
			{CheckID: testC, LogText: "c_test.go:20: boom"},
		})
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:         []string{"go-test-tillr-drain"},
			TOwnPassed:   false,
			TRef:         []string{testA, testC},
			PinnedScopes: scopes,
		}, "", nil)
		if got.Case != RefusalSplitUnpinnableNarrowed {
			t.Fatalf("Case = %q, want %q", got.Case, RefusalSplitUnpinnableNarrowed)
		}
		if len(got.Scopes) != 2 {
			t.Fatalf("len(Scopes) = %d, want 2", len(got.Scopes))
		}
	})

	t.Run("Case 2 does not fire for single scope or already-scoped fixer", func(t *testing.T) {
		singleScope := GroupFailureScopes([]FailureInput{
			{CheckID: testA, LogText: "shared_test.go:10: boom"},
			{CheckID: testB, LogText: "shared_test.go:10: boom"},
		})
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:         []string{"go-test-tillr-drain"},
			TRef:         []string{testA, testB},
			PinnedScopes: singleScope,
		}, "", nil)
		if got.Case == RefusalSplitUnpinnableNarrowed {
			t.Fatalf("single scope must not trigger Case 2: %+v", got)
		}

		twoScopes := GroupFailureScopes([]FailureInput{
			{CheckID: testA, LogText: "a_test.go:10: boom"},
			{CheckID: testC, LogText: "c_test.go:20: boom"},
		})
		gotScoped := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:          []string{testA},
			TOwnPassed:    true,
			TRef:          []string{testC},
			NewCasesOnTip: map[string]bool{testC: false},
			PinnedScopes:  twoScopes,
		}, "", nil)
		if gotScoped.Case != RefusalSplitCandidateRegression {
			t.Fatalf("scoped fixer Case = %q, want %q", gotScoped.Case, RefusalSplitCandidateRegression)
		}
	})

	t.Run("Case 3: candidate-introduced regression when any T_new passes on tip", func(t *testing.T) {
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:          []string{testA},
			TOwnPassed:    true,
			TRef:          []string{testB, testC},
			NewCasesOnTip: map[string]bool{testB: true, testC: false},
		}, "", nil)
		if got.Case != RefusalSplitCandidateRegression {
			t.Fatalf("Case = %q, want %q", got.Case, RefusalSplitCandidateRegression)
		}
	})

	t.Run("Case 3: unknown tip status does not split", func(t *testing.T) {
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:          []string{testA},
			TOwnPassed:    true,
			TRef:          []string{testB},
			NewCasesOnTip: map[string]bool{},
		}, "", nil)
		if got.Case != RefusalSplitCandidateRegression {
			t.Fatalf("Case = %q, want %q", got.Case, RefusalSplitCandidateRegression)
		}
	})

	t.Run("Case 4: S11 disjoint swap when consecutive refusals have disjoint failing sets", func(t *testing.T) {
		got := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:              []string{testA},
			TOwnPassed:        true,
			TRef:              []string{testC},
			NewCasesOnTip:     map[string]bool{testC: false},
			PriorRefusalCases: []string{testB},
		}, "", nil)
		if got.Case != RefusalSplitDisjointSwapS11 {
			t.Fatalf("Case = %q, want %q", got.Case, RefusalSplitDisjointSwapS11)
		}

		// Overlapping prior and current is not S11.
		notS11 := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:              []string{testA},
			TOwnPassed:        true,
			TRef:              []string{testC, testD},
			NewCasesOnTip:     map[string]bool{testC: false, testD: false},
			PriorRefusalCases: []string{testB, testC},
		}, "", nil)
		if notS11.Case != RefusalSplitCandidateRegression {
			t.Fatalf("overlapping Case = %q, want %q", notS11.Case, RefusalSplitCandidateRegression)
		}
	})

	t.Run("no new cases returns RefusalSplitNone unless S11 within T_own", func(t *testing.T) {
		none := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:       []string{testA},
			TOwnPassed: false,
			TRef:       []string{testA},
		}, "", nil)
		if none.Case != RefusalSplitNone {
			t.Fatalf("Case = %q, want %q", none.Case, RefusalSplitNone)
		}

		s11Own := ClassifyFixerRefusal(RefusalSplitInput{
			TOwn:              []string{testA, testB},
			TOwnPassed:        false,
			TRef:              []string{testB},
			PriorRefusalCases: []string{testA},
		}, "", nil)
		if s11Own.Case != RefusalSplitDisjointSwapS11 {
			t.Fatalf("Case = %q, want %q", s11Own.Case, RefusalSplitDisjointSwapS11)
		}
	})
}
