package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// questionWaitBodies are the exact bodies the observatory's Release, Release all and Hold
// controls post (web/tests/question-holds.test.tsx asserts the UI sends these bytes'
// objects), so this file proves the server accepts what the UI sends.
func questionWaitBodies(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "question-wait-bodies.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bodies map[string]json.RawMessage
	if err := json.Unmarshal(raw, &bodies); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"drop", "none", "add"} {
		if _, ok := bodies[op]; !ok {
			t.Fatalf("fixture lacks the %s body", op)
		}
	}
	return bodies
}

func TestQuestionWaitRequestAcceptsTheUIBodiesAndRequiresAReason(t *testing.T) {
	for op, body := range questionWaitBodies(t) {
		got, err := parseQuestionWaitRequest(body)
		if err != nil || got.Op != op || got.Reason == "" {
			t.Fatalf("%s: %+v %v", op, got, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		for _, reason := range []any{nil, "", "   "} {
			if reason == nil {
				delete(fields, "reason")
			} else {
				fields["reason"] = reason
			}
			stripped, _ := json.Marshal(fields)
			if _, err := parseQuestionWaitRequest(stripped); err == nil || err.Error() != "reason is required" {
				t.Fatalf("%s with reason %q: %v", op, reason, err)
			}
		}
	}
}

func TestQuestionWaitHTTPIsWriteGatedValidatedAndRunsTheWriter(t *testing.T) {
	const path = "/api/v1/items/item-seed-06/question-wait"
	bodies := questionWaitBodies(t)
	_, readonly := placeServer(t, false, "")
	status, body := postPlace(t, readonly, path, string(bodies["none"]), "application/json", "")
	if status != 405 || body["error"].(map[string]any)["code"] != "read-only" {
		t.Fatalf("read-only server: %d %v", status, body)
	}
	bin := filepath.Join(t.TempDir(), "tillr-item")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = "../tillr-item"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	_, srv := placeServer(t, true, bin)
	for _, b := range []string{
		`{"op":"add","ref":"docs/x.md#OQ-1"}`,
		`{"op":"drop","ref":"docs/x.md#OQ-1","reason":"  "}`,
		`{"op":"add","reason":"r"}`,
		`{"op":"sideways","reason":"r"}`,
		`{"op":"none","ref":"a#b","reason":"r"}`,
		`{"op":"none","reason":"r","extra":1}`,
		`{"op":"drop","ref":"docs/x.md#OQ-1","reason":"r","quote":"q"}`,
	} {
		status, body := postPlace(t, srv, path, b, "application/json", "")
		if status != 400 || body["error"].(map[string]any)["code"] != "bad-request" {
			t.Fatalf("%s: %d %v", b, status, body)
		}
	}
	status, body = postPlace(t, srv, "/api/v1/items/item-nope/question-wait", string(bodies["none"]), "application/json", "")
	if status != 404 || body["error"].(map[string]any)["code"] != "unknown-item" {
		t.Fatalf("unknown item: %d %v", status, body)
	}
	for _, op := range []string{"add", "drop", "none"} {
		var sent map[string]any
		_ = json.Unmarshal(bodies[op], &sent)
		status, body = postPlace(t, srv, path, string(bodies[op]), "application/json", "http://localhost:4318")
		data, _ := body["data"].(map[string]any)
		if status != 200 || data["item_id"] != "item-seed-06" || data["actor"] != "owner" || data["op"] != op || data["reason"] != sent["reason"] {
			t.Fatalf("%s: %d %v", op, status, body)
		}
	}
}
