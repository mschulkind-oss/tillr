package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/competition"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestBlindSlotStagingAndEntrantSandboxNote(t *testing.T) {
	root := t.TempDir()
	s := &LaneStager{Root: root}

	// Entrant brief includes opaque sandbox / localStorage SecurityError note.
	entrantBrief, err := s.workflowNodeBrief(StageSpec{
		ItemID: "item-comp-1",
		RunID:  "run-entrant-1",
		Node: &WorkflowStage{
			ID:      "round-1-e1",
			Kind:    "agent",
			Seat:    "design",
			Access:  "read_only",
			Outputs: map[string]string{"entry": "bundle"},
		},
	}, "base brief\n", false, "")
	if err != nil {
		t.Fatalf("entrant workflowNodeBrief: %v", err)
	}
	if !strings.Contains(entrantBrief, "opaque sandbox") || !strings.Contains(entrantBrief, "localStorage") || !strings.Contains(entrantBrief, "SecurityError") {
		t.Fatalf("entrant brief missing sandbox note:\n%s", entrantBrief)
	}

	// Judge-2 brief remaps entrants + advancing Round 1 parent to slot-1..slot-3,
	// omits producer seat/backend/model/run metadata, and persists slot-map.json.
	judgeBrief, err := s.workflowNodeBrief(StageSpec{
		ItemID:  "item-comp-1",
		RunID:   "run-judge-2",
		Backend: "codex-judge",
		Node: &WorkflowStage{
			ID:      "judge-2",
			Kind:    "agent",
			Seat:    "review",
			Access:  "read_only",
			Inputs:  map[string]string{"rubric": "json", "entries": "bundle"},
			Outputs: map[string]string{"ratings": "json"},
		},
		InputPaths: map[string][]NodeInput{
			"rubric":  {{Producer: "rubric", Path: "/tmp/rubric.json"}},
			"entries": {{Producer: "vary-e1-v1", Path: "/tmp/b/v1"}, {Producer: "vary-e1-v2", Path: "/tmp/b/v2"}},
		},
		CompetitionJudge: &competition.JudgeStaging{
			Round:               2,
			Attempt:             1,
			AdvanceLimit:        1,
			VariationsPerWinner: 2,
			JudgeBackend:        "codex-judge",
			JudgeModel:          "gpt-5",
			Sources: []competition.SlotSource{
				{EntryID: "vary-e1-v1", Round: 2, ParentEntryID: "round-1-e1", NodeID: "vary-e1-v1", RunID: "run-secret-v1", Seat: "secret-seat-claude", Backend: "secret-backend-claude", Model: "claude-sonnet-4", BundleLocation: "/tmp/b/v1", BundleSHA256: "sha-v1", Entrypoint: "index.html"},
				{EntryID: "vary-e1-v2", Round: 2, ParentEntryID: "round-1-e1", NodeID: "vary-e1-v2", RunID: "run-secret-v2", Seat: "secret-seat-gemini", Backend: "secret-backend-gemini", Model: "gemini-2.5-pro", BundleLocation: "/tmp/b/v2", BundleSHA256: "sha-v2", Entrypoint: "index.html"},
				{EntryID: "round-1-e1", Round: 1, IsParent: true, NodeID: "round-1-e1", RunID: "run-secret-p1", Seat: "secret-seat-pi", Backend: "secret-backend-pi", Model: "pi-model", BundleLocation: "/tmp/b/p1", BundleSHA256: "sha-p1", Entrypoint: "index.html"},
			},
		},
	}, "base brief\n", false, "")
	if err != nil {
		t.Fatalf("judge workflowNodeBrief: %v", err)
	}

	inputsRaw, err := os.ReadFile(filepath.Join(RunDir(root, "run-judge-2"), "inputs.json"))
	if err != nil {
		t.Fatalf("reading inputs.json: %v", err)
	}
	for _, forbidden := range []string{"secret-seat", "secret-backend", "claude-sonnet-4", "gemini-2.5-pro", "pi-model", "run-secret-", "vary-e1-v1", "round-1-e1"} {
		if strings.Contains(judgeBrief, forbidden) {
			t.Fatalf("judge brief leaked %q:\n%s", forbidden, judgeBrief)
		}
		if strings.Contains(string(inputsRaw), forbidden) {
			t.Fatalf("judge inputs.json leaked %q:\n%s", forbidden, string(inputsRaw))
		}
	}
	for _, wantSlot := range []string{"slot-1", "slot-2", "slot-3"} {
		if !strings.Contains(judgeBrief, wantSlot) || !strings.Contains(string(inputsRaw), wantSlot) {
			t.Fatalf("missing %s in brief/inputs.json", wantSlot)
		}
	}

	smRaw, err := os.ReadFile(filepath.Join(RunDir(root, "run-judge-2"), "slot-map.json"))
	if err != nil {
		t.Fatalf("reading slot-map.json: %v", err)
	}
	var sm competition.CompetitionSlotMap
	if err := json.Unmarshal(smRaw, &sm); err != nil {
		t.Fatal(err)
	}
	if len(sm.Slots) != 3 || sm.Round != 2 {
		t.Fatalf("unexpected slot-map: %+v", sm)
	}
}

