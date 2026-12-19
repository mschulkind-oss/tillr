package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

// waiting --json while a cutoff is active goes through encodeWaitingJSON, the same writer the
// JSON branch of waitingFace uses. Reached (no stuck holds above) and stalled (stuck holds above)
// both carry above_cutoff and below_cutoff next to the rows.
func TestWaitingJSONCarriesCutoffSplit(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantStuck int
		wantBelow int
	}{
		{"reached", `{"summary":{"above_cutoff":{"running":1,"ready":0,"stuck_held":0,"blocked":0},"below_cutoff":{"held":2}}}`, 0, 2},
		{"stalled", `{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0,"stuck_held_ids":["item-a","item-b"]},"below_cutoff":{"held":1}}}`, 2, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			split := cutoffSplitOf(json.RawMessage(tc.raw))
			if split == nil {
				t.Fatal("cutoffSplitOf = nil, want split")
			}
			var buf bytes.Buffer
			if err := encodeWaitingJSON(&buf, split, "", []waitingRow{{ItemID: "item-x"}}); err != nil {
				t.Fatal(err)
			}
			var got struct {
				CutoffSplit struct {
					AboveCutoff struct {
						StuckHeld int `json:"stuck_held"`
					} `json:"above_cutoff"`
					BelowCutoff struct {
						Held int `json:"held"`
					} `json:"below_cutoff"`
				} `json:"cutoff_split"`
				Rows []waitingRow `json:"rows"`
			}
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("waiting --json object: %v (%s)", err, buf.String())
			}
			if got.CutoffSplit.AboveCutoff.StuckHeld != tc.wantStuck || got.CutoffSplit.BelowCutoff.Held != tc.wantBelow {
				t.Fatalf("waiting --json split = %s, want stuck %d below %d", buf.String(), tc.wantStuck, tc.wantBelow)
			}
			if len(got.Rows) != 1 || got.Rows[0].ItemID != "item-x" {
				t.Fatalf("waiting --json rows = %s", buf.String())
			}
		})
	}
}

// Without a cutoff the split is nil and the waiting answer keeps its bare array shape.
func TestWaitingJSONWithoutCutoffKeepsArray(t *testing.T) {
	var buf bytes.Buffer
	if err := encodeWaitingJSON(&buf, nil, "", []waitingRow{{ItemID: "item-x"}}); err != nil {
		t.Fatal(err)
	}
	var rows []waitingRow
	if err := json.Unmarshal(buf.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("waiting --json without cutoff = %s, want bare row array", buf.String())
	}
}
