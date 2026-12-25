package invariants

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestCheckQueuedPlan(t *testing.T) {
	const id = "queued-item"
	for _, tc := range []struct {
		name, payload, wantError string
	}{
		{"missing decision", "", "no decision"},
		{"unmapped wait", `{"action":"hold","reason":"shadow-state"}`, "shadow-state"},
		{"missing reason", `{"action":"hold"}`, "declared hold with a next_mover"},
		{"incomplete dispatch", `{"action":"dispatch","lane_id":"lane-1"}`, "neither a dispatch"},
		{"declared hold", `{"action":"hold","reason":"stale-base"}`, ""},
		{"dispatch", `{"action":"dispatch","lane_id":"lane-1","run_request":{"run_id":"run-1"}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decisions []record.Envelope
			if tc.payload != "" {
				decisions = append(decisions, record.Envelope{Subject: &record.Subject{Kind: "item", ID: id}, Payload: json.RawMessage(tc.payload)})
			}
			err := CheckQueuedPlan([]string{id}, decisions)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("CheckQueuedPlan = %v, want error naming %s and %q", err, id, tc.wantError)
			}
		})
	}
}
