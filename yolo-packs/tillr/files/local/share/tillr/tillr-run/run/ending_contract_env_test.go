package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestExecEndingContractEnvironment pins the launch half of the typed ending: the
// node's contract travels on the run.request and reaches the adapter's child as
// TILLR_NODE_ENDING_CONTRACT, and a request without one does not inherit a stale value.
func TestExecEndingContractEnvironment(t *testing.T) {
	const contract = `{"kind":"verdict","required_tools":["verdict","obstacle"],"max_nudges":2}`
	for _, tc := range []struct {
		name     string
		wireTail string
		want     string
	}{
		{"declared", `,"ending_contract":` + mustQuote(t, contract), contract},
		{"undeclared", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := scratch(t)
			s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			t.Setenv("YOLO_DURABLE_DIR", filepath.Join(dir, "caller-scratch"))
			t.Setenv("TILLR_NODE_ENDING_CONTRACT", `{"kind":"stale"}`)
			var req run.Request
			wire := `{"run_id":"run-ending","item_id":"item-ending","lane_id":"lane-ending","backend":"pi","working_dir":"worktree","node_id":"judge"` + tc.wireTail + `}`
			if err := json.Unmarshal([]byte(wire), &req); err != nil {
				t.Fatal(err)
			}
			req.Command = []string{"/bin/sh", "-c", "env"}
			laneRoot := filepath.Join(dir, "lanes")
			if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(laneRoot, req.LaneID, req.RunID+".log"))
			if err != nil {
				t.Fatal(err)
			}
			got, present := "", false
			for _, line := range strings.Split(string(body), "\n") {
				if value, ok := strings.CutPrefix(line, "TILLR_NODE_ENDING_CONTRACT="); ok {
					got, present = value, true
				}
			}
			if tc.want == "" {
				if present {
					t.Errorf("TILLR_NODE_ENDING_CONTRACT = %q, want unset", got)
				}
				return
			}
			if !present || got != tc.want {
				t.Errorf("TILLR_NODE_ENDING_CONTRACT = %q (present %v), want %q", got, present, tc.want)
			}
		})
	}
}

func TestExecEndingContractRefusesMalformedJSON(t *testing.T) {
	ctx := context.Background()
	dir := scratch(t)
	s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := run.Request{RunID: "run-bad-ending", ItemID: "item-bad-ending", LaneID: "lane-bad-ending", Backend: "pi",
		WorkingDir: "worktree", NodeID: "judge", EndingContract: "{not json", Command: []string{"/bin/sh", "-c", "env"}}
	if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()}); err == nil {
		t.Fatal("Exec accepted an ending contract that is not JSON")
	}
}

func mustQuote(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
