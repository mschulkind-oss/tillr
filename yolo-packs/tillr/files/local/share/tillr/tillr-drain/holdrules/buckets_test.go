package holdrules

import (
	"slices"
	"testing"
)

// allEvidence is one non-empty proof of every kind, the strongest a caller can pass.
var allEvidence = []Evidence{
	{EvidenceRecordedWait, "q-1"},
	{EvidenceConflictQuestion, "q-1"},
	{EvidenceIndexedQuestion, "q-1"},
	{EvidenceCondition, "c-1"},
}

// Section 13.5 of docs/design/escalation-ladder.md assigns each of the 174 rows one bucket
// and one next mover; these totals pin that assignment so a changed row shows up here.
func TestBucketAndMoverTotalsMatchSection13_5(t *testing.T) {
	buckets := map[Bucket]int{}
	movers := map[NextMover]int{}
	for _, rule := range Rules {
		buckets[rule.Bucket]++
		movers[rule.NextMover]++
	}
	wantBuckets := map[Bucket]int{BucketReady: 15, BucketWaiting: 47, BucketDeferred: 5, BucketNeedsOwner: 4, BucketFaulted: 103}
	wantMovers := map[NextMover]int{MoverDrain: 105, MoverMechanic: 61, MoverOwner: 8}
	for b, want := range wantBuckets {
		if buckets[b] != want {
			t.Errorf("bucket %s: %d rows, want %d", b, buckets[b], want)
		}
	}
	for m, want := range wantMovers {
		if movers[m] != want {
			t.Errorf("next mover %s: %d rows, want %d", m, movers[m], want)
		}
	}
	if len(Rules) != 174 {
		t.Errorf("Rules has %d rows, want 174", len(Rules))
	}
}

// Every canonical Rules key declares one bucket and one next mover from the closed sets,
// and Unknown is faulted with mechanic as next mover.
func TestEveryCanonicalRuleDeclaresOneBucketAndOneMover(t *testing.T) {
	if problems := NeedsOwnerProblems(Rules); len(problems) > 0 {
		t.Fatalf("hold rules fail the bucket contract:\n%v", problems)
	}
	for reason, rule := range Rules {
		if !slices.Contains(Buckets, rule.Bucket) || !slices.Contains(NextMovers, rule.NextMover) {
			t.Errorf("%q: bucket %q, next mover %q", reason, rule.Bucket, rule.NextMover)
		}
	}
	if Unknown.Bucket != BucketFaulted || Unknown.NextMover != MoverMechanic {
		t.Errorf("Unknown is %s/%s, want faulted/mechanic", Unknown.Bucket, Unknown.NextMover)
	}
}

// Needs-owner is exactly the closed allowlist: no row outside it, and every allowlisted
// reason is marked needs-owner.
func TestNeedsOwnerRowsAreExactlyTheAllowlist(t *testing.T) {
	var got []string
	for reason, rule := range Rules {
		if rule.Bucket == BucketNeedsOwner {
			got = append(got, reason)
		}
	}
	slices.Sort(got)
	want := slices.Clone(NeedsOwnerReasons)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("needs-owner rows %v, want the allowlist %v", got, want)
	}
	if !slices.Equal(want, []string{"condition-wait", "question-blocked", "question-blocked-external", "question-open"}) {
		t.Fatalf("allowlist %v is not the section 13.5 list", want)
	}
}

// Negative controls: the contract check must reject an unlisted needs-owner row, an
// allowlisted reason that lost its mark, and a row with no bucket or an unknown mover.
func TestNeedsOwnerContractRejectsUnverifiedMappings(t *testing.T) {
	withRule := func(reason string, edit func(*Rule)) map[string]Rule {
		rules := map[string]Rule{}
		for k, v := range Rules {
			rules[k] = v
		}
		r := rules[reason]
		edit(&r)
		rules[reason] = r
		return rules
	}
	cases := []struct {
		name  string
		rules map[string]Rule
		want  string
	}{
		{"unlisted needs-owner", withRule("icebox", func(r *Rule) { r.Bucket = BucketNeedsOwner }), "icebox: needs-owner is not on the closed allowlist"},
		{"allowlisted reason unmarked", withRule("question-open", func(r *Rule) { r.Bucket = BucketFaulted }), "question-open: on the needs-owner allowlist but not marked needs-owner"},
		{"empty bucket", withRule("ready", func(r *Rule) { r.Bucket = "" }), "ready: bucket  is not one of the five buckets"},
		{"unknown mover", withRule("ready", func(r *Rule) { r.NextMover = "worker" }), "ready: next mover worker is not drain, owner or mechanic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems := NeedsOwnerProblems(tc.rules)
			if !slices.Contains(problems, tc.want) {
				t.Fatalf("problems %v do not include %q", problems, tc.want)
			}
		})
	}
}

