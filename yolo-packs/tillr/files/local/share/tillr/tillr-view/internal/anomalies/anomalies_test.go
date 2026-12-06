package anomalies

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

var bannedTier1Jargon = regexp.MustCompile(`(?i)\b(pass|dispatch|settling|epistemic_state|unobserved_seam|lane_copy|operator_next)\b`)

func assertPlainEnglish(t *testing.T, a Anomaly) {
	t.Helper()
	if strings.TrimSpace(a.Headline) == "" {
		t.Errorf("anomaly %+v has empty Headline", a)
	}
	if bad := bannedTier1Jargon.FindAllString(a.Headline, -1); len(bad) > 0 {
		t.Errorf("anomaly %s Headline %q contains banned Tier 1 jargon: %v", a.Class, a.Headline, bad)
	}
	if bad := bannedTier1Jargon.FindAllString(a.Detail, -1); len(bad) > 0 {
		t.Errorf("anomaly %s Detail %q contains banned Tier 1 jargon: %v", a.Class, a.Detail, bad)
	}
}

func TestDetectLongRunningFixerBoundaryAndConfig(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	in := Input{
		Now: now,
		ActiveRuns: []ActiveRun{
			// Exactly 30m: must NOT trigger (> 30m).
			{RunID: "run-fixer-at-boundary", ItemID: "fixer-main-1", ItemTitle: "Fix trunk test", StartedAt: now.Add(-30 * time.Minute)},
			// 30m + 1s: MUST trigger.
			{RunID: "run-fixer-over", ItemID: "fixer-main-2", ItemTitle: "Fix build failure", StartedAt: now.Add(-30*time.Minute - time.Second)},
			// Non-fixer running 2h: must NOT trigger.
			{RunID: "run-item-feature-1", ItemID: "item-feature-1", ItemTitle: "Build dashboard", StartedAt: now.Add(-2 * time.Hour)},
		},
	}

	got := Detect(DefaultConfig(), in)
	if len(got) != 1 {
		t.Fatalf("Detect() returned %d anomalies, want 1: %+v", len(got), got)
	}
	a := got[0]
	if a.Class != ClassLongRunningFixer {
		t.Errorf("Class = %q, want %q", a.Class, ClassLongRunningFixer)
	}
	if a.TargetKind != TargetRun || a.TargetID != "run-fixer-over" || a.DeepLink != "/run/run-fixer-over" {
		t.Errorf("deep link = (%q, %q, %q), want (run, run-fixer-over, /run/run-fixer-over)", a.TargetKind, a.TargetID, a.DeepLink)
	}
	if !strings.Contains(a.Headline, "Fix build failure") || !strings.Contains(a.Headline, "30m") {
		t.Errorf("unexpected Headline: %q", a.Headline)
	}
	assertPlainEnglish(t, a)

	// Configurable threshold: 10m flags both fixers.
	cfg := Config{LongRunningFixerThreshold: 10 * time.Minute}
	gotCustom := Detect(cfg, in)
	if len(gotCustom) != 2 {
		t.Fatalf("custom threshold returned %d anomalies, want 2: %+v", len(gotCustom), gotCustom)
	}
}

func TestDetectWheelSpinningBoundary(t *testing.T) {
	in := Input{
		Items: []ItemRecord{
			{
				ItemID:    "item-2-fails",
				ItemTitle: "Two fails only",
				Open:      true,
				Attempts: []Attempt{
					{RunID: "r1", Outcome: "failed"},
					{RunID: "r2", Outcome: "aborted"},
					{RunID: "r3", Outcome: "passed"},
				},
			},
			{
				ItemID:    "item-3-fails",
				ItemTitle: "Flaky migration",
				Open:      true,
				Attempts: []Attempt{
					{RunID: "r1", Outcome: "failed"},
					{RunID: "r2", Outcome: "aborted"},
					{RunID: "r3", Outcome: "failed"},
				},
			},
			{
				ItemID:          "item-closed-many-fails",
				ItemTitle:       "Already closed",
				Open:            false,
				FailedOrAborted: 5,
			},
		},
	}

	got := Detect(DefaultConfig(), in)
	if len(got) != 1 {
		t.Fatalf("Detect() returned %d anomalies, want 1: %+v", len(got), got)
	}
	a := got[0]
	if a.Class != ClassWheelSpinning {
		t.Errorf("Class = %q, want %q", a.Class, ClassWheelSpinning)
	}
	if a.TargetKind != TargetItem || a.TargetID != "item-3-fails" || a.DeepLink != "/item/item-3-fails" {
		t.Errorf("deep link = (%q, %q, %q), want (item, item-3-fails, /item/item-3-fails)", a.TargetKind, a.TargetID, a.DeepLink)
	}
	if !strings.Contains(a.Headline, "Flaky migration") || !strings.Contains(a.Headline, "3 failed attempts") {
		t.Errorf("unexpected Headline: %q", a.Headline)
	}
	assertPlainEnglish(t, a)
}

