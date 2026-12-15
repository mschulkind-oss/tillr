package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestContextMetricsExecReadsResolvedBriefLocation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		workingDir      string
		explicitBrief   bool
		writeLaneMetric bool
		writeNodeMetric bool
		marker          bool
		want            [6]int
	}{
		{name: "lane-root-json", workingDir: ".", writeLaneMetric: true, want: [6]int{11, 2, 12, 3, 4, 5}},
		{name: "lane-root-missing-negative", workingDir: "."},
		{name: "node-json", workingDir: "nodes/node-json/worktree", writeLaneMetric: true, writeNodeMetric: true, want: [6]int{11, 2, 12, 3, 4, 5}},
		{name: "node-missing-does-not-read-lane-negative", workingDir: "nodes/node-negative/worktree", writeLaneMetric: true},
		{name: "explicit-brief-marker", workingDir: "nodes/explicit-marker/worktree", explicitBrief: true, writeNodeMetric: true, marker: true, want: [6]int{21, 6, 22, 7, 8, 9}},
		{name: "explicit-brief-missing-negative", workingDir: "nodes/explicit-negative/worktree", explicitBrief: true, writeNodeMetric: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, root := leaseFixture(t)
			laneID := "lane-" + tc.name
			runID := "run-" + tc.name
			laneDir := filepath.Join(root, "lanes", laneID)
			workDir := filepath.Join(laneDir, tc.workingDir)
			artifactDir := laneDir
			if tc.workingDir != "." {
				artifactDir = filepath.Dir(workDir)
			}
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeMetrics := func(dir string, values [6]int) {
				t.Helper()
				body := map[string]int{
					"context_bytes_injected": values[0], "context_delta_commits": values[1],
					"context_delta_bytes": values[2], "context_cache_hits": values[3],
					"context_cache_misses": values[4], "context_cache_skips": values[5],
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "context-metrics.json"), raw, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.writeLaneMetric {
				writeMetrics(laneDir, [6]int{99, 99, 99, 99, 99, 99})
				if tc.name == "lane-root-json" {
					writeMetrics(laneDir, tc.want)
				}
			}
			if tc.writeNodeMetric {
				values := tc.want
				if tc.explicitBrief {
					values = [6]int{99, 99, 99, 99, 99, 99}
				}
				writeMetrics(artifactDir, values)
			}

			command := []string{"/bin/true"}
			if tc.explicitBrief {
				briefPath := filepath.Join(root, "explicit", tc.name+".md")
				if err := os.MkdirAll(filepath.Dir(briefPath), 0o755); err != nil {
					t.Fatal(err)
				}
				brief := "plain brief\n"
				if tc.marker {
					brief += "<!-- tillr-context-metrics bytes=21 delta-commits=6 delta-bytes=22 cache-hits=7 cache-misses=8 cache-skips=9 -->\n"
				}
				if err := os.WriteFile(briefPath, []byte(brief), 0o644); err != nil {
					t.Fatal(err)
				}
				command = []string{"/bin/sh", "-c", "exit 0", "worker", "--brief", briefPath}
			}

			env, err := run.Exec(context.Background(), s, run.Request{
				RunID: runID, LaneID: laneID, Backend: "fixture", WorkingDir: tc.workingDir, Command: command,
			}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			var got run.Record
			if err := json.Unmarshal(env.Payload, &got); err != nil {
				t.Fatal(err)
			}
			actual := [6]int{got.ContextBytesInjected, got.ContextDeltaCommits, got.ContextDeltaBytes, got.ContextCacheHits, got.ContextCacheMisses, got.ContextCacheSkips}
			if actual != tc.want {
				t.Fatalf("context metrics = %v, want %v", actual, tc.want)
			}
		})
	}
}
