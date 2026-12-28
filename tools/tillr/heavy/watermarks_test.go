package heavy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkHealthRedAge(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	h := TrunkHealth{TipSHA: "tip", RedSinceAt: now.Add(-2 * time.Hour)}
	if age, ok := h.RedAge(now); !ok || age != 2*time.Hour {
		t.Fatalf("RedAge = %v, %t", age, ok)
	}
	if age, ok := h.RedAge(now.Add(-time.Hour)); !ok || age != time.Hour {
		t.Fatalf("future timestamp RedAge = %v, %t", age, ok)
	}
	h.Green = true
	if age, ok := h.RedAge(now); ok || age != 0 {
		t.Fatalf("green RedAge = %v, %t", age, ok)
	}
}

func TestAdvanceWatermarkTransitionsAndCarryForward(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Minute)
	t2 := t0.Add(20 * time.Minute)
	t3 := t0.Add(30 * time.Minute)
	t4 := t0.Add(40 * time.Minute)

	// 1. Initial Pass sets green_commit, green_tree_sha, proved_at.
	wm := AdvanceWatermark(CheckWatermark{CheckID: "chk-a"}, "c1", "tree1", nil, WatermarkVerdict{
		CheckID: "chk-a",
		Outcome: checkresult.Pass,
		Reads:   []string{"tools/tillr-drain/"},
	}, t0)
	if wm.Status != "green" || wm.GreenCommit != "c1" || wm.GreenTreeSHA != "tree1" || !wm.ProvedAt.Equal(t0) {
		t.Fatalf("after Pass: got %+v", wm)
	}
	if wm.LastJudgedCommit != "c1" || wm.CarriedFrom != "" {
		t.Fatalf("after Pass last_judged/carried_from: got %+v", wm)
	}

	// 2. Carry-forward across disjoint diff advances green_commit and sets carried_from.
	carried := AdvanceWatermark(wm, "c2", "tree2", []string{"docs/readme.md"}, WatermarkVerdict{}, t1)
	if carried.Status != "green" || carried.GreenCommit != "c2" || carried.GreenTreeSHA != "tree2" || carried.CarriedFrom != "c1" || carried.LastJudgedCommit != "c2" {
		t.Fatalf("carry-forward disjoint: got %+v", carried)
	}
	if !carried.ProvedAt.Equal(t0) {
		t.Fatalf("carry-forward should preserve original proved_at %v, got %v", t0, carried.ProvedAt)
	}

	// 3. No carry-forward when diff overlaps effective_reads.
	blocked := AdvanceWatermark(carried, "c3", "tree3", []string{"tools/tillr-drain/heavy/status.go"}, WatermarkVerdict{}, t1)
	if blocked.GreenCommit != "c2" || blocked.CarriedFrom != "c1" {
		t.Fatalf("overlapping diff should not carry forward: got %+v", blocked)
	}

	// 4. No carry-forward when effective_reads is empty / ["."] or remember == false.
	wholeTree := CheckWatermark{CheckID: "chk-whole", Status: "green", GreenCommit: "c1", EffectiveReads: []string{"."}}
	if got := AdvanceWatermark(wholeTree, "c2", "tree2", []string{"docs/a.md"}, WatermarkVerdict{}, t1); got.GreenCommit != "c1" {
		t.Fatalf("whole-tree check must not carry forward: got %+v", got)
	}
	no := false
	noRemember := CheckWatermark{CheckID: "chk-norem", Status: "green", GreenCommit: "c1", EffectiveReads: []string{"tools/"}, Remember: &no}
	if got := AdvanceWatermark(noRemember, "c2", "tree2", []string{"docs/a.md"}, WatermarkVerdict{}, t1); got.GreenCommit != "c1" {
		t.Fatalf("remember=false check must not carry forward: got %+v", got)
	}

	// 5. Fail preserves green_commit, sets red_since_commit/red_since_at on first red, records failing_units and fixer_item.
	red1 := AdvanceWatermark(carried, "c3", "tree3", nil, WatermarkVerdict{
		CheckID:      "chk-a",
		Outcome:      checkresult.Fail,
		FailingUnits: []string{"tools/tillr-drain/drain:TestFoo"},
		FixerItem:    "fixer-main-c3",
	}, t2)
	if red1.Status != "red" || red1.GreenCommit != "c2" || red1.GreenTreeSHA != "tree2" {
		t.Fatalf("first Fail should preserve green_commit: got %+v", red1)
	}
	if red1.RedSinceCommit != "c3" || !red1.RedSinceAt.Equal(t2) {
		t.Fatalf("first Fail should set red_since_*: got %+v", red1)
	}
	if !slices.Equal(red1.FailingUnits, []string{"tools/tillr-drain/drain:TestFoo"}) || red1.FixerItem != "fixer-main-c3" {
		t.Fatalf("first Fail should record failing_units and fixer_item: got %+v", red1)
	}

	// 6. Subsequent Fail preserves original red_since_commit/red_since_at.
	red2 := AdvanceWatermark(red1, "c4", "tree4", nil, WatermarkVerdict{
		CheckID:      "chk-a",
		Outcome:      checkresult.Fail,
		FailingUnits: []string{"tools/tillr-drain/drain:TestBar"},
	}, t3)
	if red2.RedSinceCommit != "c3" || !red2.RedSinceAt.Equal(t2) || red2.FixerItem != "fixer-main-c3" {
		t.Fatalf("second Fail should preserve red_since_* and fixer_item: got %+v", red2)
	}

	// 7. Unavailable sets status="unknown", preserves green_commit and red_since_*, never clears red or advances green.
	unk := AdvanceWatermark(red2, "c5", "tree5", nil, WatermarkVerdict{
		CheckID: "chk-a",
		Outcome: checkresult.Unknown,
	}, t4)
	if unk.Status != "unknown" || unk.GreenCommit != "c2" || unk.RedSinceCommit != "c3" || !unk.RedSinceAt.Equal(t2) || unk.LastJudgedCommit != "c5" {
		t.Fatalf("Unavailable should preserve green_commit and red_since_*: got %+v", unk)
	}

	// 8. Pass clears red_since_*, failing_units, fixer_item and advances green_commit/green_tree_sha/proved_at.
	recovered := AdvanceWatermark(unk, "c6", "tree6", nil, WatermarkVerdict{
		CheckID: "chk-a",
		Outcome: checkresult.Pass,
	}, t4)
	if recovered.Status != "green" || recovered.GreenCommit != "c6" || recovered.GreenTreeSHA != "tree6" || !recovered.ProvedAt.Equal(t4) {
		t.Fatalf("Pass recovery: got %+v", recovered)
	}
	if recovered.RedSinceCommit != "" || !recovered.RedSinceAt.IsZero() || len(recovered.FailingUnits) != 0 || recovered.FixerItem != "" {
		t.Fatalf("Pass recovery must clear red fields: got %+v", recovered)
	}
}

