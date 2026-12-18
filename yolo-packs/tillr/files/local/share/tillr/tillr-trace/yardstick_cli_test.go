package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestYardstickCLI(t *testing.T) {
	casePath := filepath.Join("yardstick", "v1", "examples", "savings.case.json")
	code, out := captureStdoutDiscovery(t, func() int {
		return runCLI([]string{"yardstick", casePath})
	})
	if code != 0 {
		t.Fatalf("yardstick CLI exit=%d out=%s", code, out)
	}
	if !strings.Contains(out, `"status":"compared"`) {
		t.Fatalf("unexpected yardstick output: %s", out)
	}

	outFile := filepath.Join(t.TempDir(), "result.json")
	code, _ = captureStdoutDiscovery(t, func() int {
		return runCLI([]string{"yardstick", "--out", outFile, casePath})
	})
	if code != 0 {
		t.Fatalf("yardstick --out CLI exit=%d", code)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read --out file: %v", err)
	}
	if !strings.Contains(string(raw), `"status":"compared"`) {
		t.Fatalf("unexpected --out file content: %s", raw)
	}
}