func TestDetectRetryLoopBoundaryAndStreakReset(t *testing.T) {
	makeRetries := func(n int, base, reason string) []Attempt {
		out := make([]Attempt, n)
		for i := range out {
			out[i] = Attempt{
				RunID:   "run-r",
				Outcome: "failed",
				BaseSHA: base,
				Reason:  reason,
				IsRetry: true,
			}
		}
		return out
	}

	in := Input{
		Items: []ItemRecord{
			{
				ItemID:    "item-4-retries",
				ItemTitle: "Four retries",
				Open:      true,
				Attempts:  makeRetries(4, "abc123", "gate-failed"),
			},
			{
				ItemID:    "item-broken-streak",
				ItemTitle: "Broken streak",
				Open:      true,
				Attempts: append(
					makeRetries(4, "abc123", "gate-failed"),
					Attempt{RunID: "r5", BaseSHA: "def456", Reason: "gate-failed", IsRetry: true},
				),
			},
			{
				ItemID:    "item-5-retries",
				ItemTitle: "Stuck gate retry",
				Open:      true,
				Attempts:  makeRetries(5, "abc123", "gate-failed"),
			},
		},
	}

	got := Detect(Config{WheelSpinningAttempts: 999}, in)
	if len(got) != 1 {
		t.Fatalf("Detect() returned %d anomalies, want 1: %+v", len(got), got)
	}
	a := got[0]
	if a.Class != ClassRetryLoop {
		t.Errorf("Class = %q, want %q", a.Class, ClassRetryLoop)
	}
	if a.TargetKind != TargetItem || a.TargetID != "item-5-retries" || a.DeepLink != "/item/item-5-retries" {
		t.Errorf("deep link = (%q, %q, %q), want (item, item-5-retries, /item/item-5-retries)", a.TargetKind, a.TargetID, a.DeepLink)
	}
	if a.RawReason != "gate-failed" {
		t.Errorf("RawReason = %q, want gate-failed", a.RawReason)
	}
	if !strings.Contains(a.Headline, "Stuck gate retry") || !strings.Contains(a.Headline, "5 times") {
		t.Errorf("unexpected Headline: %q", a.Headline)
	}
	assertPlainEnglish(t, a)
}

