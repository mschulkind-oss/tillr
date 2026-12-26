package heavycadence

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// An unknown heavy run that recorded a failed check and an errored check does not
// update cadence state, so the cadence stays red at an older tip. The red gate must
// still clear once every failed and errored check is proved green on a descendant.
func TestCheckDueUnknownRunWithFailedAndErroredChecksClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, shas := initTestRepo(t, 5)
	red, unknownTip, proofTip := shas[1], shas[2], shas[3]
	policy := testbudgets.HeavyCadencePolicy{IntervalMinutes: 1, CommitThreshold: 1}
	now := time.Now()
	RecordRun(ctx, root, red, "red", now.Add(-2*time.Hour))
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	write := func(file string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("heavy.json", heavy.HeavyRun{TipSHA: unknownTip, Result: "unknown", Checks: []heavy.HeavyCheck{
		{CheckID: "a", Result: "fail"}, {CheckID: "b", Result: "error"}, {CheckID: "c", Result: "pass"},
	}})
	for _, tc := range []struct {
		name       string
		proofA     string
		proofB     string
		wantDue    bool
		wantReason string
	}{
		{"nothing proved", "", "", false, RedChecksUnproved},
		{"failed check proved, errored check missing", proofTip, "", false, RedChecksUnproved},
		{"errored check proved, failed check missing", "", proofTip, false, RedChecksUnproved},
		{"both proved on descendant of unknown tip", proofTip, proofTip, true, "red-checks-cleared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(heavy.CheckWatermarksFile, heavy.CheckWatermarks{Version: heavy.CheckWatermarksVersion, Checks: map[string]heavy.CheckWatermark{
				"a": {CheckID: "a", Status: "green", GreenCommit: tc.proofA},
				"b": {CheckID: "b", Status: "green", GreenCommit: tc.proofB},
			}})
			due, reason := CheckDue(ctx, root, "", policy, proofTip, now)
			if due != tc.wantDue || reason != tc.wantReason {
				t.Fatalf("CheckDue = %v (%s), want %v (%s)", due, reason, tc.wantDue, tc.wantReason)
			}
		})
	}
}

func TestCheckDueAcceptsSameTreeTargetedProofOfRedSelector(t *testing.T) {
	ctx := context.Background()
	root, shas := initTestRepo(t, 3)
	red, advanced := shas[1], shas[2]
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := heavy.HeavyRun{TipSHA: red, Result: "red", Checks: []heavy.HeavyCheck{{CheckID: "named-selector", Result: "fail"}}}
	write(filepath.Join(dir, "heavy.json"), run)
	RecordRun(ctx, root, red, "red", time.Now().Add(-time.Hour))
	tree, err := heavy.GitOutput(ctx, root, "rev-parse", red+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	writeWatermarks := func(greenCommit, greenTree string) {
		t.Helper()
		write(filepath.Join(dir, heavy.CheckWatermarksFile), heavy.CheckWatermarks{
			Version: heavy.CheckWatermarksVersion,
			Checks: map[string]heavy.CheckWatermark{
				"named-selector": {CheckID: "named-selector", Status: "green", GreenCommit: greenCommit, GreenTreeSHA: greenTree},
			},
		})
	}
	policy := testbudgets.HeavyCadencePolicy{IntervalMinutes: 120, CommitThreshold: 40}
	writeWatermarks(red, tree)
	if !redChecksProved(ctx, root, dir, "", red, run) {
		t.Fatalf("redChecksProved rejected same-tree targeted receipt: run=%+v tree=%s", run, tree)
	}
	if due, reason := CheckDue(ctx, root, "", policy, red, time.Now()); !due || reason != "red-checks-cleared" {
		t.Fatalf("same-tree targeted proof: due=%v reason=%s", due, reason)
	}
	writeWatermarks(red, "wrong-tree")
	if due, reason := CheckDue(ctx, root, "", policy, advanced, time.Now()); due || reason != RedChecksUnproved {
		t.Fatalf("same commit proof on a different current tree: due=%v reason=%s", due, reason)
	}
}

func TestFileBestEffortRepairsStampsGeneratedTrunkRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	err = FileBestEffortRepairs(ctx, RepairInput{
		StorePath: storePath,
		TipSHA:    "1234567890abcdef",
		Checks: []heavy.HeavyCheck{{
			CheckID: "heavy-test-check",
			Detail:  "failed in heavy proof",
		}},
		Now: time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC),
		FinishedFunc: func(d definition.Definition, state string) bool {
			return d.IsFinished(state)
		},
	})
	if err != nil {
		t.Fatalf("FileBestEffortRepairs: %v", err)
	}

	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var itemID, intakeSource, repairKind string
	var trunkRepair bool
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id, intake_source, repair_kind, trunk_repair FROM items WHERE item_id LIKE 'heavy-repair-%'`).Scan(&itemID, &intakeSource, &repairKind, &trunkRepair)
	}); err != nil {
		t.Fatalf("read filed heavy repair: %v", err)
	}
	if intakeSource != item.IntakeSourceGenerated {
		t.Fatalf("%s intake_source = %q, want %q", itemID, intakeSource, item.IntakeSourceGenerated)
	}
	if repairKind != cutoffadmission.RepairHeavyCheck {
		t.Fatalf("%s repair_kind = %q, want %q", itemID, repairKind, cutoffadmission.RepairHeavyCheck)
	}
	if !trunkRepair {
		t.Fatalf("%s trunk_repair = false, want true", itemID)
	}
}
