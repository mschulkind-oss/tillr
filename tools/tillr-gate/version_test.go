package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "tillr-gate")
	data, err := os.ReadFile(gateBin)
	if err != nil {
		t.Fatalf("read gateBin: %v", err)
	}
	if err := os.WriteFile(exe, data, 0o755); err != nil {
		t.Fatalf("copy gateBin: %v", err)
	}
	out, err := exec.Command(exe, "--version").Output()
	if err != nil {
		t.Fatalf("--version: %v", err)
	}
	line := strings.TrimSuffix(string(out), "\n")
	if strings.Contains(line, "\n") {
		t.Fatalf("--version is multi-line: %q", string(out))
	}
	for _, want := range []string{"green ", "digest ", "exe " + exe} {
		if !strings.Contains(line, want) {
			t.Fatalf("--version = %q, missing %q", line, want)
		}
	}
}
