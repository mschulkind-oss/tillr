package storelog

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteLoopResultRecordWritesAtomicallyAndArchives(t *testing.T) {
	root := t.TempDir()
	loopDir := filepath.Join(root, ".tillr", "loop")
	t1 := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	var report bytes.Buffer
	WriteLoopResultRecord(root, "", "", t1, map[string]any{"stop": "first"}, &report)
	if report.Len() != 0 {
		t.Fatalf("unexpected report on first write: %s", report.String())
	}
	path := filepath.Join(loopDir, "drain-0-0.json")
	firstBody, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read first drain-0-0.json: %v", err)
	}
	if !strings.Contains(string(firstBody), `"stop":"first"`) {
		t.Fatalf("unexpected first body: %s", firstBody)
	}

	WriteLoopResultRecord(root, "", "", t2, map[string]any{"stop": "second"}, &report)
	if report.Len() != 0 {
		t.Fatalf("unexpected report on second write: %s", report.String())
	}
	archivePath := filepath.Join(loopDir, fmt.Sprintf("drain-0-0-%d.json", t2.UnixNano()))
	archived, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read archived drain-0-0: %v", err)
	}
	if !bytes.Equal(archived, firstBody) {
		t.Fatalf("archived body mismatch: got %q want %q", archived, firstBody)
	}
	entries, err := os.ReadDir(loopDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("leftover temp file in loopDir: %s", e.Name())
		}
	}
}

func TestWriteLoopResultRecordPreservesExistingFileOnWriteFailure(t *testing.T) {
	root := t.TempDir()
	loopDir := filepath.Join(root, ".tillr", "loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(loopDir, "drain-0-0.json")
	original := []byte(`{"stop":"keep-me"}` + "\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}

	origWrite := writeLoopResultAtomic
	writeLoopResultAtomic = func(target string, data []byte, perm os.FileMode) error {
		return os.ErrPermission
	}
	defer func() { writeLoopResultAtomic = origWrite }()

	var report bytes.Buffer
	WriteLoopResultRecord(root, "", "", time.Now().UTC(), map[string]any{"stop": "overwrite"}, &report)
	if !strings.Contains(report.String(), "was not recorded") {
		t.Fatalf("expected failure report, got %q", report.String())
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("existing drain-0-0.json was modified on failure: got %q want %q", got, original)
	}
}
