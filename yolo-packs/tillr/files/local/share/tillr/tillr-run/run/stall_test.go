package run_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSimulatedStuckWorkerTriggersToolCallStallWithoutKillingUnrelatedProcess(t *testing.T) {
	t.Parallel()
	s, root := leaseFixture(t)

	// Start an unrelated sibling process that must remain alive when the stuck run is stopped.
	unrelated := exec.Command("sleep", "30")
	if err := unrelated.Start(); err != nil {
		t.Fatalf("start unrelated process: %v", err)
	}
	t.Cleanup(func() {
		if unrelated.Process != nil {
			_ = unrelated.Process.Kill()
			_ = unrelated.Wait()
		}
	})

	// Simulate a stuck worker emitting repeated normalized tool-call events and then hanging.
	script := filepath.Join(t.TempDir(), "stuck-worker.sh")
	body := `#!/bin/sh
i=1
while [ "$i" -le 10 ]; do
  printf '{"type":"tool_call","id":"call-%d","tool":"read","args":{"path":"stuck.go"}}\n' "$i"
  i=$((i + 1))
done
sleep 30
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	env, err := run.Exec(ctx, s, run.Request{
		RunID:      "run-stall-live",
		ItemID:     "item-stall-live",
		LaneID:     "lane-loop",
		Backend:    "fixture",
		Command:    []string{script},
		WorkingDir: ".",
	}, run.ExecOptions{
		LaneRoot:               filepath.Join(root, "lanes"),
		Now:                    time.Now().UTC(),
		PausePoll:              25 * time.Millisecond,
		ToolCallStallThreshold: 4,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}

	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.EndCause != run.EndRepeatingCall || rec.State != run.StateExited {
		t.Fatalf("got end_cause=%q state=%q, want repeating-call exited", rec.EndCause, rec.State)
	}
	if rec.RepeatingCall == nil || rec.RepeatingCall.Tool != "read" || rec.RepeatingCall.Shape != "identical" || rec.RepeatingCall.Streak != 4 {
		t.Fatalf("unexpected repeating_call: %+v", rec.RepeatingCall)
	}

	// Verify run.tool-call-stall structured event was recorded.
	var stallCount int
	var stallShape, stallTool string
	var stallStreak int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, run.ToolCallStallKind, "run-stall-live")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var payload []byte
			if err := rows.Scan(&payload); err != nil {
				return err
			}
			var p struct {
				Tool   string `json:"tool"`
				Shape  string `json:"shape"`
				Streak int    `json:"streak"`
			}
			if err := json.Unmarshal(payload, &p); err != nil {
				return err
			}
			stallCount++
			stallTool, stallShape, stallStreak = p.Tool, p.Shape, p.Streak
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if stallCount != 1 || stallTool != "read" || stallShape != "identical" || stallStreak != 4 {
		t.Fatalf("stall event count=%d tool=%q shape=%q streak=%d", stallCount, stallTool, stallShape, stallStreak)
	}

	// Verify the unrelated process is still alive (signal 0 succeeds).
	if err := unrelated.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("unrelated process should still be alive, signal(0) err: %v", err)
	}
}
