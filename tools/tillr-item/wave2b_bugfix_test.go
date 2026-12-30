package main_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStateResolvesViaArtifacts(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES('item-a', 'Item A', 'in-queue', 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	out, err := exec.Command(itemBin(t), "state", "--store", path, "--item", "item-a", "--state", "resolved-elsewhere", "--reason", "verified", "--by", "owner", "--resolves-via", "artifacts:/tmp/out").CombinedOutput()
	if err != nil {
		t.Fatalf("state --resolves-via artifacts:/tmp/out failed (%v): %s", err, out)
	}
}

func TestShowIncludesGraphRevisionRejections(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES('item-a', 'Item A', 'in-queue', 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE graph_revisions (revision_id INTEGER PRIMARY KEY AUTOINCREMENT, item_id TEXT NOT NULL, attempt INTEGER NOT NULL, proposing_run TEXT NOT NULL UNIQUE, proposing_node TEXT NOT NULL, target TEXT NOT NULL, workflow TEXT NOT NULL, rule TEXT NOT NULL, detail TEXT NOT NULL, before_graph TEXT NOT NULL, after_graph TEXT NOT NULL, before_nodes INTEGER NOT NULL, after_nodes INTEGER NOT NULL, recorded_at INTEGER NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO graph_revisions(item_id, attempt, proposing_run, proposing_node, target, workflow, rule, detail, before_graph, after_graph, before_nodes, after_nodes, recorded_at) VALUES('item-a', 1, 'run-1', 'scope', 'investigate', 'tracks@v1', 'proposal-workflow-untracked', 'not tracked', '{}', '{}', 2, 2, 1000)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	out, err := exec.Command(itemBin(t), "show", "--store", path, "--root", root, "--item", "item-a").CombinedOutput()
	if err != nil {
		t.Fatalf("show failed (%v): %s", err, out)
	}
	if !strings.Contains(string(out), "proposal-workflow-untracked") {
		t.Fatalf("show output missing graph_revision_rejections: %s", out)
	}
}

func TestRequestNonLandingCharterAndMixedSeatPreflight(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	charterDir := filepath.Join(root, "charters", "deep-research")
	wfDir := filepath.Join(charterDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defJSON := `{
		"definition": "deep-research",
		"version": 1,
		"states": ["in-queue", "blocked", "confirmed", "closed"],
		"ready": "in-queue",
		"blocked": "blocked",
		"closed": "closed",
		"finished": ["confirmed", "closed"],
		"transitions": [{"from": "in-queue", "to": "confirmed"}],
		"prerequisites": [],
		"completes": "hook",
		"retention": "keep",
		"hooks": {"argv": ["true"], "names": ["complete-item"]}
	}`
	if err := os.WriteFile(filepath.Join(charterDir, "definition.json"), []byte(defJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	wfJSON := `{"name":"deep-research","version":2,"stages":[{"id":"scope","kind":"agent","seat":"scout","access":"read_only"}],"edges":[]}`
	if err := os.WriteFile(filepath.Join(wfDir, "deep-research@v2.json"), []byte(wfJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_CHARTER_PATH", filepath.Join(root, "charters"))

	hookStore := filepath.Join(root, "hook.db")
	s, err := store.Open(ctx, hookStore, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, []byte(defJSON)); err != nil {
		t.Fatal(err)
	}
	s.Close()

	out, err := exec.Command(itemBin(t), "request", "--store", hookStore, "--root", root, "--title", "Research topic", "--body", "Investigate topic X.").CombinedOutput()
	if err != nil {
		t.Fatalf("request on hook charter failed (%v): %s", err, out)
	}
	var env struct {
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env.Payload), `"workflow":"deep-research@v2"`) {
		t.Fatalf("expected charter default workflow deep-research@v2, got: %s", env.Payload)
	}

	// Mixed-seat preflight: build request asking to edit docs/design/*.md routes to design.
	stdRoot := t.TempDir()
	stdStore := filepath.Join(stdRoot, "std.db")
	s2, err := store.Open(ctx, stdStore, true)
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
	cmd := exec.Command(itemBin(t), "request", "--store", stdStore, "--root", stdRoot, "--title", "Update design doc", "--body", "Please update docs/design/foo.md to match the new schema.")
	rawOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mixed-seat request failed: %v\n%s", err, rawOut)
	}
	if !strings.Contains(string(rawOut), `"seat":"design"`) {
		t.Fatalf("expected mixed-seat request to route to design seat, got: %s", rawOut)
	}
}
