package heavycadence

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
)

func TestPlanRedReproofUsesEffectiveReadsAtAdvancedTip(t *testing.T) {
	ctx := context.Background()
	root, shas := initTestRepo(t, 2) // Only f.txt changed.
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "declared.json"), []byte(`{"id":"declared","scope":"tree","tier":"heavy","reads":["f.txt"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavy(dir, heavy.HeavyRun{TipSHA: shas[0], Result: "red", Checks: []heavy.HeavyCheck{
		{CheckID: "observed", Result: "fail"},
		{CheckID: "unrelated", Result: "fail"},
		{CheckID: "declared", Result: "fail"},
		{CheckID: "fallback", Result: "fail"},
		{CheckID: "already-green", Result: "pass"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, heavy.CheckWatermarks{
		Version: heavy.CheckWatermarksVersion,
		Checks: map[string]heavy.CheckWatermark{
			"observed":  {Status: "red", Reads: []string{"."}, EffectiveReads: []string{"f.txt"}},
			"unrelated": {Status: "red", Reads: []string{"."}, EffectiveReads: []string{"g.txt"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tip  string
		only []string
	}{
		{tip: shas[0]},
		{tip: shas[1], only: []string{"declared", "fallback", "observed"}},
	} {
		plan, err := PlanRedReproof(ctx, root, "", tc.tip)
		if err != nil || !slices.Equal(plan.Only, tc.only) || len(plan.Unresolved) != 4 {
			t.Fatalf("tip %s: plan=%+v, err=%v, want only=%v and four unresolved checks", tc.tip, plan, err, tc.only)
		}
	}
}

func TestPlanRedReproofNeverSubstitutesNamedParent(t *testing.T) {
	ctx := context.Background()
	root, shas := initTestRepo(t, 2)
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const parent = "go-test-tillr-drain"
	const affected = "go-test:tools/tillr-drain:./drain:TestAffected"
	const unrelated = "go-test:tools/tillr-drain:./drain:TestUnrelated"
	if err := heavyrun.PublishHeavy(dir, heavy.HeavyRun{TipSHA: shas[0], Result: "red", Checks: []heavy.HeavyCheck{
		{CheckID: parent, Result: "fail", Reads: []string{"f.txt"}},
		{CheckID: affected, ParentCheckID: parent, Result: "fail", Reads: []string{"f.txt"}},
		{CheckID: unrelated, ParentCheckID: parent, Result: "fail", Reads: []string{"unrelated.txt"}},
	}}); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanRedReproof(ctx, root, "", shas[1])
	if err != nil || !plan.NamedRecovery || len(plan.Only) != 0 || !slices.Equal(plan.Selectors, []string{affected}) {
		t.Fatalf("named recovery plan = %+v, err=%v", plan, err)
	}
}
