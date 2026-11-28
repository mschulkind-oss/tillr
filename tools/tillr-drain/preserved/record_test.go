package preserved

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestForEventCapsFilesAndKeepsTotals(t *testing.T) {
	var files []PreservedFile
	for i := 0; i < MaxEventFiles+10; i++ {
		files = append(files, PreservedFile{Path: fmt.Sprint("f", i)})
	}
	got := EndedWorkSaved{Files: files}.ForEvent()
	if len(got.Files) != MaxEventFiles || got.FilesTotal != MaxEventFiles+10 || got.FilesOmitted != 10 {
		t.Fatalf("capped = %d total=%d omitted=%d", len(got.Files), got.FilesTotal, got.FilesOmitted)
	}
	w := PreservedWork{Files: files}.ForEvent()
	if len(w.Files) != MaxEventFiles || w.FilesOmitted != 10 {
		t.Fatalf("work capped = %d omitted=%d", len(w.Files), w.FilesOmitted)
	}
	if len(files) != MaxEventFiles+10 {
		t.Fatal("input slice shortened")
	}
}

func TestInventoryUntrackedSkipsSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out", "a"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	inv := InventoryUntracked(dir, []string{"out/a", "pipe"})
	if inv.Files != 1 || inv.Bytes != 3 || len(inv.Skipped) != 1 || inv.Skipped[0] != "pipe" || len(inv.TopDirs) != 1 || inv.TopDirs[0] != "out" {
		t.Fatalf("inventory = %+v", inv)
	}
}