func TestScopesOverlapPrefixAndObservedReads(t *testing.T) {
	// Empty candidatePaths returns (false, nil).
	if ok, paths := ScopesOverlap(nil, []string{"."}); ok || paths != nil {
		t.Fatalf("empty candidatePaths: got (%v, %v), want (false, nil)", ok, paths)
	}
	if ok, paths := ScopesOverlap([]string{}, []string{"tools/"}); ok || paths != nil {
		t.Fatalf("empty slice candidatePaths: got (%v, %v), want (false, nil)", ok, paths)
	}

	// Prefix semantics and no sibling false positives.
	ok, paths := ScopesOverlap(
		[]string{"tools/tillr-drain/heavy/watermarks.go", "tools/tillr-drain-other/x.go", "README.md"},
		[]string{"tools/tillr-drain/", "README.md"},
	)
	if !ok || !slices.Equal(paths, []string{"README.md", "tools/tillr-drain/heavy/watermarks.go"}) {
		t.Fatalf("prefix overlap: got (%v, %v)", ok, paths)
	}

	// Red check with observed_reads narrows overlap to observed_reads.
	redObserved := CheckWatermark{
		CheckID:       "go-test-tillr-drain",
		Status:        "red",
		Reads:         []string{"tools/tillr-drain/", "tools/tillr-gate/"},
		ObservedReads: []string{"tools/tillr-drain/drain/"},
	}
	if ok, _ := WatermarkScopesOverlap([]string{"tools/tillr-gate/cli.go"}, redObserved); ok {
		t.Fatalf("red check with observed_reads should not match tools/tillr-gate/cli.go")
	}
	if ok, matched := WatermarkScopesOverlap([]string{"tools/tillr-drain/drain/loop.go"}, redObserved); !ok || !slices.Equal(matched, []string{"tools/tillr-drain/drain/loop.go"}) {
		t.Fatalf("red check with observed_reads should match drain/loop.go, got (%v, %v)", ok, matched)
	}

	// Red check without observed_reads falls back to declared reads.
	redDeclared := CheckWatermark{
		CheckID: "go-test-tillr-drain",
		Status:  "red",
		Reads:   []string{"tools/tillr-drain/"},
	}
	if ok, _ := WatermarkScopesOverlap([]string{"tools/tillr-drain/heavy/status.go"}, redDeclared); !ok {
		t.Fatalf("red check without observed_reads should fall back to declared reads")
	}

	// Empty declared reads and empty observed_reads falls back to whole-tree ".".
	wholeTree := CheckWatermark{CheckID: "whole", Status: "red"}
	if ok, matched := WatermarkScopesOverlap([]string{"docs/anything.md"}, wholeTree); !ok || len(matched) != 1 {
		t.Fatalf("empty reads should fall back to whole-tree '.': got (%v, %v)", ok, matched)
	}

	// Non-red check ignores observed_reads and uses declared reads.
	greenWithStaleObs := CheckWatermark{
		CheckID:       "chk",
		Status:        "green",
		Reads:         []string{"tools/tillr-gate/"},
		ObservedReads: []string{"tools/tillr-drain/drain/"},
	}
	if ok, _ := WatermarkScopesOverlap([]string{"tools/tillr-drain/drain/loop.go"}, greenWithStaleObs); ok {
		t.Fatalf("non-red check must ignore observed_reads")
	}
	if ok, _ := WatermarkScopesOverlap([]string{"tools/tillr-gate/cli.go"}, greenWithStaleObs); !ok {
		t.Fatalf("non-red check must use declared reads")
	}
}

