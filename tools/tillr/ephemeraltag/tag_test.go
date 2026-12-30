package ephemeraltag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarkNoBackupAndCacheDir(t *testing.T) {
	dir := t.TempDir()

	MarkNoBackup(dir)
	nbPath := filepath.Join(dir, NoBackupFile)
	data, err := os.ReadFile(nbPath)
	if err != nil {
		t.Fatalf("expected .nobackup marker: %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("expected empty .nobackup, got %q", string(data))
	}
	// Idempotent second call.
	MarkNoBackup(dir)

	cacheDir := filepath.Join(dir, "caches")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	MarkCacheDir(cacheDir)
	tagPath := filepath.Join(cacheDir, CacheDirTagFile)
	tagData, err := os.ReadFile(tagPath)
	if err != nil {
		t.Fatalf("expected CACHEDIR.TAG marker: %v", err)
	}
	if !strings.HasPrefix(string(tagData), "Signature: 8a477f597d28d172789f06886806bc55") {
		t.Fatalf("unexpected CACHEDIR.TAG content: %q", string(tagData))
	}
	// Idempotent second call.
	MarkCacheDir(cacheDir)
}
