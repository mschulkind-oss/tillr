package ticketbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	_ "github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	repo := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(repo, "store.db"), true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return repo, st
}

func seedInboundItem(t *testing.T, st *store.Store, bridge, extID string, now time.Time) string {
	t.Helper()
	var itemID string
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words:        []byte("Test item words for ticket bridge.\n"),
			Title:        "Test item",
			Seat:         "build",
			IntakeSource: item.IntakeSourceRequest,
			Workflow:     item.SingleWorkerWorkflow,
			FiledBy:      "test",
			Destination:  item.Destination{To: "last"},
			At:           now,
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		itemID = payload.ItemID
		_, err = tx.Exec(`
			INSERT INTO external_ticket_links (
				link_id, item_id, bridge_name, direction, external_id, reply_to_id, active, created_at, updated_at
			) VALUES (?, ?, ?, 'inbound', ?, 'c-root', 1, ?, ?)`,
			"link-"+itemID, itemID, bridge, extID, now.UnixMilli(), now.UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return itemID
}

func writeBridgeTOML(t *testing.T, repo string, syncInProgress bool) {
	t.Helper()
	val := "false"
	if syncInProgress {
		val = "true"
	}
	toml := `[[tickets.bridge]]
name = "fb"
adapter = ["tillr-bridge-fake"]
mode = "bidirectional"
actor = "project:tillr/agent"
sync_in_progress = ` + val + "\n"
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTicketBridgeEnqueueLifecycle(t *testing.T) {
	t.Parallel()
	repo, st := openTestStore(t)
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	itemID := seedInboundItem(t, st, "fb", "T-101", now)

	// 1. sync_in_progress = false -> EnqueueInProgress is a no-op.
	writeBridgeTOML(t, repo, false)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueInProgress(tx, repo, itemID, now)
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM external_ticket_outbox`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("outbox count with sync_in_progress=false = %d, want 0", count)
	}

	// 2. sync_in_progress = true -> EnqueueInProgress enqueues once (idempotent).
	writeBridgeTOML(t, repo, true)
	for i := 0; i < 2; i++ {
		if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
			return EnqueueInProgress(tx, repo, itemID, now.Add(time.Duration(i)*time.Second))
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 3. EnqueueNeedsInfo strips internal worktree/scratch paths.
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueNeedsInfo(tx, itemID,
			"See /workspace/.tillr/lanes/item-tb-1/worktree/foo.go and $YOLO_DURABLE_DIR/log.txt: which port?",
			"42", now)
	}); err != nil {
		t.Fatal(err)
	}

	// 4. EnqueueResolved propagates landings.trunk_after.
	const landedSHA = "deadbeef1234567890"
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-1', ?, 'run-1', 'v-1', 'landed', 'aaa', 'bbb', 'aaa', ?, 1)`, itemID, landedSHA); err != nil {
			return err
		}
		return EnqueueResolved(tx, itemID, "", now)
	}); err != nil {
		t.Fatal(err)
	}

	// 5. EnqueueWontfix on item.Close.
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, itemID, "duplicate of item-other", "owner", now.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	type row struct {
		Status  string
		Payload string
	}
	var rows []row
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		q, err := r.Query(`SELECT json_extract(payload_json, '$.status'), payload_json FROM external_ticket_outbox ORDER BY outbox_id ASC`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var rw row
			if err := q.Scan(&rw.Status, &rw.Payload); err != nil {
				return err
			}
			rows = append(rows, rw)
		}
		return q.Err()
	}); err != nil {
		t.Fatal(err)
	}

	if len(rows) != 4 {
		t.Fatalf("got %d outbox rows, want 4: %+v", len(rows), rows)
	}
	wantStatuses := []string{"in_progress", "needs_info", "resolved", "wontfix"}
	for i, w := range wantStatuses {
		if rows[i].Status != w {
			t.Fatalf("row %d status = %q, want %q", i, rows[i].Status, w)
		}
	}

	// Verify needs_info stripped internal paths.
	var niPayload map[string]any
	if err := json.Unmarshal([]byte(rows[1].Payload), &niPayload); err != nil {
		t.Fatal(err)
	}
	niComment, _ := niPayload["comment"].(string)
	if strings.Contains(niComment, ".tillr/lanes") || strings.Contains(niComment, "YOLO_DURABLE_DIR") {
		t.Fatalf("needs_info leaked internal path: %q", niComment)
	}
	if !strings.Contains(niComment, "which port?") {
		t.Fatalf("needs_info lost question: %q", niComment)
	}

	// Verify resolved carries commit_sha = landedSHA.
	var resPayload map[string]any
	if err := json.Unmarshal([]byte(rows[2].Payload), &resPayload); err != nil {
		t.Fatal(err)
	}
	if gotSHA, _ := resPayload["commit_sha"].(string); gotSHA != landedSHA {
		t.Fatalf("resolved commit_sha = %q, want %q", gotSHA, landedSHA)
	}
}