func TestWatermarkMigrationAndCorruptFallback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	provedAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// Seed legacy green.json, heavy-progress.json, and heavy.json.
	greenRaw, _ := json.Marshal(GreenProof{
		Commit:      "old-green",
		TreeSHA:     "tree-green",
		ProvedAt:    provedAt,
		Passed:      []string{"chk-a", "chk-b", "chk-deleted"},
		CarriedFrom: "old-carried",
	})
	if err := os.WriteFile(filepath.Join(dir, "green.json"), greenRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	progPayload := map[string]any{
		"tip_sha": "old-tip",
		"checks": map[string]any{
			"chk-a": HeavyCheck{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}},
		},
		"passed_at": map[string]any{
			"chk-a": provedAt.Add(5 * time.Minute),
		},
	}
	progRaw, _ := json.Marshal(progPayload)
	if err := os.WriteFile(filepath.Join(dir, "heavy-progress.json"), progRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	heavyRaw, _ := json.Marshal(HeavyRun{
		TipSHA: "old-tip",
		Result: "red",
		Checks: []HeavyCheck{
			{CheckID: "chk-b", Result: "fail", FirstRedLanding: "old-red", Reads: []string{"b/"}},
			{CheckID: "chk-deleted", Result: "pass"},
		},
	})
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), heavyRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Create store with trunk_rewrites translating old-* SHAs to new-* SHAs.
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(RewritesDDL); err != nil {
			return err
		}
		for oldSHA, newSHA := range map[string]string{
			"old-green":   "new-green",
			"old-carried": "new-carried",
			"old-tip":     "new-tip",
			"old-red":     "new-red",
		} {
			if _, err := tx.Exec(`INSERT INTO trunk_rewrites (old_sha, new_sha, recorded_at) VALUES (?, ?, '2026-12-01T12:00:00Z')`, oldSHA, newSHA); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	active := map[string]CheckDeclaration{
		"chk-a": {CheckID: "chk-a", Reads: []string{"a/"}},
		"chk-b": {CheckID: "chk-b", Reads: []string{"b/"}},
		"chk-c": {CheckID: "chk-c", Reads: []string{"c/"}},
	}

	wm, err := ReadCheckWatermarks(ctx, "", dir, storePath, active)
	if err != nil {
		t.Fatalf("ReadCheckWatermarks migration: %v", err)
	}
	if _, exists := wm.Checks["chk-deleted"]; exists {
		t.Fatalf("deleted check chk-deleted should be pruned")
	}
	if got := wm.Checks["chk-a"]; got.Status != "green" || got.GreenCommit != "new-tip" || got.LastJudgedCommit != "new-tip" {
		t.Fatalf("chk-a migrated = %+v", got)
	}
	if got := wm.Checks["chk-b"]; got.Status != "red" || got.GreenCommit != "new-green" || got.CarriedFrom != "new-carried" || got.RedSinceCommit != "new-red" || got.LastJudgedCommit != "new-tip" {
		t.Fatalf("chk-b migrated = %+v", got)
	}
	if got := wm.Checks["chk-c"]; got.Status != "unknown" || got.GreenCommit != "" {
		t.Fatalf("new check chk-c should start unknown: %+v", got)
	}

	// Corrupt JSON falls back to status="unknown" and returns a read fault.
	if err := os.WriteFile(filepath.Join(dir, CheckWatermarksFile), []byte("{corrupt json"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback, err := ReadCheckWatermarks(ctx, "", dir, storePath, active)
	if err == nil {
		t.Fatalf("expected read fault on corrupt %s", CheckWatermarksFile)
	}
	for _, id := range []string{"chk-a", "chk-b", "chk-c"} {
		if got := fallback.Checks[id]; got.Status != "unknown" || got.GreenCommit != "" {
			t.Fatalf("corrupt fallback for %s = %+v, want status=unknown and empty green_commit", id, got)
		}
	}
}

func TestReadCheckWatermarksKeepsNamedSelectorsAndPrunesRetiredDeclaredChecks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	const sel1 = "go-test:tools/tillr-drain:./drain:TestOne"
	const sel2 = "go-test:tools/tillr-drain:./drain:TestTwo"
	const retired = "retired-static-check"
	wm := CheckWatermarks{
		Version: CheckWatermarksVersion,
		Checks: map[string]CheckWatermark{
			sel1:      {CheckID: sel1, Status: "green", GreenCommit: "c1", GreenTreeSHA: "t1"},
			sel2:      {CheckID: sel2, Status: "green", GreenCommit: "c2", GreenTreeSHA: "t2"},
			"chk-a":   {CheckID: "chk-a", Status: "green", GreenCommit: "c2"},
			retired:   {CheckID: retired, Status: "green", GreenCommit: "c1"},
			"go-test": {CheckID: "go-test", Status: "green", GreenCommit: "c1"},
		},
	}
	raw, err := json.Marshal(wm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, CheckWatermarksFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	active := map[string]CheckDeclaration{"chk-a": {CheckID: "chk-a", Reads: []string{"a/"}}}

	got, err := ReadCheckWatermarks(ctx, "", dir, "", active)
	if err != nil {
		t.Fatalf("ReadCheckWatermarks: %v", err)
	}
	for _, id := range []string{sel1, sel2, "chk-a"} {
		if c, ok := got.Checks[id]; !ok || c.Status != "green" {
			t.Fatalf("%s = %+v (present %v), want green and kept", id, c, ok)
		}
	}
	if _, ok := got.Checks[retired]; ok {
		t.Fatalf("retired declared check %s should be pruned", retired)
	}
	if _, ok := got.Checks["go-test"]; ok {
		t.Fatalf("malformed go-test id without selector parts should be pruned")
	}
}
