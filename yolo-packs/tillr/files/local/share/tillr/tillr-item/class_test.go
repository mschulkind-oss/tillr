package main_test

import (
	"database/sql"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassCLISwitchesLanePoolAndPreservesItemHistory(t *testing.T) {
	db := filepath.Join(scratch(t, "class-cli"), "state.db")

	blocker := base("item-blocker", "blocking item")
	if code, out := apply(t, db, envelope(t, "item.record", "rec-blocker", blocker)); code != 0 {
		t.Fatalf("apply blocker: %d %s", code, out)
	}
	afterItem := base("item-after", "ordering item")
	if code, out := apply(t, db, envelope(t, "item.record", "rec-after", afterItem)); code != 0 {
		t.Fatalf("apply after: %d %s", code, out)
	}

	target := base("item-target", "switchable item")
	target.State = "in-queue"
	target.Rank = "am"
	target.BlockedBy = []string{"item-blocker"}
	target.Criteria = append(target.Criteria, criterion{CriterionID: "c2", Text: "second criterion", State: "open"})
	if code, out := apply(t, db, envelope(t, "item.record", "rec-target", target)); code != 0 {
		t.Fatalf("apply target: %d %s", code, out)
	}

	// Simulate an existing run/attempt history row and a legacy after edge to confirm both are untouched.
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-target', 'item-after', 'after')`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, attempt INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO runs (run_id, item_id, attempt) VALUES ('run-1', 'item-target', 1)`); err != nil {
		t.Fatal(err)
	}

	code, out := run(t, "class", "--store", db, "--id", "item-target", "--express", "--why", "filed as ordinary by mistake", "--by", "whale", "--now", "2026-12-02T12:00:00Z")
	if code != 0 {
		t.Fatalf("class --express failed (%d): %s", code, out)
	}
	var env struct {
		Kind    string `json:"kind"`
		Payload struct {
			ItemID    string   `json:"item_id"`
			Express   bool     `json:"express"`
			Rank      string   `json:"rank"`
			BlockedBy []string `json:"blocked_by"`
			After     []string `json:"after"`
			Criteria  []any    `json:"criteria"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decode output: %v (%s)", err, out)
	}
	if env.Kind != "item.record" || env.Payload.ItemID != "item-target" || !env.Payload.Express ||
		env.Payload.Rank != "am" || len(env.Payload.Criteria) != 2 ||
		len(env.Payload.BlockedBy) != 1 || env.Payload.BlockedBy[0] != "item-blocker" ||
		len(env.Payload.After) != 1 || env.Payload.After[0] != "item-after" {
		t.Fatalf("unexpected payload after --express: %s", out)
	}

	// Verify item.update event carries author and reason.
	var eventPayload string
	if err := conn.QueryRow(`SELECT payload FROM events WHERE kind = 'item.update' AND object_id = 'item-target' ORDER BY seq DESC LIMIT 1`).Scan(&eventPayload); err != nil {
		t.Fatalf("query item.update event: %v", err)
	}
	var ev map[string]any
	if err := json.Unmarshal([]byte(eventPayload), &ev); err != nil {
		t.Fatal(err)
	}
	if ev["lifecycle_action"] != "class" || ev["lifecycle_reason"] != "filed as ordinary by mistake" || ev["lifecycle_by"] != "whale" || ev["express"] != true {
		t.Fatalf("unexpected item.update payload: %s", eventPayload)
	}

	// Verify --item alias switches back to --ordinary and preserves runs row.
	code, out = run(t, "class", "--store", db, "--item", "item-target", "--ordinary", "--why", "demote back", "--now", "2026-12-02T12:05:00Z")
	if code != 0 {
		t.Fatalf("class --ordinary via --item failed (%d): %s", code, out)
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}
	if env.Payload.Express {
		t.Fatalf("expected express=false, got true: %s", out)
	}
	var runCount int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM runs WHERE item_id = 'item-target'`).Scan(&runCount); err != nil || runCount != 1 {
		t.Fatalf("runs history lost: count=%d err=%v", runCount, err)
	}
}

func TestClassCLIRefusesTerminalAndBadFlags(t *testing.T) {
	db := filepath.Join(scratch(t, "class-refuse"), "state.db")
	for _, st := range []string{"landed", "resolved-elsewhere", "closed"} {
		id := "item-" + st
		p := base(id, "finished")
		if st == "closed" {
			p.State = "in-queue"
			if code, out := apply(t, db, envelope(t, "item.record", "rec-"+id, p)); code != 0 {
				t.Fatalf("apply %s: %d %s", id, code, out)
			}
			if code, out := run(t, "close", "--store", db, "--item", id, "--reason", "done", "--by", "owner", "--now", "2026-12-02T11:00:00Z"); code != 0 {
				t.Fatalf("close %s: %d %s", id, code, out)
			}
		} else {
			p.State = st
			if code, out := apply(t, db, envelope(t, "item.record", "rec-"+id, p)); code != 0 {
				t.Fatalf("apply %s: %d %s", id, code, out)
			}
		}
		code, out := run(t, "class", "--store", db, "--id", id, "--express", "--why", "should fail", "--now", "2026-12-02T12:00:00Z")
		assertRefused(t, code, out, "state-terminal")
	}

	// Usage errors return exit 2.
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"neither-flag", []string{"class", "--store", db, "--id", "item-1", "--why", "reason"}, "exactly one of --express or --ordinary"},
		{"both-flags", []string{"class", "--store", db, "--id", "item-1", "--express", "--ordinary", "--why", "reason"}, "exactly one of --express or --ordinary"},
		{"missing-why", []string{"class", "--store", db, "--id", "item-1", "--express"}, "--why"},
		{"missing-id", []string{"class", "--store", db, "--express", "--why", "reason"}, "--id"},
		{"disagreeing-id-item", []string{"class", "--store", db, "--id", "a", "--item", "b", "--express", "--why", "reason"}, "disagree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(itemBin(t), tc.args...)
			out, err := cmd.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%s: got err=%v out=%q, want exit 2 containing %q", tc.name, err, string(out), tc.want)
			}
		})
	}
}
