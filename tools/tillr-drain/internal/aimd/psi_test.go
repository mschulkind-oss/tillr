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
