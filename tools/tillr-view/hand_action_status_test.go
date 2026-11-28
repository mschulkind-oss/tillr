package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// Queue status shows the UTC day's operator hand actions grouped by kind and leaves
// out the day before.
func TestStatusShowsTodaysHandActionCountsByKind(t *testing.T) {
	h := newServeHarness(t)
	noon := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	add := func(at time.Time, kind string, payload string) {
		h.exec(fmt.Sprintf(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(%d,'%s','item','item-seed-02','%s')`, at.UnixMilli(), kind, payload))
	}
	add(noon, "drain.item-fault-cleared", `{"by":"operator","hand_action":4}`)
	add(noon.Add(time.Minute), "drain.item-fault-cleared", `{"by":"operator","hand_action":4}`)
	add(noon.Add(2*time.Minute), "item.update", `{"placed_by":"operator","hand_action":6}`)
	add(noon.Add(3*time.Minute), "item.update", `{"placed_by":"owner"}`)
	add(noon.Add(-13*time.Hour), "item.update", `{"lifecycle_by":"operator","hand_action":2}`)

	env, code := statusFaceFormat([]string{"--store", h.store, "--root", h.dir, "--json", "--now", noon.Add(time.Hour).Format(time.RFC3339)}, nil)
	if code != record.ExitOK {
		t.Fatalf("status exited %d", code)
	}
	var payload statusPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if got := payload.HandActions; len(got) != 2 || got["4"] != 2 || got["6"] != 1 {
		t.Fatalf("hand actions = %v", got)
	}
	if text := statusText(payload); !strings.Contains(text, "operator hand actions today: 2 clear-fault (4), 1 move-blocker (6)") {
		t.Fatalf("status text:\n%s", text)
	}
}
