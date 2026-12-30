package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenCheckLogPreservesExistingLogWhenPriorFailNil(t *testing.T) {
	t.Parallel()

	logDir := t.TempDir()
	firstFile, firstPath, err := openCheckLog(logDir, 0, "browser-readonly", nil)
	if err != nil {
		t.Fatalf("first openCheckLog: %v", err)
	}
	if _, err := firstFile.WriteString("attempt-1-timeout\n"); err != nil {
		t.Fatal(err)
	}
	firstFile.Close()

	secondFile, secondPath, err := openCheckLog(logDir, 0, "browser-readonly", nil)
	if err != nil {
		t.Fatalf("second openCheckLog: %v", err)
	}
	if _, err := secondFile.WriteString("attempt-2-pass\n"); err != nil {
		t.Fatal(err)
	}
	secondFile.Close()

	if secondPath != filepath.Join(logDir, "00-browser-readonly.attempt-2.log") {
		t.Fatalf("secondPath = %q, want 00-browser-readonly.attempt-2.log", secondPath)
	}
	gotFirst, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotFirst) != "attempt-1-timeout\n" {
		t.Fatalf("first log was overwritten: %q", string(gotFirst))
	}
}