func TestWithoutReplacementClaimParallel(t *testing.T) {
	ctx := context.Background()
	_, l := passFixture(t, "item-comp-wor")
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	l.cfg.Policy = &Policy{
		DefaultBackend: "b1",
		SeatLists:      map[string][]string{"design": {"b1", "b2", "b3"}},
		Seats:          map[string]string{"design": "b1"},
		Backends: map[string]Backend{
			"b1": {Adapter: "true", Model: "m1", TimeoutSeconds: 60},
			"b2": {Adapter: "true", Model: "m2", TimeoutSeconds: 60},
			"b3": {Adapter: "true", Model: "m3", TimeoutSeconds: 60},
		},
	}
	d := Decision{
		ItemID:    "item-comp-wor",
		Attempt:   1,
		LaneID:    "express-1",
		NodeIndex: 0,
		Workflow: &Workflow{
			Name:        "comp",
			Version:     1,
			MaxParallel: 4,
			Stages: []WorkflowStage{
				{ID: "round-1-e1", CopiesOf: "round-1", Kind: "agent", Seat: "design", Access: "read_only"},
				{ID: "round-1-e2", CopiesOf: "round-1", Kind: "agent", Seat: "design", Access: "read_only"},
				{ID: "round-1-e3", CopiesOf: "round-1", Kind: "agent", Seat: "design", Access: "read_only"},
			},
		},
		RunRequest: l.cfg.Policy.Request("item-comp-wor", "lane-1", "run-e1", "b1"),
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return l.claimParallelWithWorks(tx, &d, l.rotationLanes(), nil, nil, map[string]bool{})
	}); err != nil {
		t.Fatalf("claimParallelWithWorks: %v", err)
	}
	got := map[string]bool{d.RunRequest.Backend: true}
	for _, p := range d.Parallel {
		got[p.RunRequest.Backend] = true
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 distinct backends drawn without replacement, got %v", got)
	}
	if d.SelectSeat {
		t.Fatalf("expected d.SelectSeat=false for multi-backend SeatLists draw")
	}
	for _, p := range d.Parallel {
		if p.SelectSeat {
			t.Fatalf("expected sibling %s SelectSeat=false for multi-backend SeatLists draw", p.RunRequest.NodeID)
		}
	}
}

