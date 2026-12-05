package item

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRubricBytes() ([]byte, string) {
	raw := []byte(`{"criteria":[{"id":"clarity","title":"Clarity","weight":0.6},{"id":"depth","title":"Depth","weight":0.4}]}`)
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestCompeteSelectValidAndParentCalibration(t *testing.T) {
	tmp := t.TempDir()
	rubricRaw, rubricSHA := testRubricBytes()
	rubricPath := filepath.Join(tmp, "rubric")
	if err := os.WriteFile(rubricPath, rubricRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	judgeDir := filepath.Join(tmp, "loop", "run-judge-2")
	artifactsDir := filepath.Join(judgeDir, "artifacts")
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ratingsPath := filepath.Join(artifactsDir, "ratings")
	ratingsRaw := `{
  "rubric_sha256": "` + rubricSHA + `",
  "round": 2,
  "entries": [
    {
      "slot": "slot-1",
      "overall_stars": 5,
      "rank": 1,
      "criterion_stars": {"clarity": 5, "depth": 5},
      "strengths": "sharp",
      "weaknesses": "none",
      "variation_guidance": "keep"
    },
    {
      "slot": "slot-2",
      "overall_stars": 3,
      "rank": 2,
      "criterion_stars": {"clarity": 3, "depth": 4},
      "strengths": "solid",
      "weaknesses": "dated"
    },
    {
      "slot": "slot-3",
      "overall_stars": 3,
      "rank": 3,
      "criterion_stars": {"clarity": 3, "depth": 3}
    }
  ]
}`
	if err := os.WriteFile(ratingsPath, []byte(ratingsRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	slotMap := CompetitionSlotMap{
		ItemID:              "item-comp-1",
		Attempt:             1,
		Round:               2,
		AdvanceLimit:        2,
		VariationsPerWinner: 2,
		JudgeNodeID:         "judge-2",
		JudgeRunID:          "run-judge-2",
		JudgeBackend:        "codex-1",
		JudgeModel:          "gpt-5",
		Slots: []CompetitionSlotEntry{
			{Slot: "slot-1", EntryID: "e1-v1", Round: 2, ParentEntryID: "e1", NodeID: "vary-e1-v1", RunID: "run-v1", Seat: "design-a", Backend: "b-a", Model: "m-a", BundleLocation: "/b/v1", BundleSHA256: "sha1", Entrypoint: "index.html"},
			{Slot: "slot-2", EntryID: "e1", Round: 1, IsParent: true, NodeID: "round-1-e1", RunID: "run-e1", Seat: "design-b", Backend: "b-b", Model: "m-b", BundleLocation: "/b/e1", BundleSHA256: "sha0", Entrypoint: "index.html"},
			{Slot: "slot-3", EntryID: "e2", Round: 1, IsParent: true, NodeID: "round-1-e2", RunID: "run-e2", Seat: "design-c", Backend: "b-c", Model: "m-c", BundleLocation: "/b/e2", BundleSHA256: "sha2", Entrypoint: "index.html"},
		},
	}
	smRaw, err := json.Marshal(slotMap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(judgeDir, "slot-map.json"), smRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	inputsPath := filepath.Join(tmp, "inputs.json")
	inputsRaw, err := json.Marshal(map[string][]CompetitionNodeInput{
		"rubric":  {{Producer: "rubric", Path: rubricPath}},
		"ratings": {{Producer: "judge-2", Path: ratingsPath}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputsPath, inputsRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmp, "select-out")
	sel, outPath, err := RunCompeteSelect(inputsPath, outDir)
	if err != nil {
		t.Fatalf("RunCompeteSelect: %v", err)
	}
	if outPath != filepath.Join(outDir, "selection") {
		t.Fatalf("outPath = %q", outPath)
	}
	if sel.AdvancedCount != 2 || sel.ViableCount != 3 {
		t.Fatalf("AdvancedCount=%d ViableCount=%d", sel.AdvancedCount, sel.ViableCount)
	}
	if !sel.Entries[0].Advanced || !sel.Entries[1].Advanced || sel.Entries[2].Advanced {
		t.Fatalf("unexpected advancement: %+v", sel.Entries)
	}
	// slot-2 (e1, rank 2) is parent of slot-1 (e1-v1, rank 1), so parent_outscored_children == false.
	if sel.Entries[1].ParentOutscoredChildren == nil || *sel.Entries[1].ParentOutscoredChildren {
		t.Fatalf("expected parent e1 ParentOutscoredChildren=false, got %v", sel.Entries[1].ParentOutscoredChildren)
	}
	// Weighted score for slot-2: 0.6*3 + 0.4*4 = 3.4
	if sel.Entries[1].WeightedScore != 3.4 {
		t.Fatalf("slot-2 WeightedScore = %v, want 3.4", sel.Entries[1].WeightedScore)
	}

	// Verify no .tillr/state.db was created anywhere in tmp.
	if _, err := os.Stat(filepath.Join(tmp, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf("unexpected state.db created: %v", err)
	}
}

func TestCompeteSelectParentOutscoredChildrenTrue(t *testing.T) {
	rubricRaw, rubricSHA := testRubricBytes()
	slotMap := CompetitionSlotMap{
		ItemID:       "item-comp-2",
		Attempt:      1,
		Round:        2,
		AdvanceLimit: 1,
		Slots: []CompetitionSlotEntry{
			{Slot: "slot-1", EntryID: "e1", Round: 1, IsParent: true, NodeID: "r1-e1", RunID: "run-1"},
			{Slot: "slot-2", EntryID: "e1-v1", Round: 2, ParentEntryID: "e1", NodeID: "v1", RunID: "run-2"},
		},
	}
	ratingsRaw := []byte(`{
		"rubric_sha256": "` + rubricSHA + `",
		"round": 2,
		"entries": [
			{"slot":"slot-1","overall_stars":5,"rank":1,"criterion_stars":{"clarity":5,"depth":5}},
			{"slot":"slot-2","overall_stars":4,"rank":2,"criterion_stars":{"clarity":4,"depth":4}}
		]
	}`)
	sel, err := SelectCompetitionRound(rubricRaw, ratingsRaw, slotMap)
	if err != nil {
		t.Fatalf("SelectCompetitionRound: %v", err)
	}
	if sel.Entries[0].ParentOutscoredChildren == nil || !*sel.Entries[0].ParentOutscoredChildren {
		t.Fatalf("expected ParentOutscoredChildren=true, got %v", sel.Entries[0].ParentOutscoredChildren)
	}
}

func TestCompeteSelectExcludesUnusableFromViable(t *testing.T) {
	rubricRaw, rubricSHA := testRubricBytes()
	slotMap := CompetitionSlotMap{
		ItemID:       "item-comp-unusable",
		Attempt:      1,
		Round:        1,
		AdvanceLimit: 2,
		Slots: []CompetitionSlotEntry{
			{Slot: "slot-1", EntryID: "e1", Round: 1, NodeID: "n1", RunID: "r1"},
			{Slot: "slot-2", EntryID: "e2", Round: 1, NodeID: "n2", RunID: "r2"},
			{Slot: "slot-3", EntryID: "e3", Round: 1, NodeID: "n3", RunID: "r3"},
		},
	}
	ratingsRaw := []byte(`{
		"rubric_sha256": "` + rubricSHA + `",
		"round": 1,
		"entries": [
			{"slot":"slot-1","usable":false,"overall_stars":5,"rank":1,"criterion_stars":{"clarity":5,"depth":5}},
			{"slot":"slot-2","usable":true,"overall_stars":4,"rank":2,"criterion_stars":{"clarity":4,"depth":4}},
			{"slot":"slot-3","usable":false,"overall_stars":3,"rank":3,"criterion_stars":{"clarity":3,"depth":3}}
		]
	}`)
	sel, err := SelectCompetitionRound(rubricRaw, ratingsRaw, slotMap)
	if err != nil {
		t.Fatalf("SelectCompetitionRound: %v", err)
	}
	if sel.ViableCount != 1 || sel.AdvancedCount != 1 {
		t.Fatalf("ViableCount=%d AdvancedCount=%d, want (1, 1)", sel.ViableCount, sel.AdvancedCount)
	}
	if sel.Entries[0].Advanced || !sel.Entries[1].Advanced || sel.Entries[2].Advanced {
		t.Fatalf("unexpected advancement: slot-1=%v slot-2=%v slot-3=%v", sel.Entries[0].Advanced, sel.Entries[1].Advanced, sel.Entries[2].Advanced)
	}
}

func TestCompeteSelectRejectsInvalidInputs(t *testing.T) {
	rubricRaw, rubricSHA := testRubricBytes()
	slotMap := CompetitionSlotMap{
		ItemID:       "item-comp-err",
		Attempt:      1,
		Round:        1,
		AdvanceLimit: 1,
		Slots: []CompetitionSlotEntry{
			{Slot: "slot-1", EntryID: "e1", Round: 1, NodeID: "n1", RunID: "r1"},
			{Slot: "slot-2", EntryID: "e2", Round: 1, NodeID: "n2", RunID: "r2"},
		},
	}

	cases := []struct {
		name    string
		ratings string
		wantErr string
	}{
		{
			name:    "rubric_sha256 mismatch",
			ratings: `{"rubric_sha256":"deadbeef","round":1,"entries":[{"slot":"slot-1","overall_stars":5,"rank":1,"criterion_stars":{"clarity":5,"depth":5}},{"slot":"slot-2","overall_stars":4,"rank":2,"criterion_stars":{"clarity":4,"depth":4}}]}`,
			wantErr: "rubric_sha256",
		},
		{
			name:    "duplicate json key",
			ratings: `{"rubric_sha256":"` + rubricSHA + `","rubric_sha256":"` + rubricSHA + `","round":1,"entries":[]}`,
			wantErr: "duplicate key",
		},
		{
			name:    "non-integer overall_stars",
			ratings: `{"rubric_sha256":"` + rubricSHA + `","round":1,"entries":[{"slot":"slot-1","overall_stars":4.5,"rank":1,"criterion_stars":{"clarity":5,"depth":5}},{"slot":"slot-2","overall_stars":4,"rank":2,"criterion_stars":{"clarity":4,"depth":4}}]}`,
			wantErr: "overall_stars",
		},
		{
			name:    "out of range criterion_stars",
			ratings: `{"rubric_sha256":"` + rubricSHA + `","round":1,"entries":[{"slot":"slot-1","overall_stars":5,"rank":1,"criterion_stars":{"clarity":6,"depth":5}},{"slot":"slot-2","overall_stars":4,"rank":2,"criterion_stars":{"clarity":4,"depth":4}}]}`,
			wantErr: "criterion_stars",
		},
		{
			name:    "non-permutation rank",
			ratings: `{"rubric_sha256":"` + rubricSHA + `","round":1,"entries":[{"slot":"slot-1","overall_stars":5,"rank":1,"criterion_stars":{"clarity":5,"depth":5}},{"slot":"slot-2","overall_stars":4,"rank":1,"criterion_stars":{"clarity":4,"depth":4}}]}`,
			wantErr: "duplicate rank",
		},
		{
			name:    "missing slot coverage",
			ratings: `{"rubric_sha256":"` + rubricSHA + `","round":1,"entries":[{"slot":"slot-1","overall_stars":5,"rank":1,"criterion_stars":{"clarity":5,"depth":5}}]}`,
			wantErr: "want 2 slots",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SelectCompetitionRound(rubricRaw, []byte(tc.ratings), slotMap)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
