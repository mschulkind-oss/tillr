package telemetry

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

func TestParseProcStatCPU(t *testing.T) {
	raw := []byte(
		"cpu  1000 50 300 4000 100 10 20 5 12 3\n" +
			"cpu0 500 25 150 2000 50 5 10 2 6 1\n" +
			"intr 12345\n",
	)
	got, err := ParseProcStatCPU(raw)
	if err != nil {
		t.Fatalf("ParseProcStatCPU: %v", err)
	}
	want := ProcStatCPU{
		User:      1000,
		Nice:      50,
		System:    300,
		Idle:      4000,
		Iowait:    100,
		IRQ:       10,
		SoftIRQ:   20,
		Steal:     5,
		Guest:     12,
		GuestNice: 3,
	}
	if got != want {
		t.Fatalf("ParseProcStatCPU = %+v, want %+v", got, want)
	}
	// User already includes Guest, Nice already includes GuestNice.
	wantTotal := uint64(1000 + 50 + 300 + 4000 + 100 + 10 + 20 + 5)
	if got.Total() != wantTotal {
		t.Fatalf("Total() = %d, want %d", got.Total(), wantTotal)
	}
}

func TestParseProcStatCPUShortAndErrors(t *testing.T) {
	// 4-field legacy format (no iowait..guest_nice).
	got, err := ParseProcStatCPU([]byte("cpu  10 20 30 40\n"))
	if err != nil {
		t.Fatalf("4-field ParseProcStatCPU: %v", err)
	}
	if got.User != 10 || got.Nice != 20 || got.System != 30 || got.Idle != 40 || got.Iowait != 0 {
		t.Fatalf("unexpected 4-field parse: %+v", got)
	}

	// Missing aggregate cpu line (only cpu0 present).
	if _, err := ParseProcStatCPU([]byte("cpu0 10 20 30 40\n")); err == nil {
		t.Fatal("expected error when aggregate cpu line is missing")
	}

	// Malformed numeric field.
	if _, err := ParseProcStatCPU([]byte("cpu  10 nope 30 40\n")); err == nil {
		t.Fatal("expected error on non-numeric field")
	}

	// Too few fields.
	if _, err := ParseProcStatCPU([]byte("cpu  10 20 30\n")); err == nil {
		t.Fatal("expected error on too few fields")
	}
}

func TestComputeSystemCPUDelta(t *testing.T) {
	cases := []struct {
		name     string
		prev     ProcStatCPU
		cur      ProcStatCPU
		wantBusy float64
		wantIdle float64
		wantOK   bool
	}{
		{
			name: "mixed busy and idle with iowait",
			prev: ProcStatCPU{User: 100, Nice: 0, System: 50, Idle: 200, Iowait: 50},
			// dUser=200, dSystem=50, dIdle=100, dIowait=50 => dTotal=400, dIdle+dIowait=150 => busy=62.5%, idle_gap=37.5%
			cur:      ProcStatCPU{User: 300, Nice: 0, System: 100, Idle: 300, Iowait: 100},
			wantBusy: 62.5,
			wantIdle: 37.5,
			wantOK:   true,
		},
		{
			name:     "fully busy",
			prev:     ProcStatCPU{User: 100, System: 100, Idle: 100, Iowait: 0},
			cur:      ProcStatCPU{User: 300, System: 200, Idle: 100, Iowait: 0},
			wantBusy: 100,
			wantIdle: 0,
			wantOK:   true,
		},
		{
			name:     "fully idle",
			prev:     ProcStatCPU{User: 100, System: 100, Idle: 100, Iowait: 10},
			cur:      ProcStatCPU{User: 100, System: 100, Idle: 300, Iowait: 60},
			wantBusy: 0,
			wantIdle: 100,
			wantOK:   true,
		},
		{
			name:     "repeating fraction rounds cleanly and sums to 100",
			prev:     ProcStatCPU{User: 0, Idle: 0},
			cur:      ProcStatCPU{User: 100, Idle: 200},
			wantBusy: 33.33,
			wantIdle: 66.67,
			wantOK:   true,
		},
		{
			name:   "zero total delta rejected",
			prev:   ProcStatCPU{User: 100, Idle: 200},
			cur:    ProcStatCPU{User: 100, Idle: 200},
			wantOK: false,
		},
		{
			name:   "counter regression rejected",
			prev:   ProcStatCPU{User: 200, Idle: 300},
			cur:    ProcStatCPU{User: 100, Idle: 200},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			busy, idle, ok := ComputeSystemCPUDelta(tc.prev, tc.cur)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (busy=%v, idle=%v)", ok, tc.wantOK, busy, idle)
			}
			if !ok {
				return
			}
			if busy != tc.wantBusy || idle != tc.wantIdle {
				t.Fatalf("got (busy=%.2f, idle=%.2f), want (%.2f, %.2f)", busy, idle, tc.wantBusy, tc.wantIdle)
			}
			if busy+idle != 100.0 {
				t.Fatalf("busy (%.2f) + idle (%.2f) != 100", busy, idle)
			}
		})
	}
}