// Missing, empty, or wrong-kind evidence gives faulted with mechanic for every allowlisted reason.
func TestClassifyNeedsOwnerRequiresAcceptedEvidence(t *testing.T) {
	questionKinds := []EvidenceKind{EvidenceRecordedWait, EvidenceConflictQuestion, EvidenceIndexedQuestion}
	for _, reason := range []string{"question-open", "question-blocked", "question-blocked-external"} {
		for _, kind := range questionKinds {
			if b, m := Classify(reason, []Evidence{{kind, "q-1"}}); b != BucketNeedsOwner || m != MoverOwner {
				t.Errorf("%s with %s: %s/%s, want needs-owner/owner", reason, kind, b, m)
			}
		}
		for name, ev := range map[string][]Evidence{
			"none":       nil,
			"empty":      {{EvidenceRecordedWait, ""}},
			"blank":      {{EvidenceConflictQuestion, "   "}},
			"wrong kind": {{EvidenceCondition, "c-1"}},
		} {
			if b, m := Classify(reason, ev); b != BucketFaulted || m != MoverMechanic {
				t.Errorf("%s with %s evidence: %s/%s, want faulted/mechanic", reason, name, b, m)
			}
		}
	}
	if b, m := Classify("condition-wait", []Evidence{{EvidenceCondition, "c-1"}}); b != BucketNeedsOwner || m != MoverOwner {
		t.Errorf("condition-wait with condition evidence: %s/%s, want needs-owner/owner", b, m)
	}
	for name, ev := range map[string][]Evidence{
		"none":       nil,
		"empty":      {{EvidenceCondition, ""}},
		"wrong kind": {{EvidenceRecordedWait, "q-1"}, {EvidenceIndexedQuestion, "q-1"}},
	} {
		if b, m := Classify("condition-wait", ev); b != BucketFaulted || m != MoverMechanic {
			t.Errorf("condition-wait with %s evidence: %s/%s, want faulted/mechanic", name, b, m)
		}
	}
	// A detail suffix on an allowlisted reason resolves to its row and needs the same evidence.
	if b, _ := Classify("condition-wait: cert expiry", nil); b != BucketFaulted {
		t.Errorf("suffixed condition-wait without evidence: %s, want faulted", b)
	}
	if b, _ := Classify("condition-wait: cert expiry", []Evidence{{EvidenceCondition, "c-1"}}); b != BucketNeedsOwner {
		t.Errorf("suffixed condition-wait with evidence: %s, want needs-owner", b)
	}
}

// Evidence never promotes a reason outside the allowlist, and an unrecognized reason stays
// faulted with mechanic even with every kind of evidence.
func TestClassifyEvidenceNeverPromotesOtherReasons(t *testing.T) {
	for reason, rule := range Rules {
		if slices.Contains(NeedsOwnerReasons, reason) {
			continue
		}
		if b, m := Classify(reason, allEvidence); b != rule.Bucket || m != rule.NextMover {
			t.Errorf("%q with all evidence: %s/%s, want its row %s/%s", reason, b, m, rule.Bucket, rule.NextMover)
		}
	}
	if b, m := Classify("no-such-reason", allEvidence); b != BucketFaulted || m != MoverMechanic {
		t.Errorf("unrecognized reason: %s/%s, want faulted/mechanic", b, m)
	}
}

// Spot checks that the design's assignment reached the rows, one per bucket and mover.
func TestRepresentativeRowsCarryTheirBucket(t *testing.T) {
	cases := map[string][2]any{
		"ready":            {BucketReady, MoverDrain},
		"capacity":         {BucketWaiting, MoverDrain},
		"blocked":          {BucketWaiting, MoverDrain},
		"not-due":          {BucketDeferred, MoverDrain},
		"icebox":           {BucketDeferred, MoverOwner},
		"question-removed": {BucketFaulted, MoverMechanic},
		"dependency-cycle": {BucketFaulted, MoverDrain},
		"gate-no-verdict":  {BucketFaulted, MoverDrain},
		"obstacle-access":  {BucketFaulted, MoverMechanic},
		"question-open":    {BucketNeedsOwner, MoverOwner},
	}
	for reason, want := range cases {
		rule, ok := Rules[reason]
		if !ok {
			t.Fatalf("no row for %q", reason)
		}
		if rule.Bucket != want[0] || rule.NextMover != want[1] {
			t.Errorf("%q: %s/%s, want %v/%v", reason, rule.Bucket, rule.NextMover, want[0], want[1])
		}
	}
}
