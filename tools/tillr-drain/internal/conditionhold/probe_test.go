package conditionhold_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConditionProbeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "board.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	modeFile := filepath.Join(tmp, "probe-mode")
	callsFile := filepath.Join(tmp, "probe-calls")
	scriptPath := filepath.Join(tmp, "check-models.sh")
	script := `#!/bin/sh
echo "called" >> "` + callsFile + `"
mode=$(cat "` + modeFile + `" 2>/dev/null || echo 1)
case "$mode" in
  0)
    echo "found /opt/models/qwen-7b.gguf"
    exit 0
    ;;
  1)
    echo "weights absent" >&2
    exit 1
    ;;
  2)
    echo "corrupt manifest" >&2
    exit 2
    ;;
  sleep)
    sleep 2
    exit 0
    ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	callCount := func() int {
		b, err := os.ReadFile(callsFile)
		if err != nil {
			return 0
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) == 1 && lines[0] == "" {
			return 0
		}
		return len(lines)
	}

	configs := map[string]settings.Condition{
		"models present": {
			Key:      "models present",
			Label:    "models present",
			Probe:    []string{scriptPath},
			Interval: 60 * time.Second,
			Timeout:  500 * time.Millisecond,
		},
	}

	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// 1. Zero probes when waiters == 0 (both automatic and manual).
	if err := os.WriteFile(modeFile, []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err := conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at,
		RespectInterval: true,
	})
	if err != nil {
		t.Fatalf("ProbeConditions(waiters=0): %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("results(waiters=0) = %+v, want empty", results)
	}
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:      tmp,
		Condition: "models present",
		Configs:   configs,
		Now:       at,
	})
	if err != nil {
		t.Fatalf("ProbeConditions(manual, waiters=0): %v", err)
	}
	if len(results) != 1 || results[0].Status != "skipped" {
		t.Fatalf("manual waiters=0 results = %+v, want skipped", results)
	}
	if got := callCount(); got != 0 {
		t.Fatalf("probe invoked %d times when waiters == 0, want 0", got)
	}

	// Add two waiting items on "models present".
	addWaiters := func(ids []string, stamp time.Time) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, id := range ids {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`, id, id, stamp.Unix()); err != nil {
					return err
				}
				if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{
					ItemID:    id,
					Condition: "models present",
					Source:    item.ConditionSourceRequest,
					By:        "owner",
					At:        stamp,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	addWaiters([]string{"item-a", "item-b"}, at)

	// 2. Exit 1 retains the hold, records last_probe_status = "absent", and respects interval.
	if err := os.WriteFile(modeFile, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at,
		RespectInterval: true,
	})
	if err != nil {
		t.Fatalf("ProbeConditions(exit 1): %v", err)
	}
	if len(results) != 1 || results[0].Status != "absent" || results[0].Waiters != 2 {
		t.Fatalf("exit 1 results = %+v", results)
	}
	if got := callCount(); got != 1 {
		t.Fatalf("callCount = %d, want 1", got)
	}

	// Within interval (30s < 60s), RespectInterval skips the probe.
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at.Add(30 * time.Second),
		RespectInterval: true,
	})
	if err != nil || len(results) != 0 || callCount() != 1 {
		t.Fatalf("within interval: results=%+v err=%v calls=%d", results, err, callCount())
	}

	// Verify hold reason and group metadata while absent.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		waits, err := conditionhold.Load(r)
		if err != nil {
			return err
		}
		if len(waits["item-a"]) != 1 || len(waits["item-b"]) != 1 {
			t.Fatalf("expected both items held, got %+v", waits)
		}
		meta, err := conditionhold.LoadMeta(r)
		if err != nil {
			return err
		}
		if meta["models present"].LastProbeStatus != "absent" {
			t.Fatalf("last_probe_status = %q, want absent", meta["models present"].LastProbeStatus)
		}
		if got := conditionhold.HoldReason(waits["item-a"], configs, meta); got != "condition-wait-probed" {
			t.Fatalf("HoldReason = %q, want condition-wait-probed", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Exit 0 after interval atomically releases both items via probe.
	if err := os.WriteFile(modeFile, []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at.Add(61 * time.Second),
		RespectInterval: true,
	})
	if err != nil {
		t.Fatalf("ProbeConditions(exit 0): %v", err)
	}
	if len(results) != 1 || results[0].Status != "ok" || results[0].Released != 2 {
		t.Fatalf("exit 0 results = %+v", results)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		waits, err := conditionhold.Load(r)
		if err != nil {
			return err
		}
		if len(waits) != 0 {
			t.Fatalf("expected all waiters released, got %+v", waits)
		}
		meta, err := conditionhold.LoadMeta(r)
		if err != nil {
			return err
		}
		if meta["models present"].LastProbeStatus != "ok" {
			t.Fatalf("last_probe_status = %q, want ok", meta["models present"].LastProbeStatus)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Exit 2 transitions to condition-probe-failed: <key>, appends drain.condition-probe-failed, and pauses polling.
	addWaiters([]string{"item-c"}, at.Add(2*time.Minute))
	if err := os.WriteFile(modeFile, []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at.Add(2 * time.Minute),
		RespectInterval: true,
	})
	if err != nil {
		t.Fatalf("ProbeConditions(exit 2): %v", err)
	}
	if len(results) != 1 || results[0].Status != "error" || results[0].ExitCode != 2 {
		t.Fatalf("exit 2 results = %+v", results)
	}
	callsAfterExit2 := callCount()

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		waits, err := conditionhold.Load(r)
		if err != nil {
			return err
		}
		meta, err := conditionhold.LoadMeta(r)
		if err != nil {
			return err
		}
		if got := conditionhold.HoldReason(waits["item-c"], configs, meta); got != "condition-probe-failed" {
			t.Fatalf("HoldReason = %q, want condition-probe-failed", got)
		}
		groups := conditionhold.BuildGroupsWithMeta([]conditionhold.RowInput{{
			ItemID: "item-c",
			Place:  1,
			Waits:  waits["item-c"],
		}}, storePath, configs, meta)
		if len(groups) != 1 || groups[0].HoldReason != "condition-probe-failed: models present" || groups[0].Mover != "triage" || !groups[0].ProbeConfigured || groups[0].LastProbeStatus != "error" {
			t.Fatalf("unexpected groups = %+v", groups)
		}
		var evtCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, conditionhold.ConditionProbeFailedKind).Scan(&evtCount); err != nil {
			return err
		}
		if evtCount != 1 {
			t.Fatalf("drain.condition-probe-failed count = %d, want 1", evtCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Polling remains paused even past interval when RespectInterval is true.
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at.Add(10 * time.Minute),
		RespectInterval: true,
	})
	if err != nil || len(results) != 0 || callCount() != callsAfterExit2 {
		t.Fatalf("expected paused polling after error: results=%+v err=%v calls=%d want=%d", results, err, callCount(), callsAfterExit2)
	}

	// Reloading settings unpauses, and a timeout also transitions to error + pauses polling.
	if err := conditionhold.ResetPausedProbes(ctx, s, configs); err != nil {
		t.Fatalf("ResetPausedProbes: %v", err)
	}
	if err := os.WriteFile(modeFile, []byte("sleep"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at.Add(11 * time.Minute),
		RespectInterval: true,
	})
	if err != nil {
		t.Fatalf("ProbeConditions(timeout): %v", err)
	}
	if len(results) != 1 || results[0].Status != "error" || !strings.Contains(results[0].Detail, "timed out") {
		t.Fatalf("timeout results = %+v", results)
	}
	callsAfterTimeout := callCount()
	results, err = conditionhold.ProbeConditions(ctx, s, conditionhold.ProbeOptions{
		Root:            tmp,
		Configs:         configs,
		Now:             at.Add(20 * time.Minute),
		RespectInterval: true,
	})
	if err != nil || len(results) != 0 || callCount() != callsAfterTimeout {
		t.Fatalf("expected paused polling after timeout: results=%+v err=%v calls=%d want=%d", results, err, callCount(), callsAfterTimeout)
	}
}
