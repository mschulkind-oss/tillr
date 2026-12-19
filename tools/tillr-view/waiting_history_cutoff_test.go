package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// askFixed is a planner answer that the history split reads, as the live planner would give it.
func askFixed(raw string, err error) func() (json.RawMessage, []waitingRow, error) {
	return func() (json.RawMessage, []waitingRow, error) {
		if err != nil {
			return nil, nil, err
		}
		return json.RawMessage(raw), nil, nil
	}
}

const (
	historyReached  = `{"summary":{"above_cutoff":{"running":1,"ready":0,"stuck_held":0,"blocked":0},"below_cutoff":{"held":2}}}`
	historyStalled  = `{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0,"stuck_held_ids":["item-a","item-b"]},"below_cutoff":{"held":1}}}`
	historyNoCutoff = `{"summary":{"held":{}}}`
)

// Cutoff reached: the split line is printed with no banner, as on the live path.
func TestWaitingHistoryTextCutoffReached(t *testing.T) {
	var buf bytes.Buffer
	if err := writeCutoffSplitText(&buf, historyCutoffSplit(askFixed(historyReached, nil))); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "Cutoff split: above cutoff [running 1, ready 0, stuck 0, blocked 0]; below cutoff [held 2]") {
		t.Fatalf("reached text = %q, want split line", out)
	}
	if strings.Contains(out, "Cutoff NOT reached") {
		t.Fatalf("reached text = %q, want no banner", out)
	}
}

// Cutoff stalled: the split line and the Cutoff NOT reached banner are printed.
func TestWaitingHistoryTextCutoffStalled(t *testing.T) {
	var buf bytes.Buffer
	if err := writeCutoffSplitText(&buf, historyCutoffSplit(askFixed(historyStalled, nil))); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "above cutoff [running 0, ready 0, stuck 2, blocked 0]; below cutoff [held 1]") {
		t.Fatalf("stalled text = %q, want split line", out)
	}
	if !strings.Contains(out, "Cutoff NOT reached: 2 items stuck in holds above cutoff") {
		t.Fatalf("stalled text = %q, want banner", out)
	}
}

// No active cutoff: neither the split nor the banner is printed.
func TestWaitingHistoryTextNoCutoff(t *testing.T) {
	var buf bytes.Buffer
	if err := writeCutoffSplitText(&buf, historyCutoffSplit(askFixed(historyNoCutoff, nil))); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("no-cutoff text = %q, want nothing", buf.String())
	}
}

// A planner that cannot answer (older store) gives no split, and the rows still print.
func TestWaitingHistorySplitUnreadableStillNil(t *testing.T) {
	if split := historyCutoffSplit(askFixed("", errors.New("planner unavailable"))); split != nil {
		t.Fatalf("unreadable split = %+v, want nil", split)
	}
	if split := historyCutoffSplit(askFixed("not json", nil)); split != nil {
		t.Fatalf("malformed split = %+v, want nil", split)
	}
}

// --json while a cutoff is active carries cutoff_split next to the rows; without one it is a bare array.
func TestWaitingHistoryJSONCutoff(t *testing.T) {
	var buf bytes.Buffer
	split := historyCutoffSplit(askFixed(historyStalled, nil))
	if err := encodeWaitingJSON(&buf, split, []waitingRow{{ItemID: "item-x"}}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		CutoffSplit *struct {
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
		t.Fatalf("history --json object: %v (%s)", err, buf.String())
	}
	if got.CutoffSplit == nil || got.CutoffSplit.AboveCutoff.StuckHeld != 2 || got.CutoffSplit.BelowCutoff.Held != 1 || len(got.Rows) != 1 {
		t.Fatalf("history --json = %s, want stuck 2, below 1, one row", buf.String())
	}
}

func TestWaitingHistoryJSONNoCutoffKeepsArray(t *testing.T) {
	var buf bytes.Buffer
	split := historyCutoffSplit(askFixed(historyNoCutoff, nil))
	if err := encodeWaitingJSON(&buf, split, []waitingRow{{ItemID: "item-x"}}); err != nil {
		t.Fatal(err)
	}
	var rows []waitingRow
	if err := json.Unmarshal(buf.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("history --json without cutoff = %s, want bare row array", buf.String())
	}
}
