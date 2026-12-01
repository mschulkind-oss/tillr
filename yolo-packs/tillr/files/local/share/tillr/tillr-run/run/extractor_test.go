package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtractorResolvesFromTheAdaptersDirectory pins the layout rule criterion 1 states: a
// run's extractor is the file beside the adapter its request names, so a backend's own name
// never becomes a directory name. A policy spells its adapter relative to the repository
// root while the backends directory is the same tree's, so the adapter's own directory is
// the last component of the path it was named by; an absolute adapter carries it already.
func TestExtractorResolvesFromTheAdaptersDirectory(t *testing.T) {
	cases := []struct{ name, backendsDir, adapter, want string }{
		{
			name:        "an absolute adapter",
			backendsDir: "/repo/tools/tillr-run/backends",
			adapter:     "/repo/tools/tillr-run/backends/pi/run-pi",
			want:        "/repo/tools/tillr-run/backends/pi/extract-report",
		},
		{
			name:        "the policy's repository-relative spelling",
			backendsDir: "/repo/tools/tillr-run/backends",
			adapter:     "tools/tillr-run/backends/pi/run-pi",
			want:        "/repo/tools/tillr-run/backends/pi/extract-report",
		},
		{
			name:        "a bare adapter name is on PATH, not in a known directory",
			backendsDir: "/repo/tools/tillr-run/backends",
			adapter:     "run-pi",
			want:        "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := extractorFor(c.backendsDir, c.adapter); got != c.want {
				t.Fatalf("extractorFor(%q, %q) = %q, want %q", c.backendsDir, c.adapter, got, c.want)
			}
		})
	}
}

func TestResolveExecAdapterUsesBackendsDir(t *testing.T) {
	backendsDir := filepath.Join(t.TempDir(), "tools", "tillr-run", "backends")
	piDir := filepath.Join(backendsDir, "pi")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(piDir, "run-pi")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveExecAdapter(backendsDir, "pi", "tools/tillr-run/backends/pi/run-pi")
	if err != nil || got != want {
		t.Fatalf("resolveExecAdapter = (%q, %v), want (%q, nil)", got, err, want)
	}
	got, err = resolveExecAdapter(backendsDir, "command", "tools/tillr-run/backends/pi/run-pi")
	if err != nil || got != "tools/tillr-run/backends/pi/run-pi" {
		t.Fatalf("command backend adapter was rewritten to (%q, %v)", got, err)
	}
	got, err = resolveExecAdapter(backendsDir, "pi", "run-pi")
	if err != nil || got != "run-pi" {
		t.Fatalf("bare adapter name was rewritten to (%q, %v)", got, err)
	}
	missingAdapter := filepath.Join(piDir, "missing-adapter")
	if _, err := resolveExecAdapter(backendsDir, "pi", "tools/tillr-run/backends/pi/missing-adapter"); err == nil || !strings.Contains(err.Error(), missingAdapter) {
		t.Fatalf("expected error naming %q, got %v", missingAdapter, err)
	}
	dirAdapter := filepath.Join(piDir, "dir-adapter")
	if err := os.MkdirAll(dirAdapter, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveExecAdapter(backendsDir, "pi", "tools/tillr-run/backends/pi/dir-adapter"); err == nil || !strings.Contains(err.Error(), dirAdapter) {
		t.Fatalf("expected error naming %q, got %v", dirAdapter, err)
	}
}
