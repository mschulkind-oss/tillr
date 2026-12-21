package main_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// `status --store <dir>` is a usage error: exit 2, a stderr diagnostic that names the
// store file inside the directory, and no JSON record on stdout.
func TestStatusOnAStoreDirectoryIsAUsageErrorNamingTheFile(t *testing.T) {
	dir := t.TempDir()
	code, out, stderr := runViewStderr(t, "status", "--store", dir)
	if code != record.ExitUsage {
		t.Fatalf("status --store <dir> exited %d, want usage %d: stderr %q", code, record.ExitUsage, stderr)
	}
	if len(out) != 0 {
		t.Fatalf("status --store <dir> wrote stdout: %q", out)
	}
	want := filepath.Join(dir, "state.db")
	if !strings.Contains(stderr, "is a directory") || !strings.Contains(stderr, want) {
		t.Fatalf("stderr does not name %s: %q", want, stderr)
	}
	if strings.Contains(stderr, "disk I/O error") {
		t.Fatalf("stderr leaked SQLite's disk I/O error: %q", stderr)
	}
}
