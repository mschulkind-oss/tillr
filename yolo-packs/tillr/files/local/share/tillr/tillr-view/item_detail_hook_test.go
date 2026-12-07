package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func setDefinitionWithDetailHook(t *testing.T, storePath, completes, hookScript string, includeDetail bool) {
	t.Helper()
	names := []string{"complete-item"}
	if completes == "landing" {
		names = []string{"gate"}
	}
	if includeDetail {
		names = append(names, "detail")
	}
	def := map[string]any{
		"definition": "test-detail",
		"version":    1,
		"states":     []string{"not-started", "in-queue", "blocked", "closed", "landed"},
		"ready":      "in-queue",
		"blocked":    "blocked",
		"closed":     "closed",
		"finished":   []string{"landed"},
		"transitions": []map[string]string{
			{"from": "not-started", "to": "in-queue"},
			{"from": "in-queue", "to": "blocked"},
			{"from": "in-queue", "to": "closed"},
			{"from": "in-queue", "to": "landed"},
			{"from": "blocked", "to": "in-queue"},
			{"from": "blocked", "to": "closed"},
			{"from": "closed", "to": "in-queue"},
		},
		"prerequisites":  []string{},
		"completes":      completes,
		"retention":      "keep",
		"brief_template": "",
		"hooks": map[string]any{
			"argv":  []string{hookScript},
			"names": names,
		},
	}
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
}

func writeHookScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestItemDetailHookOutcomes(t *testing.T) {
	t.Run("absent when body_ref is empty", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = '' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, "exit 99\n")
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "absent" {
			t.Fatalf("status = %v, want absent (%s)", data["status"], raw)
		}
	})

	t.Run("absent when hooks.names omits detail", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, "exit 99\n")
		setDefinitionWithDetailHook(t, h.store, "hook", hook, false)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "absent" {
			t.Fatalf("status = %v, want absent (%s)", data["status"], raw)
		}
	})

	t.Run("ok returns payload and passes flags", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		argsFile := filepath.Join(t.TempDir(), "args.txt")
		hook := writeHookScript(t, `
printf '%s\n' "$@" > "`+argsFile+`"
cat <<'EOF'
{"record_version":1,"kind":"item.detail","id":"det-1","producer":{"system":"tillr","utility":"test","version":"1"},"created_at":"2026-12-02T00:00:00Z","payload":{"summary":"found 2 issues","count":2}}
EOF
`)
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "ok" {
			t.Fatalf("status = %v, want ok (%s)", data["status"], raw)
		}
		payload := data["payload"].(map[string]any)
		if payload["summary"] != "found 2 issues" || payload["count"] != float64(2) {
			t.Fatalf("payload = %v, want summary and count", payload)
		}
		gotArgs, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		wantArgs := "detail\n--body-ref\nfinding:42\n--root\n" + h.srv.root + "\n"
		if string(gotArgs) != wantArgs {
			t.Fatalf("hook args = %q, want %q", string(gotArgs), wantArgs)
		}
	})

	t.Run("exit 1 returns none", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, "exit 1\n")
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "none" {
			t.Fatalf("status = %v, want none (%s)", data["status"], raw)
		}
	})

	t.Run("exit >= 2 returns fault", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, "echo 'boom' >&2\nexit 2\n")
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "fault" || data["detail"] == "" {
			t.Fatalf("data = %v, want fault with detail (%s)", data, raw)
		}
	})

	t.Run("malformed JSON returns fault", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, "printf '{not json'\n")
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "fault" || data["detail"] == "" {
			t.Fatalf("data = %v, want fault with detail (%s)", data, raw)
		}
	})

	t.Run("wrong envelope kind returns fault", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, `
cat <<'EOF'
{"record_version":1,"kind":"other.kind","id":"det-1","producer":{"system":"tillr","utility":"test","version":"1"},"created_at":"2026-12-02T00:00:00Z","payload":{"ok":true}}
EOF
`)
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "fault" || data["detail"] == "" {
			t.Fatalf("data = %v, want fault with detail (%s)", data, raw)
		}
	})

	t.Run("timeout returns fault", func(t *testing.T) {
		h := newServeHarness(t)
		h.srv.detailHookTimeout = 50 * time.Millisecond
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		hook := writeHookScript(t, "exec sleep 1\n")
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, body, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		data := body["data"].(map[string]any)
		if data["status"] != "fault" || data["detail"] == "" {
			t.Fatalf("data = %v, want fault with detail (%s)", data, raw)
		}
	})

	t.Run("unknown item returns 404 item-not-found", func(t *testing.T) {
		h := newServeHarness(t)
		status, body, raw := h.get("/api/v1/items/does-not-exist/detail")
		if status != 404 {
			t.Fatalf("GET detail = %d, want 404: %s", status, raw)
		}
		errObj := body["error"].(map[string]any)
		if errObj["code"] != codeItemNotFound {
			t.Fatalf("error code = %v, want %s", errObj["code"], codeItemNotFound)
		}
	})
}

func TestItemDetailHookGitCeilingIsolation(t *testing.T) {
	t.Run("non-landing store sets GIT_CEILING_DIRECTORIES", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		t.Setenv("GIT_CEILING_DIRECTORIES", "/unrelated/ceiling")
		envFile := filepath.Join(t.TempDir(), "ceiling.txt")
		hook := writeHookScript(t, `
printf '%s' "${GIT_CEILING_DIRECTORIES:-}" > "`+envFile+`"
exit 1
`)
		setDefinitionWithDetailHook(t, h.store, "hook", hook, true)

		status, _, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		got, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		absRoot, err := filepath.Abs(h.srv.root)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Dir(absRoot)
		if string(got) != want {
			t.Fatalf("GIT_CEILING_DIRECTORIES = %q, want %q", string(got), want)
		}
	})

	t.Run("landing store does not override GIT_CEILING_DIRECTORIES", func(t *testing.T) {
		h := newServeHarness(t)
		h.exec(`UPDATE items SET body_ref = 'finding:42' WHERE item_id = 'item-seed-02'`)
		t.Setenv("GIT_CEILING_DIRECTORIES", "/keep/ceiling")
		envFile := filepath.Join(t.TempDir(), "ceiling.txt")
		hook := writeHookScript(t, `
printf '%s' "${GIT_CEILING_DIRECTORIES:-}" > "`+envFile+`"
exit 1
`)
		setDefinitionWithDetailHook(t, h.store, "landing", hook, true)

		status, _, raw := h.get("/api/v1/items/item-seed-02/detail")
		if status != 200 {
			t.Fatalf("GET detail = %d: %s", status, raw)
		}
		got, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "/keep/ceiling" {
			t.Fatalf("GIT_CEILING_DIRECTORIES = %q, want /keep/ceiling", string(got))
		}
	})
}
