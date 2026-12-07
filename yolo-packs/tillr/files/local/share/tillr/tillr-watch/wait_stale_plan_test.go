package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchWaitBoundsCPUOnStalePlanUnderActiveStoreWrites(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	s, rules := fixture(t, false)
	ctx := t.Context()

	// Add enough rules and matching events that ApplyPlan's read-snapshot
	// evaluation takes longer than the concurrent writer interval, triggering
	// ErrStalePlan collisions whenever an episode change is planned.
	for i := 0; i < 10; i++ {
		ruleBody := fmt.Sprintf(`[[rule]]
id = "bench-rule-%02d"
scope = "core"
severity = "warning"
[rule.reads]
events = ["drain.refusal"]
[rule.when]
group_by = "item_id"
pattern = "count_in_window"
threshold = 999999
window = "1h"
[rule.guidance]
summary = "bench rule %02d {{subject}}"
check = ["read"]
do = ["inspect"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`, i, i)
		if err := os.WriteFile(filepath.Join(rules, "nested", fmt.Sprintf("bench-%02d.toml", i)), []byte(ruleBody), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var initOut, initErr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &initOut, &initErr); code != 0 || initErr.Len() != 0 {
		t.Fatalf("init eval: code=%d out=%q err=%q", code, &initOut, &initErr)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		now := time.Now().UTC()
		for i := 0; i < 1000; i++ {
			id := fmt.Sprintf("item-%d", i)
			if _, err := tx.Append(event.Event{
				Kind:       "drain.refusal",
				ObjectType: "item",
				ObjectID:   &id,
				At:         now,
				Payload:    []byte(fmt.Sprintf(`{"item_id":%q}`, id)),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	storePath := s.Path()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	t.Cleanup(func() { s.Close() })
	startExternalRelay(t, s.Path())

	child := startCLIChild(t, "wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--owner", "whale", "--follow", "--unsettled-remind-after", "4h")
	eventually(t, func() bool {
		var attached bool
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE owner_handle='whale' AND waiting_since IS NOT NULL)`).Scan(&attached)
		}); err != nil {
			t.Fatal(err)
		}
		return attached
	})

	// Drive active store writes for a firing subject ("hot-item") so every
	// EvaluateRules pass plans an episode change (len(changes) > 0) and
	// ApplyPlan's WriteTx collides with concurrent commits via ErrStalePlan.
	writerCtx, stopWriter := context.WithCancel(ctx)
	writerDone := make(chan struct{})
	hotID := "hot-item"
	go func() {
		defer close(writerDone)
		ticker := time.NewTicker(500 * time.Microsecond)
		defer ticker.Stop()
		for {
			_ = s.WriteTx(writerCtx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{
					Kind:       "drain.refusal",
					ObjectType: "item",
					ObjectID:   &hotID,
					At:         time.Now().UTC(),
					Payload:    []byte(`{"item_id":"hot-item"}`),
				})
				return err
			})
			select {
			case <-writerCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() {
		stopWriter()
		<-writerDone
	})

	// Wait deterministically for the writer to append firing events for hot-item
	// so wait wakes into EvaluateRules and collides via ErrStalePlan.
	eventually(t, func() bool {
		var count int
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.refusal' AND object_id='hot-item'`).Scan(&count)
		}); err != nil {
			t.Fatal(err)
		}
		return count >= 10
	})

	startTicks := readProcCPUTicks(t, child.cmd.Process.Pid)
	startWall := time.Now()
	windowTimer := time.NewTimer(1500 * time.Millisecond)
	defer windowTimer.Stop()
	select {
	case err := <-child.done:
		t.Fatalf("wait exited early: err=%v out=%q stderr=%q", err, &child.out, &child.stderr)
	case <-windowTimer.C:
	}
	wall := time.Since(startWall)
	endTicks := readProcCPUTicks(t, child.cmd.Process.Pid)

	const clkTck = 100.0
	cpuSeconds := float64(endTicks-startTicks) / clkTck
	coreFraction := cpuSeconds / wall.Seconds()
	t.Logf("stale-plan wait CPU: %.2f%% of one core (%.3fs CPU over %.2fs)",
		coreFraction*100, cpuSeconds, wall.Seconds())
	if coreFraction >= 0.30 {
		t.Fatalf("wait used %.2f%% of one core (%.3fs CPU over %.2fs), want < 30%%",
			coreFraction*100, cpuSeconds, wall.Seconds())
	}
}
