package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/store"
)

// initGitLeanStore creates the store and records the git-lean charter in its meta table,
// the row tillr/definition reads. This module does not import tillr/definition, so the
// record is written here in the shape that package decodes.
func initGitLeanStore(t *testing.T, storePath string) {
	t.Helper()
	def := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean", "definition.json")
	content, err := os.ReadFile(def)
	if err != nil {
		t.Fatalf("read git-lean charter: %v", err)
	}
	var head struct {
		Name    string `json:"definition"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(content, &head); err != nil {
		t.Fatalf("decode git-lean charter: %v", err)
	}
	raw, err := json.Marshal(struct {
		Name    string `json:"definition"`
		Version int    `json:"version"`
		Content string `json:"content"`
		SHA256  string `json:"sha256"`
		Default bool   `json:"default"`
	}{head.Name, head.Version, string(content), fmt.Sprintf("%x", sha256.Sum256(content)), false})
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	defer s.Close()
	if err := s.WriteMeta("store.definition", string(raw)); err != nil {
		t.Fatalf("record git-lean charter: %v", err)
	}
}

func TestSyncCleanlyAgainstGitLeanCharterStore(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	binDir := filepath.Join(repo, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(binDir, "fake-adapter")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \""+exe+"\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	toml := `
[intake]
dir = "docs/intake"
paths = ["docs/"]

[[tickets.bridge]]
name = "fake"
adapter = ["./bin/fake-adapter"]
mode = "bidirectional"
actor = "project:tillr/agent"
env_refs = ["TILLR_BRIDGE_TEST_FAKE_ADAPTER", "TILLR_FAKE_ADAPTER_STATE"]
`
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}

	storePath := filepath.Join(repo, ".tillr", "store.db")
	initGitLeanStore(t, storePath)

	t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
	t.Setenv("TILLR_FAKE_ADAPTER_STATE", filepath.Join(t.TempDir(), "state.json"))

	// Sync imports FAKE-1 into the git-lean store.
	var out, errBuf bytes.Buffer
	code := run([]string{"sync", "--repo", repo, "--store", storePath, "--json"}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("sync code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep syncReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode sync json: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].ItemsCreated != 1 || rep.Results[0].Cursor != "1:1" {
		t.Fatalf("unexpected sync report: %+v", rep)
	}

	// Verify the created item uses the git-lean ready state ("in-queue") and is linked.
	ctx := context.Background()
	st, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer st.Close()

	var itemID, itemState string
	var linkCount int
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT item_id, state FROM items LIMIT 1`).Scan(&itemID, &itemState); err != nil {
			return err
		}
		return r.QueryRow(
			`SELECT COUNT(*) FROM external_ticket_links WHERE bridge_name = 'fake' AND external_id = 'FAKE-1' AND item_id = ? AND active = 1`,
			itemID,
		).Scan(&linkCount)
	}); err != nil {
		t.Fatalf("query git-lean store: %v", err)
	}
	if itemState != "in-queue" {
		t.Fatalf("imported item %s state = %q, want %q (git-lean ready state)", itemID, itemState, "in-queue")
	}
	if linkCount != 1 {
		t.Fatalf("active external_ticket_links count = %d, want 1", linkCount)
	}

	// Second sync deduplicates without creating another item.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"sync", "--repo", repo, "--store", storePath, "--json"}, &out, &errBuf, os.LookupEnv)
	if code != contract.ExitOK {
		t.Fatalf("second sync code=%d stderr=%s", code, errBuf.String())
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode second sync json: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].ItemsCreated != 0 || rep.Results[0].Deduplicated != 1 {
		t.Fatalf("unexpected second sync report: %+v", rep)
	}

	// Negative control: syncing an unknown bridge fails with ExitUsage and leaves item count unchanged.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"sync", "--repo", repo, "--store", storePath, "--bridge", "no-such"}, &out, &errBuf, os.LookupEnv); code != contract.ExitUsage {
		t.Fatalf("sync unknown bridge code=%d, want %d", code, contract.ExitUsage)
	}
	var itemCount int
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&itemCount)
	}); err != nil {
		t.Fatalf("count items after negative control: %v", err)
	}
	if itemCount != 1 {
		t.Fatalf("items count after unknown-bridge sync = %d, want 1", itemCount)
	}
}