func TestSystemCPUTrackerStorageAndGracefulUnreadable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	procRoot := filepath.Join(dir, "proc")
	if err := os.MkdirAll(procRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	writeStat := func(user, nice, sys, idle, iowait uint64) {
		t.Helper()
		content := "cpu  " + formatUint64s(user, nice, sys, idle, iowait, 0, 0, 0, 0, 0) + "\ncpu0 1 2 3 4 5 0 0 0 0 0\n"
		if err := os.WriteFile(filepath.Join(procRoot, "stat"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var tracker SystemCPUTracker
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Missing /proc/stat (e.g. non-Linux): gracefully skipped with no error or file creation.
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0,
		StorePath: statePath,
		SessionID: "sess-1",
	})
	if _, err := os.Stat(telemetrydb.SiblingPath(statePath)); !os.IsNotExist(err) {
		t.Fatalf("expected no telemetry.db when /proc/stat is missing, stat err = %v", err)
	}

	// Write baseline /proc/stat and call at t0: captures baseline, writes 0 samples.
	writeStat(100, 0, 50, 200, 50)
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0,
		StorePath: statePath,
		SessionID: "sess-1",
	})
	if _, err := os.Stat(telemetrydb.SiblingPath(statePath)); !os.IsNotExist(err) {
		t.Fatalf("expected no telemetry.db on baseline tick, stat err = %v", err)
	}

	// Call at t0 + 30s (< 1m interval): writes 0 samples.
	writeStat(200, 0, 75, 250, 75)
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0.Add(30 * time.Second),
		StorePath: statePath,
		SessionID: "sess-1",
	})

	// Call at t0 + 1m: records first delta (dUser=200, dSys=50, dIdle=100, dIowait=50 => busy=62.5, idle_gap=37.5).
	writeStat(300, 0, 100, 300, 100)
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0.Add(time.Minute),
		StorePath: statePath,
		SessionID: "sess-1",
	})

	// Call at t0 + 2m: records second delta (dUser=300, dSys=100, dIdle=100, dIowait=0 => busy=80, idle_gap=20).
	writeStat(600, 0, 200, 400, 100)
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0.Add(2 * time.Minute),
		StorePath: statePath,
		SessionID: "sess-1",
	})

	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(statePath))
	if err != nil {
		t.Fatalf("OpenRead telemetry.db: %v", err)
	}
	defer r.Close()

	samples, err := r.ReadByKind(ctx, SystemCPUKind)
	if err != nil {
		t.Fatalf("ReadByKind: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("got %d samples, want 2", len(samples))
	}

	var f1, f2 SystemCPUFact
	if err := json.Unmarshal(samples[0].Payload, &f1); err != nil {
		t.Fatalf("unmarshal sample 0: %v", err)
	}
	if f1.SessionID != "sess-1" || f1.WindowMS != 60_000 || f1.CPUBusyPct != 62.5 || f1.IdleGapPct != 37.5 {
		t.Fatalf("sample 0 = %+v, want session=sess-1 window=60000 busy=62.5 idle=37.5", f1)
	}
	if samples[0].TS != t0.Add(time.Minute).UnixMilli() {
		t.Fatalf("sample 0 TS = %d, want %d", samples[0].TS, t0.Add(time.Minute).UnixMilli())
	}

	if err := json.Unmarshal(samples[1].Payload, &f2); err != nil {
		t.Fatalf("unmarshal sample 1: %v", err)
	}
	if f2.CPUBusyPct != 80 || f2.IdleGapPct != 20 || f2.WindowMS != 60_000 {
		t.Fatalf("sample 1 = %+v, want busy=80 idle=20 window=60000", f2)
	}
}

func TestSystemCPUTrackerReportsWriteErrorAndRetries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	procRoot := filepath.Join(dir, "proc")
	if err := os.MkdirAll(procRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	statPath := filepath.Join(procRoot, "stat")
	if err := os.WriteFile(statPath, []byte("cpu  100 0 0 100 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Block telemetry.db creation with a directory.
	telPath := telemetrydb.SiblingPath(statePath)
	if err := os.MkdirAll(telPath, 0o755); err != nil {
		t.Fatal(err)
	}

	var tracker SystemCPUTracker
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	tracker.Prime(procRoot, t0)

	if err := os.WriteFile(statPath, []byte("cpu  250 0 0 150 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var logged []string
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0.Add(time.Minute),
		StorePath: statePath,
		Reportf: func(format string, args ...any) {
			logged = append(logged, format)
		},
	})
	if len(logged) != 1 || !strings.Contains(logged[0], "system cpu") {
		t.Fatalf("expected 1 logged error, got %v", logged)
	}

	// Remove blocker and retry; baseline was preserved so sample succeeds.
	if err := os.Remove(telPath); err != nil {
		t.Fatal(err)
	}
	tracker.RecordIfDue(ctx, SystemCPUParams{
		ProcRoot:  procRoot,
		At:        t0.Add(2 * time.Minute),
		StorePath: statePath,
	})
	r, err := telemetrydb.OpenRead(ctx, telPath)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer r.Close()
	n, err := r.Count(ctx, SystemCPUKind)
	if err != nil || n != 1 {
		t.Fatalf("Count = (%d, %v), want 1", n, err)
	}
}

func formatUint64s(vals ...uint64) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = formatUint64(v)
	}
	return strings.Join(parts, " ")
}

func formatUint64(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
