package competition

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBlindSlotOrderingDeterministicAndPersistsMap(t *testing.T) {
	sources := []SlotSource{
		{EntryID: "round-1-e1", Round: 1, NodeID: "round-1-e1", RunID: "run-1", Seat: "design-a", Backend: "b-a", Model: "m-a", BundleLocation: "/b/1", BundleSHA256: "sha1", Entrypoint: "index.html"},
		{EntryID: "round-1-e2", Round: 1, NodeID: "round-1-e2", RunID: "run-2", Seat: "design-b", Backend: "b-b", Model: "m-b", BundleLocation: "/b/2", BundleSHA256: "sha2", Entrypoint: "index.html"},
		{EntryID: "round-1-e3", Round: 1, NodeID: "round-1-e3", RunID: "run-3", Seat: "design-c", Backend: "b-c", Model: "m-c", BundleLocation: "/b/3", BundleSHA256: "sha3", Entrypoint: "index.html"},
	}

	sm1 := BuildBlindSlots("item-1", 1, 1, 2, 2, "judge-1", "run-j1", "codex-1", "gpt-5", sources)
	sm2 := BuildBlindSlots("item-1", 1, 1, 2, 2, "judge-1", "run-j1", "codex-1", "gpt-5", []SlotSource{sources[2], sources[0], sources[1]})

	if len(sm1.Slots) != 3 || len(sm2.Slots) != 3 {
		t.Fatalf("expected 3 slots")
	}
	for i := range sm1.Slots {
		if sm1.Slots[i].Slot != sm2.Slots[i].Slot || sm1.Slots[i].EntryID != sm2.Slots[i].EntryID {
			t.Fatalf("non-deterministic slot %d: %+v vs %+v", i, sm1.Slots[i], sm2.Slots[i])
		}
	}

	runDir := t.TempDir()
	if err := PersistSlotMap(runDir, sm1); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(runDir, "slot-map.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded CompetitionSlotMap
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.JudgeNodeID != "judge-1" || len(decoded.Slots) != 3 {
		t.Fatalf("unexpected decoded slot-map: %+v", decoded)
	}
}

func TestRoundFromStageID(t *testing.T) {
	cases := map[string]int{
		"judge-1":       1,
		"judge-2":       2,
		"round-3/judge": 3,
		"judge":         1,
	}
	for id, want := range cases {
		if got := RoundFromStageID(id); got != want {
			t.Errorf("RoundFromStageID(%q) = %d, want %d", id, got, want)
		}
	}
}
