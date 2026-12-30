package aimd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadPSIFileWithFallback(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "cgroup.io.pressure")
	fallback := filepath.Join(dir, "host.io.pressure")

	if err := os.WriteFile(fallback, []byte("some avg10=12.00 avg60=24.50 avg300=18.00 total=100\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Missing primary falls back to host path.
	if got := readPSIFileWithFallback(primary, fallback); got != 24.50 {
		t.Fatalf("missing primary: got %.2f, want 24.50", got)
	}

	// Readable primary overrides higher fallback (e.g., unrelated host HDD traffic).
	if err := os.WriteFile(primary, []byte("some avg10=1.00 avg60=3.25 avg300=2.00 total=10\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readPSIFileWithFallback(primary, fallback); got != 3.25 {
		t.Fatalf("readable primary: got %.2f, want 3.25", got)
	}

	// Unparseable primary falls back to host path.
	if err := os.WriteFile(primary, []byte("not-psi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readPSIFileWithFallback(primary, fallback); got != 24.50 {
		t.Fatalf("unparseable primary: got %.2f, want 24.50", got)
	}
}

func TestReadHostPressureFrom(t *testing.T) {
	dir := t.TempDir()
	cpuPath := filepath.Join(dir, "cpu.pressure")
	loadPath := filepath.Join(dir, "loadavg")

	if err := os.WriteFile(cpuPath, []byte("some avg10=45.25 avg60=30.00 avg300=12.00 total=100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loadPath, []byte("12.75 10.50 8.25 3/400 12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := ReadHostPressureFrom(cpuPath, loadPath, 8)
	if !got.CPUAvg10Available || got.CPUAvg10 != 45.25 {
		t.Fatalf("CPUAvg10 = (%.2f, %v), want (45.25, true)", got.CPUAvg10, got.CPUAvg10Available)
	}
	if !got.LoadAvgAvailable || got.LoadAvg1 != 12.75 {
		t.Fatalf("LoadAvg1 = (%.2f, %v), want (12.75, true)", got.LoadAvg1, got.LoadAvgAvailable)
	}
	if got.NumCPU != 8 {
		t.Fatalf("NumCPU = %d, want 8", got.NumCPU)
	}

	// Missing or invalid files degrade gracefully.
	missing := ReadHostPressureFrom(filepath.Join(dir, "missing-cpu"), filepath.Join(dir, "missing-load"), 4)
	if missing.CPUAvg10Available || missing.LoadAvgAvailable {
		t.Fatalf("missing files should not report available: %+v", missing)
	}
	if _, ok := ParseLoadAvg1("-1.0 0.5 0.5 1/10 1"); ok {
		t.Fatal("negative loadavg should be rejected")
	}
	if _, ok := ParsePSISomeAvg10("full avg10=10.00 avg60=20.00\n"); ok {
		t.Fatal("full-only PSI should not match some avg10")
	}
}

func TestReadHostCPUCountFrom(t *testing.T) {
	dir := t.TempDir()
	onlinePath := filepath.Join(dir, "online")
	cpuinfoPath := filepath.Join(dir, "cpuinfo")

	if err := os.WriteFile(onlinePath, []byte("0-11\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpuinfoPath, []byte("processor\t: 0\nprocessor\t: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readHostCPUCountFrom(onlinePath, cpuinfoPath, 4); got != 12 {
		t.Fatalf("online 0-11: got %d, want 12", got)
	}

	if err := os.WriteFile(onlinePath, []byte("0-3,8-11\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readHostCPUCountFrom(onlinePath, cpuinfoPath, 4); got != 8 {
		t.Fatalf("online 0-3,8-11: got %d, want 8", got)
	}

	// Unparseable/missing online falls back to /proc/cpuinfo.
	if err := os.WriteFile(onlinePath, []byte("5-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readHostCPUCountFrom(onlinePath, cpuinfoPath, 4); got != 2 {
		t.Fatalf("cpuinfo fallback: got %d, want 2", got)
	}

	// Both missing/invalid falls back to runtime fallback.
	if got := readHostCPUCountFrom(filepath.Join(dir, "missing-online"), filepath.Join(dir, "missing-cpuinfo"), 6); got != 6 {
		t.Fatalf("runtime fallback: got %d, want 6", got)
	}
}