func TestCompetitionSettlementProjection(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-comp-settle")
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	runID := "run-select-1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO item_criteria(item_id, criterion_id, text, state) VALUES('item-comp-settle', 'c-cw6', 'C1', 'open')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome, seat) VALUES('item-comp-settle', 1, 'select-1', ?, 'running', 'command')`, runID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sel := competition.CompetitionSelection{
		ItemID:              "item-comp-settle",
		Attempt:             1,
		Round:               1,
		RubricSHA256:        "abc123",
		RubricJSON:          `{"criteria":[{"id":"clarity","weight":1.0}]}`,
		EntrantCount:        2,
		AdvanceLimit:        1,
		VariationsPerWinner: 2,
		ViableCount:         2,
		AdvancedCount:       1,
		JudgeNodeID:         "judge-1",
		JudgeRunID:          "run-judge-1",
		JudgeBackend:        "codex-1",
		JudgeModel:          "gpt-5",
		Entries: []competition.CompetitionSelectedEntry{
			{
				EntryID:        "round-1-e1",
				Round:          1,
				SlotLabel:      "slot-2",
				NodeID:         "round-1-e1",
				RunID:          "run-e1",
				Seat:           "design-a",
				Backend:        "claude-a",
				Model:          "claude-sonnet-4",
				BundleLocation: "/tmp/b1",
				BundleSHA256:   "sha1",
				Entrypoint:     "index.html",
				OverallStars:   5,
				WeightedScore:  5.0,
				CriterionStars: map[string]int{"clarity": 5},
				Rank:           1,
				Advanced:       true,
				Strengths:      "crisp",
			},
			{
				EntryID:        "round-1-e2",
				Round:          1,
				SlotLabel:      "slot-1",
				NodeID:         "round-1-e2",
				RunID:          "run-e2",
				Seat:           "design-b",
				Backend:        "gemini-a",
				Model:          "gemini-2.5-pro",
				BundleLocation: "/tmp/b2",
				BundleSHA256:   "sha2",
				Entrypoint:     "index.html",
				OverallStars:   2,
				WeightedScore:  2.0,
				CriterionStars: map[string]int{"clarity": 2},
				Rank:           2,
				Advanced:       false,
			},
		},
	}
	selPath := filepath.Join(nodeOutputsDir(f.root, runID), "selection")
	if err := os.MkdirAll(filepath.Dir(selPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(sel, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(selPath, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	d := Decision{
		ItemID:    "item-comp-settle",
		Attempt:   1,
		NodeIndex: 0,
		Workflow: &Workflow{
			Name:    "comp",
			Version: 1,
			Stages: []WorkflowStage{
				{ID: "select-1", Kind: "command", CommandRef: "compete-select", Access: "read_only", Outputs: map[string]string{"selection": "json"}},
			},
		},
		RunRequest: &run.Request{RunID: runID},
	}
	artifacts, err := checkNodeOutputs(f.root, d)
	if err != nil {
		t.Fatalf("checkNodeOutputs: %v", err)
	}
	if err := l.acceptNodeSettlementWithDelivery(ctx, &d, artifacts, nil); err != nil {
		t.Fatalf("acceptNodeSettlementWithDelivery: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var roundState string
		if err := r.QueryRow(`SELECT state FROM competition_rounds WHERE item_id='item-comp-settle' AND attempt=1 AND round=1`).Scan(&roundState); err != nil || roundState != "settled" {
			t.Fatalf("competition_rounds state=%q err=%v", roundState, err)
		}
		var entryCount, ratingCount, eventCount int
		if err := r.QueryRow(`SELECT count(*) FROM competition_entries WHERE item_id='item-comp-settle' AND attempt=1`).Scan(&entryCount); err != nil || entryCount != 2 {
			t.Fatalf("competition_entries count=%d err=%v", entryCount, err)
		}
		if err := r.QueryRow(`SELECT count(*) FROM competition_ratings WHERE item_id='item-comp-settle' AND attempt=1`).Scan(&ratingCount); err != nil || ratingCount != 2 {
			t.Fatalf("competition_ratings count=%d err=%v", ratingCount, err)
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, competition.RoundSettledKind).Scan(&eventCount); err != nil || eventCount != 1 {
			t.Fatalf("round settled events=%d err=%v", eventCount, err)
		}
		var critState string
		if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id='item-comp-settle' AND criterion_id='c-cw6'`).Scan(&critState); err != nil || critState != "open" {
			t.Fatalf("item_criteria state=%q err=%v (want open per D-CW6)", critState, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