func TestDetectPriorityInversionBoundary(t *testing.T) {
	low := PriorityItem{ItemID: "item-low", ItemTitle: "Low priority cleanup", Priority: 10}
	high := PriorityItem{ItemID: "item-high", ItemTitle: "Critical trunk fix", Priority: 1}

	// Only 1 pass with inversion: must NOT trigger.
	onePass := Input{
		PassSnapshots: []PassSnapshot{
			{PassID: "p1", ActiveItems: []PriorityItem{low}, ReadyItems: []PriorityItem{high}},
		},
	}
	if got := Detect(DefaultConfig(), onePass); len(got) != 0 {
		t.Fatalf("1-pass inversion returned %d anomalies, want 0: %+v", len(got), got)
	}

	// 2 passes, but latest pass has no higher-priority ready item: must NOT trigger.
	cleared := Input{
		PassSnapshots: []PassSnapshot{
			{PassID: "p1", ActiveItems: []PriorityItem{low}, ReadyItems: []PriorityItem{high}},
			{PassID: "p2", ActiveItems: []PriorityItem{low}, ReadyItems: nil},
		},
	}
	if got := Detect(DefaultConfig(), cleared); len(got) != 0 {
		t.Fatalf("cleared inversion returned %d anomalies, want 0: %+v", len(got), got)
	}

	// Earlier pass had active item at higher priority (smaller numeric value) than ready
	// item, then deprioritized in the latest pass: only 1 inverted pass, must NOT trigger.
	deprioritized := Input{
		PassSnapshots: []PassSnapshot{
			{PassID: "p1", ActiveItems: []PriorityItem{{ItemID: "item-low", ItemTitle: "Low priority cleanup", Priority: 0}}, ReadyItems: []PriorityItem{high}},
			{PassID: "p2", ActiveItems: []PriorityItem{low}, ReadyItems: []PriorityItem{high}},
		},
	}
	if got := Detect(DefaultConfig(), deprioritized); len(got) != 0 {
		t.Fatalf("deprioritized 1-pass inversion returned %d anomalies, want 0: %+v", len(got), got)
	}

	// 2 consecutive passes with inversion: MUST trigger.
	twoPasses := Input{
		PassSnapshots: []PassSnapshot{
			{PassID: "p1", ActiveItems: []PriorityItem{low}, ReadyItems: []PriorityItem{high}},
			{PassID: "p2", ActiveItems: []PriorityItem{low}, ReadyItems: []PriorityItem{high}},
		},
	}
	got := Detect(DefaultConfig(), twoPasses)
	if len(got) != 1 {
		t.Fatalf("2-pass inversion returned %d anomalies, want 1: %+v", len(got), got)
	}
	a := got[0]
	if a.Class != ClassPriorityInversion {
		t.Errorf("Class = %q, want %q", a.Class, ClassPriorityInversion)
	}
	if a.TargetKind != TargetItem || a.TargetID != "item-low" || a.DeepLink != "/item/item-low" {
		t.Errorf("deep link = (%q, %q, %q), want (item, item-low, /item/item-low)", a.TargetKind, a.TargetID, a.DeepLink)
	}
	if !strings.Contains(a.Headline, "Low priority cleanup") || !strings.Contains(a.Headline, "Critical trunk fix") {
		t.Errorf("unexpected Headline: %q", a.Headline)
	}
	assertPlainEnglish(t, a)
}

func TestDetectUnmappedHoldAndDeterminism(t *testing.T) {
	in := Input{
		RecordedHolds: []RecordedHold{
			{ItemID: "item-known", ItemTitle: "Known hold", Reason: "gate-failed"},
			{ItemID: "item-prefix", ItemTitle: "Prefixed hold", Reason: "node-failed: build"},
			{ItemID: "item-unknown-b", ItemTitle: "Second unknown", Reason: "mystery-reason-b"},
			{ItemID: "item-unknown-a", ItemTitle: "First unknown", Reason: "mystery-reason-a"},
			{ItemID: "item-unknown-a", ItemTitle: "First unknown", Reason: "mystery-reason-a"}, // duplicate
		},
	}

	got1 := Detect(DefaultConfig(), in)
	if len(got1) != 2 {
		t.Fatalf("Detect() returned %d anomalies, want 2: %+v", len(got1), got1)
	}
	if got1[0].ItemID != "item-unknown-a" || got1[1].ItemID != "item-unknown-b" {
		t.Errorf("unexpected deterministic order: %+v", got1)
	}
	for _, a := range got1 {
		if a.Class != ClassUnmappedHold {
			t.Errorf("Class = %q, want %q", a.Class, ClassUnmappedHold)
		}
		if a.TargetKind != TargetItem || a.DeepLink != "/item/"+a.ItemID {
			t.Errorf("unexpected deep link: %+v", a)
		}
		assertPlainEnglish(t, a)
	}

	// Reversed input order must yield identical output.
	inReversed := Input{
		RecordedHolds: []RecordedHold{
			in.RecordedHolds[3],
			in.RecordedHolds[2],
			in.RecordedHolds[1],
			in.RecordedHolds[0],
		},
	}
	got2 := Detect(DefaultConfig(), inReversed)
	if !reflect.DeepEqual(got1, got2) {
		t.Errorf("non-deterministic output:\ngot1=%+v\ngot2=%+v", got1, got2)
	}
}
