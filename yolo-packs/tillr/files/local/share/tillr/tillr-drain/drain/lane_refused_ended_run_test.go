package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// laneRefusedPayload answers the payload of the one drain.lane-refused event a lane has.
func laneRefusedPayload(t *testing.T, f refusalLoopFixture, lane string) map[string]any {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var payload []byte
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'lane' AND object_id = ?`, laneRefusedKind, lane).Scan(&payload)
	}); err != nil {
		t.Fatalf("reading the drain.lane-refused payload for %s failed: %v", lane, err)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// A children refusal records the run whose processes held the lane; any other refusal records
// no ended run, so the key is absent rather than empty.
func TestLaneRefusedRecordsEndedRunOnlyForChildren(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a", "item-b")
	l := f.loop(t, &recordingSteps{}, stubStager{})
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	ctx := context.Background()

	if err := l.holdLaneChildren(ctx, "lane-1", []int{999999}, "run-item-a-a1", "run-item-a-a1"); err != nil {
		t.Fatalf("holdLaneChildren: %v", err)
	}
	if got := laneRefusedPayload(t, f, "lane-1")["ended_run_id"]; got != "run-item-a-a1" {
		t.Fatalf("children refusal ended_run_id = %v, want run-item-a-a1", got)
	}

	other := asLaneRefusal(laneRefusalf("lane-2", ReasonLaneUnlandedChange, "reset", "%s", "unlanded change"))
	if err := l.takeLaneOutOfRotation(ctx, other); err != nil {
		t.Fatalf("takeLaneOutOfRotation: %v", err)
	}
	if _, ok := laneRefusedPayload(t, f, "lane-2")["ended_run_id"]; ok {
		t.Fatal("a non-children refusal recorded an ended_run_id")
	}
}
