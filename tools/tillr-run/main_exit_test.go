package main

import (
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
)

func TestRunExitTimedOutAndPaused(t *testing.T) {
	mkEnv := func(state string) record.Envelope {
		raw, err := json.Marshal(run.Record{RunID: "r1", LaneID: "l1", Backend: "fixture", State: state})
		if err != nil {
			t.Fatal(err)
		}
		return record.Envelope{Kind: run.RecordKind, Payload: raw}
	}
	if got := runExit(mkEnv(run.StateTimedOut)); got != wallExpired {
		t.Fatalf("runExit(timed-out) = %d, want %d", got, wallExpired)
	}
	if got := runExit(mkEnv(run.StatePaused)); got != 0 {
		t.Fatalf("runExit(paused) = %d, want 0", got)
	}
}
