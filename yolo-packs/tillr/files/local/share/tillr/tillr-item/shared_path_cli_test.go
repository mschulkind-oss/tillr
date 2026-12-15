package main_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestCLIRequestAndEditSharedPaths drives --shared-path through the request and edit faces:
// a valid glob round-trips through show, and a malformed or deny-listed glob is refused with
// its rule and nothing written.
func TestCLIRequestAndEditSharedPaths(t *testing.T) {
	const denyReason = "generated upstream snapshot; edit the generator instead"
	root, dbPath := setupDenyListRepo(t, denyReason)
	const words = "Bump the shared module; touch go.mod only.\n"

	code, out := requestRun(t, words, "--store", dbPath, "--root", root, "--title", "Shared path request", "--shared-path", "go.mod", "--shared-path", "tools/shared/**", "--now", "2026-11-30T10:00:00Z")
	if code != 0 {
		t.Fatalf("request with valid --shared-path: exit=%d out=%s", code, out)
	}
	var filed struct {
		Payload struct {
			ItemID string `json:"item_id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(out), &filed); err != nil {
		t.Fatalf("unmarshal request envelope: %v\n%s", err, out)
	}
	itemID := filed.Payload.ItemID
	if itemID == "" {
		t.Fatalf("request envelope names no item_id: %s", out)
	}

	code, out2 := requestRun(t, words, "--store", dbPath, "--root", root, "--title", "Malformed shared path", "--shared-path", "/go.mod", "--now", "2026-11-30T10:01:00Z")
	if code != 1 || !strings.Contains(out2, `"rule":"shared-path-invalid"`) {
		t.Fatalf("request with absolute --shared-path: exit=%d out=%s", code, out2)
	}
	code, out2 = requestRun(t, words, "--store", dbPath, "--root", root, "--title", "Denied shared path", "--shared-path", "vendor/legacy/api.go", "--now", "2026-11-30T10:02:00Z")
	if code != 1 || !strings.Contains(out2, `"rule":"denied-path"`) || !strings.Contains(out2, denyReason) {
		t.Fatalf("request with denied --shared-path: exit=%d out=%s", code, out2)
	}

	code, editOut := run(t, "edit", "--store", dbPath, "--root", root, "--item", itemID, "--by", "whale", "--shared-path", "vendor/**", "--now", "2026-11-30T10:03:00Z")
	if code != 1 || !strings.Contains(string(editOut), `"rule":"denied-path"`) {
		t.Fatalf("edit with denied --shared-path: exit=%d out=%s", code, editOut)
	}

	code, editOut = run(t, "edit", "--store", dbPath, "--root", root, "--item", itemID, "--by", "whale", "--shared-path", "Cargo.lock", "--now", "2026-11-30T10:04:00Z")
	if code != 0 {
		t.Fatalf("edit with valid --shared-path: exit=%d out=%s", code, editOut)
	}
	code, showOut := run(t, "show", "--store", dbPath, "--root", root, "--item", itemID)
	if code != 0 || !strings.Contains(string(showOut), `"shared_paths":["Cargo.lock"]`) {
		t.Fatalf("show after edit: exit=%d, want shared_paths [Cargo.lock]; out=%s", code, showOut)
	}
}
