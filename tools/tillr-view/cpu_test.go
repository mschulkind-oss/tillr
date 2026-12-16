package main

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

func seedCPUStore(t *testing.T, h *serveHarness) {
	t.Helper()
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC).UnixMilli()
	t1 := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC).UnixMilli()
	t2 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).UnixMilli()

	// Out-of-range event before t1.
	perfExec(t, h, `INSERT INTO events(kind, ts, object_type, object_id, payload) VALUES
		('drain.fast-gate-timing', ?, 'run', 'run-old', '{"run_id":"run-old","total_cpu_ms":9000}'),
		('drain.lane-cpu', ?, 'lane', 'lane-1', '{"lane_id":"lane-1","category":"agent","step":"run","cpu_time_ms":8000,"cpu_source":"process rusage"}')`,
		t0, t0)

	// In-range events [t1, t2+1).
	perfExec(t, h, `INSERT INTO events(kind, ts, object_type, object_id, payload) VALUES
		('drain.fast-gate-timing', ?, 'run', 'run-1', '{"run_id":"run-1","total_cpu_ms":1500}'),
		('drain.heavy-progress', ?, 'trunk', 'main', '{"tip_sha":"abc","phase":"ended","outcome":"passed","total_cpu_ms":500}'),
		('drain.lane-cpu', ?, 'lane', 'lane-1', '{"lane_id":"lane-1","category":"agent","step":"run","cpu_time_ms":400,"cpu_source":"process rusage"}'),
		('drain.lane-cpu', ?, 'lane', 'lane-1', '{"lane_id":"lane-1","category":"pre-gate","step":"gate","cpu_time_ms":1500,"cpu_source":"process rusage"}'),
		('drain.lane-cpu', ?, 'lane', 'trunk', '{"lane_id":"trunk","category":"post-gate","step":"heavy","cpu_time_ms":500,"cpu_source":"process rusage"}'),
		('drain.lane-cpu', ?, 'lane', 'trunk', '{"lane_id":"trunk","category":"staging/git","step":"land","cpu_time_ms":100,"cpu_source":"process rusage"}')`,
		t1, t2, t1, t1, t2, t2)
}

func TestPerformanceCPURangeAndAggregation(t *testing.T) {
	h := newServeHarness(t)
	seedCPUStore(t, h)

	t1 := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC).UnixMilli()
	t3 := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC).UnixMilli()
	data := performanceData(t, h, "/api/v1/perf/cpu?from_ms="+strconv.FormatInt(t1, 10)+"&to_ms="+strconv.FormatInt(t3, 10))

	gate := data["gate"].(map[string]any)
	if gate["pre_gate_cpu_ms"] != float64(1500) || gate["post_gate_cpu_ms"] != float64(500) || gate["total_gate_cpu_ms"] != float64(2000) {
		t.Fatalf("gate = %+v", gate)
	}
	if gate["pre_to_post_ratio"] != float64(3) {
		t.Fatalf("pre_to_post_ratio = %v, want 3", gate["pre_to_post_ratio"])
	}
	if gate["pre_gate_share_pct"] != float64(75) || gate["post_gate_share_pct"] != float64(25) {
		t.Fatalf("shares = %+v", gate)
	}

	lanes := data["lanes"].([]any)
	if len(lanes) != 2 {
		t.Fatalf("lanes = %+v, want 2", lanes)
	}
	lane1 := lanes[0].(map[string]any)
	if lane1["lane_id"] != "lane-1" || lane1["agent_ms"] != float64(400) || lane1["pre_gate_ms"] != float64(1500) || lane1["total_ms"] != float64(1900) {
		t.Fatalf("lane-1 = %+v", lane1)
	}
	total := data["lanes_total"].(map[string]any)
	if total["total_ms"] != float64(2500) {
		t.Fatalf("lanes_total = %+v", total)
	}
}

func TestPerformanceCPUReadsLaneSamplesFromTelemetryDB(t *testing.T) {
	h := newServeHarness(t)
	seedCPUStore(t, h)
	at := time.Date(2026, 12, 3, 12, 30, 0, 0, time.UTC)
	db, err := telemetry.Open(context.Background(), filepath.Join(filepath.Dir(h.store), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Append(context.Background(), db, []telemetry.Sample{
		{Kind: "drain.lane-cpu", TSMillis: at.UnixMilli(), Value: 700, Payload: `{"lane_id":"lane-live","category":"agent","cpu_time_ms":700}`},
		{Kind: "drain.fast-gate-timing", TSMillis: at.UnixMilli(), Value: 900, Payload: `{"run_id":"run-live","total_cpu_ms":900}`},
	}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	data := performanceData(t, h, "/api/v1/perf/cpu?from_ms="+strconv.FormatInt(at.Add(-time.Hour).UnixMilli(), 10)+"&to_ms="+strconv.FormatInt(at.Add(time.Hour).UnixMilli(), 10))
	lanes := data["lanes"].([]any)
	if len(lanes) != 1 || lanes[0].(map[string]any)["lane_id"] != "lane-live" || lanes[0].(map[string]any)["agent_ms"] != float64(700) {
		t.Fatalf("telemetry lanes = %+v", lanes)
	}
	gate := data["gate"].(map[string]any)
	if gate["pre_gate_cpu_ms"] != float64(900) {
		t.Fatalf("telemetry gate = %+v, want pre-gate CPU from telemetry.db", gate)
	}
}

func TestStatusCPUOutput(t *testing.T) {
	h := newServeHarness(t)
	seedCPUStore(t, h)

	s, err := store.Open(context.Background(), h.store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var domain *storeDomain
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		var rErr error
		domain, rErr = readStoreDomainIn(r, "")
		return rErr
	})
	if err != nil {
		t.Fatal(err)
	}
	v := view{domain: domain}
	payload, code := assemble(v, nil, nil)
	if code != 0 {
		t.Fatalf("assemble code = %d, want 0", code)
	}
	if payload.CPU == nil {
		t.Fatal("expected statusPayload.CPU to be populated")
	}
	if payload.CPU.Gate.PreGateCPUMS != 10500 || payload.CPU.Gate.PostGateCPUMS != 500 {
		t.Fatalf("statusPayload.CPU.Gate = %+v", payload.CPU.Gate)
	}
	text := statusText(payload)
	for _, want := range []string{
		"cpu: pre-gate 10500ms (2 runs, 95.5%) vs post-gate 500ms (1 runs, 4.5%) total=11000ms ratio=21.00x",
		"lane_cpu\tagent_ms\tbuild_ms\tpre_gate_ms\tpost_gate_ms\tstaging_git_ms\ttotal_ms",
		"lane-1\t8400\t0\t1500\t0\t0\t9900",
		"trunk\t0\t0\t0\t500\t100\t600",
		"total\t8400\t0\t1500\t500\t100\t10500",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("statusText missing %q:\n%s", want, text)
		}
	}
}
