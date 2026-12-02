package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func setupDenyListRepo(t *testing.T, reason string) (root, dbPath string) {
	t.Helper()
	root = scratch(t, "deny-list-repo")
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	policy := `{"entries":[{"path":"vendor/legacy","reason":"` + reason + `"},{"path":".tillr","reason":"the store and lane state belong to the loop"}]}`
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "deny-list.json"), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath = filepath.Join(root, ".tillr", "state.db")
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	return root, dbPath
}

func TestCLIApplyAndRequestEnforceRepositoryDenyList(t *testing.T) {
	const denyReason = "generated upstream snapshot; edit the generator instead"
	root, dbPath := setupDenyListRepo(t, denyReason)

	// 1. `apply` refuses an item record whose allowed_paths falls under vendor/legacy,
	// resolving the repository from <root>/.tillr/state.db without needing --root.
	deniedPayload := map[string]any{
		"item_id":       "item-denied-cli",
		"title":         "Edit forbidden vendor snapshot",
		"state":         "in-queue",
		"allowed_paths": []string{"vendor/legacy/api.go"},
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "the first criterion", "state": "open"}},
		"blocked_by":    []string{},
	}
	recPath := filepath.Join(scratch(t, "rec"), "denied.json")
	if err := os.WriteFile(recPath, []byte(envelope(t, "item.record", "rec-denied", deniedPayload)), 0o644); err != nil {
		t.Fatal(err)
	}
	allowApplyInCharterIfUnset(t, dbPath)
	code, out := run(t, "apply", "--store", dbPath, "--input", recPath, "--now", "2026-11-30T10:00:00Z")
	if code != 1 {
		t.Fatalf("apply denied path: exit=%d, want 1; out=%s", code, out)
	}
	var rejEnv struct {
		Kind    string `json:"kind"`
		Payload struct {
			ItemID string `json:"item_id"`
			Rule   string `json:"rule"`
			Reason string `json:"reason"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &rejEnv); err != nil {
		t.Fatalf("unmarshal rejection: %v\n%s", err, out)
	}
	if rejEnv.Kind != "item.rejection" || rejEnv.Payload.Rule != "denied-path" || rejEnv.Payload.ItemID != "item-denied-cli" {
		t.Fatalf("unexpected rejection envelope: %+v", rejEnv)
	}
	if !strings.Contains(rejEnv.Payload.Reason, denyReason) {
		t.Fatalf("rejection reason %q missing deny-list reason %q", rejEnv.Payload.Reason, denyReason)
	}

	// 2. `apply` files an item with no path under the deny list unchanged (even when prose
	// warns not to touch the denied path).
	cleanPayload := map[string]any{
		"item_id":       "item-clean-cli",
		"title":         "Update service; do not touch vendor/legacy",
		"state":         "in-queue",
		"allowed_paths": []string{"tools/tillr-item/"},
		"criteria":      []map[string]any{{"criterion_id": "c1", "text": "leaves vendor/legacy untouched", "state": "open"}},
		"blocked_by":    []string{},
	}
	cleanPath := filepath.Join(scratch(t, "rec"), "clean.json")
	if err := os.WriteFile(cleanPath, []byte(envelope(t, "item.record", "rec-clean", cleanPayload)), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = run(t, "apply", "--store", dbPath, "--input", cleanPath, "--now", "2026-11-30T10:01:00Z")
	if code != 0 {
		t.Fatalf("apply clean path: exit=%d, want 0; out=%s", code, out)
	}
	var applied struct {
		Payload struct {
			ItemID       string   `json:"item_id"`
			Title        string   `json:"title"`
			State        string   `json:"state"`
			AllowedPaths []string `json:"allowed_paths"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &applied); err != nil {
		t.Fatalf("unmarshal applied: %v\n%s", err, out)
	}
	if applied.Payload.ItemID != "item-clean-cli" || applied.Payload.State != "in-queue" || !reflect.DeepEqual(applied.Payload.AllowedPaths, []string{"tools/tillr-item/"}) {
		t.Fatalf("unexpected applied item: %+v", applied.Payload)
	}

	// 3. `request` refuses --path under vendor/legacy with the entry's reason before writing,
	// and then accepts the exact same words when re-run without a denied path.
	const words = "Update request handler; do not touch vendor/legacy.\n"
	code, reqOut := requestRun(t, words, "--store", dbPath, "--root", root, "--title", "Request with denied path", "--path", "vendor/legacy/sub", "--now", "2026-11-30T10:02:00Z")
	if code != 1 || !strings.Contains(reqOut, `"rule":"denied-path"`) || !strings.Contains(reqOut, denyReason) {
		t.Fatalf("request denied --path: exit=%d out=%s", code, reqOut)
	}
	if strings.Contains(reqOut, "deprecated and ignored") {
		t.Fatalf("refused --path must not claim --path was ignored: %s", reqOut)
	}

	code, reqOut = requestRun(t, words, "--store", dbPath, "--root", root, "--title", "Request with clean path", "--path", "tools/tillr-item/", "--now", "2026-11-30T10:03:00Z")
	if code != 0 || !strings.Contains(reqOut, `"kind":"item.request"`) {
		t.Fatalf("request clean --path after refusal: exit=%d out=%s", code, reqOut)
	}
}
