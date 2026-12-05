package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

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
		return l.claimParallelWithWorks(tx, &d, nil, nil, map[string]bool{})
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