func TestTicketBridgeSupervisorInertAndLifecycle(t *testing.T) {
	t.Parallel()
	// Inert when no bridges configured.
	sup, err := Start(context.Background(), Options{Root: t.TempDir()})
	if err != nil || sup != nil {
		t.Fatalf("Start(empty) = (%v, %v), want (nil, nil)", sup, err)
	}

	// Active when bridges configured: spawns and cleanly stops child process.
	dir := t.TempDir()
	fifo := filepath.Join(dir, "started.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	script := filepath.Join(dir, "tillr-bridge")
	body := "#!/bin/sh\necho \"$@\" > " + fifo + "\nsleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	sup, err = Start(context.Background(), Options{
		Root:      dir,
		Store:     filepath.Join(dir, "store.db"),
		BridgeBin: script,
		Bridges:   []settings.TicketBridge{{Name: "fb"}},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sup.Close()

	data, err := os.ReadFile(fifo)
	if err != nil {
		t.Fatalf("read fifo: %v", err)
	}
	if !strings.Contains(string(data), "watch") {
		t.Fatalf("supervised args = %q, want watch", string(data))
	}
}

func TestTicketBridgeSupervisorCloseKillsGroupAfterBridgeExits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")
	script := filepath.Join(dir, "tillr-bridge")
	body := fmt.Sprintf(`#!/bin/sh
trap 'exit 0' TERM
(
  trap '' TERM
  exec sleep 30
) &
echo $! > %q
wait
`, pidFile)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sup, err := Start(context.Background(), Options{
		Root:      dir,
		BridgeBin: script,
		Bridges:   []settings.TicketBridge{{Name: "fb"}},
		KillGrace: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	var rawPID []byte
	deadline := time.Now().Add(5 * time.Minute)
	for len(rawPID) == 0 {
		rawPID, _ = os.ReadFile(pidFile)
		if time.Now().After(deadline) {
			sup.Close()
			t.Fatal("timed out waiting for bridge grandchild")
		}
		runtime.Gosched()
	}
	sup.Close()
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", rawPID, err)
	}
	deadline = time.Now().Add(5 * time.Minute)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			if idx := strings.LastIndex(string(stat), ") "); idx != -1 && len(stat) > idx+2 && stat[idx+2] == 'Z' {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild pid %d survived supervisor close", pid)
		}
		runtime.Gosched()
	}
}

func TestTicketBridgeSupervisorImmediateClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := filepath.Join(dir, "tillr-bridge")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		sup, err := Start(context.Background(), Options{
			Root:      dir,
			Store:     filepath.Join(dir, "store.db"),
			BridgeBin: script,
			Bridges:   []settings.TicketBridge{{Name: "fb"}},
		})
		if err != nil {
			t.Fatalf("Start(%d): %v", i, err)
		}
		sup.Close()
	}
}
