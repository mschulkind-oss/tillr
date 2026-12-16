package main

import (
	"bytes"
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

// TestWaitingGitLeanCharterRendersQueuedBlockedClosed runs the waiting face against a store
// initialized with the shipped git-lean charter, holding a queued, a blocked and a closed item.
// The blocked item's reason must reach both the human text and the JSON rows, and the face must
// exit 0 with nothing on stderr.
func TestWaitingGitLeanCharterRendersQueuedBlockedClosed(t *testing.T) {
	h := newServeHarness(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "tillr", "charters", "git-lean", "definition.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), h.store, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	const reason = "c1 contradicts the API"
	h.exec(`UPDATE items SET state = 'in-queue' WHERE item_id = 'item-seed-04'`)
	h.exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-seed-06'`)
	h.exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-seed-02'`)
	h.exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1000,'item.conflict','item','item-seed-02',?)`,
		`{"conflict_id":"conflict-git-lean","item_id":"item-seed-02","run_id":"worker","body_ref":"docs/work.md#work","text":"`+reason+`","blocked_criteria":["c1"],"status":"raised","waiting_on":"design"}`)

	bin := builtViewBinary(t)

	jsonCmd := exec.Command(bin, "waiting", "--history", "--store", h.store, "--root", h.dir, "--json")
	var jsonStderr bytes.Buffer
	jsonCmd.Stderr = &jsonStderr
	jsonOut, err := jsonCmd.Output()
	if err != nil {
		t.Fatalf("waiting --json on git-lean store: %v\n%s", err, jsonStderr.String())
	}
	if jsonStderr.Len() != 0 {
		t.Fatalf("waiting --json wrote stderr:\n%s", jsonStderr.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(jsonOut, &rows); err != nil {
		t.Fatalf("waiting --json is not a JSON row array: %v\n%s", err, jsonOut)
	}
	found := false
	for _, row := range rows {
		if row["item_id"] == "item-seed-02" {
			found = true
			if why, _ := row["why"].(string); !strings.Contains(why, reason) {
				t.Fatalf("blocked row why = %q, want it to contain %q", why, reason)
			}
		}
	}
	if !found {
		t.Fatalf("waiting --json has no row for blocked item-seed-02:\n%s", jsonOut)
	}

	textCmd := exec.Command(bin, "waiting", "--history", "--store", h.store, "--root", h.dir)
	var textStderr bytes.Buffer
	textCmd.Stderr = &textStderr
	textOut, err := textCmd.Output()
	if err != nil {
		t.Fatalf("waiting on git-lean store: %v\n%s", err, textStderr.String())
	}
	if textStderr.Len() != 0 || strings.Contains(string(textOut), "panic") {
		t.Fatalf("waiting wrote stderr or panicked:\n%s%s", textStderr.String(), textOut)
	}
	if !strings.Contains(string(textOut), reason) {
		t.Fatalf("waiting text missing blocked reason %q:\n%s", reason, textOut)
	}
}

// TestWaitingMissingStoreFailsCleanly is the negative control: a store path that does not
// exist must fail non-zero without a panic.
func TestWaitingMissingStoreFailsCleanly(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-state.db")
	cmd := exec.Command(builtViewBinary(t), "waiting", "--history", "--store", missing, "--root", t.TempDir(), "--json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() == 0 {
		t.Fatalf("waiting --store <missing> error = %v, want non-zero exit\n%s", err, out)
	}
	if strings.Contains(stderr.String(), "panic") || strings.Contains(stderr.String(), "goroutine ") {
		t.Fatalf("waiting --store <missing> panicked:\n%s", stderr.String())
	}
}
