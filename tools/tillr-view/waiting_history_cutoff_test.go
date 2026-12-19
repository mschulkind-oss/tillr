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

// splitFixed reads the split from one fixed planner answer, as the history face does while a cutoff is active.
func splitFixed(raw string, err error) (*cutoffSplit, string) {
	return cutoffSplitFrom(askFixed(raw, err))
}

const (
	historyReached  = `{"summary":{"above_cutoff":{"running":1,"ready":0,"stuck_held":0,"blocked":0},"below_cutoff":{"held":2}}}`
	historyStalled  = `{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0,"stuck_held_ids":["item-a","item-b"]},"below_cutoff":{"held":1}}}`
	historyNoCutoff = `{"summary":{"held":{}}}`
)

// Cutoff reached: the split line is printed with no banner, as on the live path.
func TestWaitingHistoryTextCutoffReached(t *testing.T) {
	var buf bytes.Buffer
	split, fault := splitFixed(historyReached, nil)
	if err := writeCutoffSplitText(&buf, split, fault); err != nil {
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
	split, fault := splitFixed(historyStalled, nil)
	if err := writeCutoffSplitText(&buf, split, fault); err != nil {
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
	if err := writeCutoffSplitText(&buf, nil, ""); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("no-cutoff text = %q, want nothing", buf.String())
	}
}

// A planner that cannot answer gives a fault naming its reason, not a silent nil; the rows still print.
func TestWaitingHistorySplitUnreadableReportsFault(t *testing.T) {
	split, fault := splitFixed("", errors.New("planner unavailable"))
	if split != nil || fault != "planner unavailable" {
		t.Fatalf("unreadable split = %+v fault %q, want nil and the planner error", split, fault)
	}
	split, fault = splitFixed("not json", nil)
	if split != nil || fault != "planner answer has no above_cutoff" {
		t.Fatalf("malformed split = %+v fault %q, want nil and the missing above_cutoff", split, fault)
	}
	var buf bytes.Buffer
	if err := writeCutoffSplitText(&buf, nil, "planner unavailable"); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != "Cutoff split unavailable: planner unavailable\n" {
		t.Fatalf("unavailable text = %q", got)
	}
}

// --json while a cutoff is active carries cutoff_split next to the rows; without one it is a bare array.
func TestWaitingHistoryJSONCutoff(t *testing.T) {
	var buf bytes.Buffer
	split, fault := splitFixed(historyStalled, nil)
	if err := encodeWaitingJSON(&buf, split, fault, []waitingRow{{ItemID: "item-x"}}); err != nil {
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

// An unreadable split while a cutoff is active keeps the envelope with cutoff_split null and the fault.
func TestWaitingHistoryJSONCutoffFault(t *testing.T) {
	var buf bytes.Buffer
	split, fault := splitFixed("", errors.New("planner unavailable"))
	if err := encodeWaitingJSON(&buf, split, fault, []waitingRow{{ItemID: "item-x"}}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		CutoffSplit      *json.RawMessage `json:"cutoff_split"`
		CutoffSplitFault string           `json:"cutoff_split_fault"`
		Rows             []waitingRow     `json:"rows"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("history --json object: %v (%s)", err, buf.String())
	}
	if got.CutoffSplit != nil || got.CutoffSplitFault != "planner unavailable" || len(got.Rows) != 1 {
		t.Fatalf("history --json = %s, want cutoff_split null, the fault, one row", buf.String())
	}
}

func TestWaitingHistoryJSONNoCutoffKeepsArray(t *testing.T) {
	var buf bytes.Buffer
	if err := encodeWaitingJSON(&buf, nil, "", []waitingRow{{ItemID: "item-x"}}); err != nil {
		t.Fatal(err)
	}
	var rows []waitingRow
	if err := json.Unmarshal(buf.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("history --json without cutoff = %s, want bare row array", buf.String())
	}
}
