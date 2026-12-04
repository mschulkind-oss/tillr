package main_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	// TestMain already built the binary from this directory; building it again costs a link.
	exe := bin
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
