package main_test

import (
	"encoding/json"
	"testing"
)

func TestRequestFaceRecordsSeatWorkflowAndNode(t *testing.T) {
	dir := scratch(t, "request-seat")
	adapter, _, _ := recordingAdapter(t, dir)
	policy := policyFile(t, dir, adapter)

	code, out := run(t, "request", "--policy", policy, "--backend", "fixture",
		"--item", "item_042", "--lane", "lane_1", "--run", "run_seat_042",
		"--seat", "edit", "--workflow", "work", "--node", "work/piece-run-record",
		"--now", "2026-11-20T00:00:00Z")
	if code != 0 {
		t.Fatalf("request exited %d: %s", code, out)
	}
	var env struct {
		Payload struct {
			Seat     string `json:"seat"`
			Workflow string `json:"workflow"`
			Node     string `json:"node"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("unmarshal request: %v\n%s", err, out)
	}
	if env.Payload.Seat != "edit" || env.Payload.Workflow != "work" || env.Payload.Node != "work/piece-run-record" {
		t.Fatalf("request payload = %+v, want seat=edit workflow=work node=work/piece-run-record", env.Payload)
	}
}

func TestRequestFaceAttemptFlagAndRefusal(t *testing.T) {
	dir := scratch(t, "request-attempt")
	adapter, _, _ := recordingAdapter(t, dir)
	policy := policyFile(t, dir, adapter)

	code, out := run(t, "request", "--policy", policy, "--backend", "fixture",
		"--item", "item_042", "--lane", "lane_1", "--run", "run_att_042",
		"--attempt", "5", "--now", "2026-11-20T00:00:00Z")
	if code != 0 {
		t.Fatalf("request with --attempt 5 exited %d: %s", code, out)
	}
	var withAttempt struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(out, &withAttempt); err != nil {
		t.Fatalf("unmarshal request: %v\n%s", err, out)
	}
	if got, ok := withAttempt.Payload["attempt"].(float64); !ok || got != 5 {
		t.Fatalf("payload.attempt = %v, want 5", withAttempt.Payload["attempt"])
	}

	code, out = run(t, "request", "--policy", policy, "--backend", "fixture",
		"--item", "item_042", "--lane", "lane_1", "--run", "run_att_042_zero",
		"--now", "2026-11-20T00:00:00Z")
	if code != 0 {
		t.Fatalf("request without --attempt exited %d: %s", code, out)
	}
	var withoutAttempt struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(out, &withoutAttempt); err != nil {
		t.Fatalf("unmarshal request: %v\n%s", err, out)
	}
	if _, present := withoutAttempt.Payload["attempt"]; present {
		t.Fatalf("payload.attempt unexpectedly present when --attempt omitted: %v", withoutAttempt.Payload["attempt"])
	}

	code, out = run(t, "request", "--policy", policy, "--backend", "fixture",
		"--item", "item_042", "--lane", "lane_1", "--run", "run_att_042_neg",
		"--attempt", "-1", "--now", "2026-11-20T00:00:00Z")
	if code != 2 {
		t.Fatalf("request with --attempt -1 exited %d, want 2: %s", code, out)
	}
}
