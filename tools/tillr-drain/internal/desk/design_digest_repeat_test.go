package desk

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

// A design run whose ending repeats an earlier unanswered ending at the same input digest is
// held once; the hold names that earlier run.
func TestDesignDigestRepeatHoldsSameDigest(t *testing.T) {
	marks := []DesignUnanswered{
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-1", InputDigest: "d1"},
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-2", InputDigest: "d1"},
	}
	prior, repeat := DesignDigestRepeatOf(marks, "item-a")
	if !repeat || prior != "run-1" {
		t.Fatalf("same digest = (%q, %v), want (run-1, true)", prior, repeat)
	}
}

// A changed digest (input change, or a design retry bumping the generation) releases the hold.
func TestDesignDigestRepeatReleasesOnChangedDigest(t *testing.T) {
	marks := []DesignUnanswered{
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-1", InputDigest: "d1"},
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-2", InputDigest: "d2"},
	}
	if prior, repeat := DesignDigestRepeatOf(marks, "item-a"); repeat {
		t.Fatalf("changed digest held on %q, want dispatch", prior)
	}
}

// Legacy marks without an input digest never repeat, so they never hold.
func TestDesignDigestRepeatIgnoresLegacyEmptyDigest(t *testing.T) {
	marks := []DesignUnanswered{
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-1"},
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-2"},
	}
	if _, repeat := DesignDigestRepeatOf(marks, "item-a"); repeat {
		t.Fatal("legacy empty digest held, want dispatch")
	}
}

// A single mark, or marks of another item, never hold.
func TestDesignDigestRepeatNeedsEarlierSameItemMark(t *testing.T) {
	single := []DesignUnanswered{{ItemID: "item-a", ConflictID: "c1", RunID: "run-1", InputDigest: "d1"}}
	if _, repeat := DesignDigestRepeatOf(single, "item-a"); repeat {
		t.Fatal("single mark held")
	}
	other := []DesignUnanswered{
		{ItemID: "item-b", ConflictID: "c1", RunID: "run-1", InputDigest: "d1"},
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-2", InputDigest: "d1"},
	}
	if _, repeat := DesignDigestRepeatOf(other, "item-a"); repeat {
		t.Fatal("another item's mark held item-a")
	}
}

// Interrupted, transport-error, and warm-contradiction endings write no repeat: they change the
// digest (contradiction key) or leave no mark, so the hold does not fire on them.
func TestDesignDigestRepeatPreservesWarmContradictionDispatch(t *testing.T) {
	marks := []DesignUnanswered{
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-1", Cause: DesignCauseAnswerContradiction, Key: "k1", InputDigest: "d1"},
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-2", Cause: DesignCauseAnswerContradiction, Key: "k2", InputDigest: "d2"},
	}
	if _, repeat := DesignDigestRepeatOf(marks, "item-a"); repeat {
		t.Fatal("changed contradiction key held, want warm continuation")
	}
}

// The dispatch hold releases once a drain.retry.design generates a new design run after the
// latest unanswered mark, and holds again on unchanged inputs afterwards.
func TestDesignDigestHoldReleasesOnDesignRetry(t *testing.T) {
	marks := []DesignUnanswered{
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-1", InputDigest: "d1", seq: 10},
		{ItemID: "item-a", ConflictID: "c1", RunID: "run-2", InputDigest: "d1", seq: 20},
	}
	if prior, held := DesignDigestHoldOf(marks, nil, "item-a"); !held || prior != "run-1" {
		t.Fatalf("unchanged inputs = (%q, %v), want held on run-1", prior, held)
	}
	retries := []DesignRetryAt{{Seq: 30, Retry: runhistory.Retry{ItemID: "item-a", ReraisesConflict: "c1"}}}
	if prior, held := DesignDigestHoldOf(marks, retries, "item-a"); held {
		t.Fatalf("retry after the latest mark still held on %q", prior)
	}
}
