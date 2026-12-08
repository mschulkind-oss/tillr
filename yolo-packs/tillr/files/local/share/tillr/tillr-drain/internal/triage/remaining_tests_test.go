package triage

import (
	"reflect"
	"testing"
)

func TestParseRemainingTests(t *testing.T) {
	t.Run("nil_when_absent_or_empty", func(t *testing.T) {
		for _, report := range []string{
			"",
			"All tests passed.\nRESULT: done\n",
			"REMAINING-TESTS:\n\nRESULT: done\n",
			"REMAINING-TESTS: none\nRESULT: done\n",
			"REMAINING-TESTS:\n- (none)\nRESULT: done\n",
		} {
			if got := ParseRemainingTests(report); got != nil {
				t.Fatalf("ParseRemainingTests(%q) = %#v, want nil", report, got)
			}
		}
	})

	t.Run("parses_all_canonical_statuses", func(t *testing.T) {
		report := `Fixed TestAlpha.

REMAINING-TESTS:
- TestBeta (still-failing): fails on race detector in pkg/foo_test.go:42
- ` + "`TestGamma`" + ` [` + "`already-passing`" + `] — passed on base commit abc123
* TestDelta: moved — renamed to TestDeltaV2 in commit def456
1. TestEpsilon | other-cause | requires external binary not in sandbox

RESULT: done
`
		got := ParseRemainingTests(report)
		want := []RemainingTest{
			{
				Test:     "TestBeta",
				Status:   RemainingStatusStillFailing,
				Evidence: "fails on race detector in pkg/foo_test.go:42",
				Raw:      "TestBeta (still-failing): fails on race detector in pkg/foo_test.go:42",
			},
			{
				Test:     "TestGamma",
				Status:   RemainingStatusAlreadyPassing,
				Evidence: "passed on base commit abc123",
				Raw:      "`TestGamma` [`already-passing`] — passed on base commit abc123",
			},
			{
				Test:     "TestDelta",
				Status:   RemainingStatusMoved,
				Evidence: "renamed to TestDeltaV2 in commit def456",
				Raw:      "TestDelta: moved — renamed to TestDeltaV2 in commit def456",
			},
			{
				Test:     "TestEpsilon",
				Status:   RemainingStatusOtherCause,
				Evidence: "requires external binary not in sandbox",
				Raw:      "TestEpsilon | other-cause | requires external binary not in sandbox",
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ParseRemainingTests() = %#v\nwant %#v", got, want)
		}
	})

	t.Run("heading_form_and_summary", func(t *testing.T) {
		report := "### REMAINING-TESTS:\n- TestOne (still-failing): timeout at 60s\n\n## Next\nignored\n"
		got := ParseRemainingTests(report)
		if len(got) != 1 || got[0].Test != "TestOne" || got[0].Status != RemainingStatusStillFailing {
			t.Fatalf("got %#v", got)
		}
		if sum := FormatRemainingTestsSummary(got); sum != "TestOne (still-failing)" {
			t.Fatalf("FormatRemainingTestsSummary = %q", sum)
		}
	})
}
