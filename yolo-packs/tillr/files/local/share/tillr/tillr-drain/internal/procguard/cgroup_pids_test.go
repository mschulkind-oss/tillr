package procguard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type recordedCgroupPidsEvent struct {
	Kind       string
	ObjectType string
	ObjectID   string
	AtMS       int64
	Fact       CgroupPidsFact
	Raw        map[string]any
}

func readCgroupPidsEvents(t *testing.T, storePath string) []recordedCgroupPidsEvent {
	t.Helper()
	r, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadByKind(context.Background(), CgroupPidsKind)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]recordedCgroupPidsEvent, 0, len(samples))
	for _, sample := range samples {
		ev := recordedCgroupPidsEvent{Kind: sample.Kind, ObjectType: sample.ObjectType, ObjectID: sample.ObjectID, AtMS: sample.TS}
		if err := json.Unmarshal(sample.Payload, &ev.Fact); err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(strings.NewReader(string(sample.Payload)))
		dec.UseNumber()
		if err := dec.Decode(&ev.Raw); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func writeFakeCgroupV2(t *testing.T, procRoot, cgroupRoot string, selfPID int, rel string, files map[string]string) string {
	t.Helper()
	procDir := filepath.Join(procRoot, strconv.Itoa(selfPID))
	if err := os.MkdirAll(procDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "cgroup"), []byte("0::"+rel+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cgDir := filepath.Join(cgroupRoot, filepath.Clean("/"+rel))
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(cgDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return cgDir
}

func TestCgroupPidsRegistrationAndParsing(t *testing.T) {
	t.Parallel()
	if !slices.ContainsFunc(event.Kinds(), func(k event.Kind) bool {
		return k.Name == CgroupPidsKind && k.Owner == drainmodel.Utility
	}) {
		t.Fatalf("%s is not registered under owner %q", CgroupPidsKind, drainmodel.Utility)
	}

	t.Run("finite_limit_and_subpath", func(t *testing.T) {
		procRoot := filepath.Join(t.TempDir(), "proc")
		cgroupRoot := filepath.Join(t.TempDir(), "cgroup")
		cgDir := writeFakeCgroupV2(t, procRoot, cgroupRoot, 4242, "/lanes/lane-1", map[string]string{
			"pids.current": "4698\n",
			"pids.max":     "32768\n",
			"pids.peak":    "5100\n",
			"pids.events":  "max 3\n",
		})
		sample, ok := readCgroupPidsSample(procRoot, 4242, cgroupRoot)
		if !ok {
			t.Fatal("expected sample to parse")
		}
		if sample.CgroupPath != cgDir || !sample.Limited ||
			sample.PidsCurrent != 4698 || sample.PidsMax != 32768 ||
			sample.PidsPeak != 5100 || sample.UtilizationPct != 14 ||
			sample.UtilizationBps != 1433 || sample.ForkFailuresMax != 3 {
			t.Fatalf("unexpected sample: %+v", sample)
		}
	})

	t.Run("unlimited_max_and_missing_pids_peak", func(t *testing.T) {
		procRoot := filepath.Join(t.TempDir(), "proc")
		cgroupRoot := filepath.Join(t.TempDir(), "cgroup")
		cgDir := writeFakeCgroupV2(t, procRoot, cgroupRoot, 1001, "/", map[string]string{
			"pids.current": "1842\n",
			"pids.max":     "max\n",
			"pids.events":  "max 0\n",
		})
		sample, ok := readCgroupPidsSample(procRoot, 1001, cgroupRoot)
		if !ok {
			t.Fatal("expected max sample to parse")
		}
		if sample.CgroupPath != cgDir || sample.Limited ||
			sample.PidsCurrent != 1842 || sample.PidsMax != 0 ||
			sample.PidsPeak != 0 || sample.UtilizationPct != 0 ||
			sample.UtilizationBps != 0 || sample.ForkFailuresMax != 0 {
			t.Fatalf("unexpected max sample: %+v", sample)
		}
	})

	t.Run("missing_pids_current_skips_cleanly", func(t *testing.T) {
		procRoot := filepath.Join(t.TempDir(), "proc")
		cgroupRoot := filepath.Join(t.TempDir(), "cgroup")
		writeFakeCgroupV2(t, procRoot, cgroupRoot, 1001, "/", map[string]string{
			"pids.max": "32768\n",
		})
		if _, ok := readCgroupPidsSample(procRoot, 1001, cgroupRoot); ok {
			t.Fatal("expected missing pids.current to skip cleanly")
		}
	})
}

func TestCgroupPidsCadenceAndDeltaRecording(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	procRoot := filepath.Join(t.TempDir(), "proc")
	cgroupRoot := filepath.Join(t.TempDir(), "cgroup")
	cgDir := writeFakeCgroupV2(t, procRoot, cgroupRoot, 1001, "/", map[string]string{
		"pids.current": "4698\n",
		"pids.max":     "32768\n",
		"pids.events":  "max 7\n",
	})

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var last *ProcessCPUSnapshot
	PrimeProcessCPU(&mu, &last, procRoot, 1001, now)

	params := CPUTrackerParams{
		Mu:          &mu,
		Last:        &last,
		ProcRoot:    procRoot,
		CgroupRoot:  cgroupRoot,
		SelfPID:     1001,
		Now:         func() time.Time { return now },
		StorePath:   storePath,
		SessionInfo: func() (string, bool) { return "sess-cg-1", true },
	}

	// Initial sample emits immediately with fork_failures_max_delta = 0 even though pids.events max = 7.
	RecordProcessCPUIfDue(ctx, params)
	events := readCgroupPidsEvents(t, storePath)
	if len(events) != 1 {
		t.Fatalf("want 1 initial event, got %d", len(events))
	}
	ev0 := events[0]
	if ev0.ObjectType != "cgroup" || ev0.ObjectID != cgDir {
		t.Fatalf("unexpected object metadata: type=%q id=%q want=%q", ev0.ObjectType, ev0.ObjectID, cgDir)
	}
	if ev0.Fact.SessionID != "sess-cg-1" || !ev0.Fact.Limited ||
		ev0.Fact.PidsCurrent != 4698 || ev0.Fact.PidsMax != 32768 ||
		ev0.Fact.PidsPeak != 0 || ev0.Fact.UtilizationPct != 14 ||
		ev0.Fact.UtilizationBps != 1433 || ev0.Fact.ForkFailuresMax != 7 ||
		ev0.Fact.ForkFailuresMaxDelta != 0 {
		t.Fatalf("unexpected initial fact: %+v", ev0.Fact)
	}
	for _, field := range []string{"pids_current", "pids_max", "pids_peak", "utilization_pct", "utilization_bps", "fork_failures_max", "fork_failures_max_delta"} {
		num, ok := ev0.Raw[field].(json.Number)
		if !ok {
			t.Fatalf("field %q is not a json.Number: %T", field, ev0.Raw[field])
		}
		if _, err := num.Int64(); err != nil {
			t.Fatalf("field %q is not an int64 JSON integer (%q): %v", field, num.String(), err)
		}
	}

	// 30s later: must not emit yet.
	now = now.Add(30 * time.Second)
	RecordProcessCPUIfDue(ctx, params)
	if got := len(readCgroupPidsEvents(t, storePath)); got != 1 {
		t.Fatalf("want still 1 event at +30s, got %d", got)
	}

	// +30s (total +1m): spike in utilization and fork_failures_max.
	now = now.Add(30 * time.Second)
	writeFakeCgroupV2(t, procRoot, cgroupRoot, 1001, "/", map[string]string{
		"pids.current": "16384\n",
		"pids.max":     "32768\n",
		"pids.peak":    "17000\n",
		"pids.events":  "max 11\n",
	})
	RecordProcessCPUIfDue(ctx, params)
	events = readCgroupPidsEvents(t, storePath)
	if len(events) != 2 {
		t.Fatalf("want 2 events at +1m, got %d", len(events))
	}
	ev1 := events[1]
	if ev1.Fact.UtilizationPct != 50 || ev1.Fact.UtilizationBps != 5000 ||
		ev1.Fact.PidsPeak != 17000 || ev1.Fact.ForkFailuresMax != 11 ||
		ev1.Fact.ForkFailuresMaxDelta != 4 {
		t.Fatalf("unexpected 1m spike fact: %+v", ev1.Fact)
	}
	state, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	var stateCount int
	if err := state.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, CgroupPidsKind).Scan(&stateCount)
	}); err != nil {
		t.Fatal(err)
	}
	if stateCount != 0 {
		t.Fatalf("state.db contains %d cgroup telemetry events, want 0", stateCount)
	}
}
