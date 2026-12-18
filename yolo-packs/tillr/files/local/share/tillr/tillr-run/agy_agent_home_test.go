package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunAgySetsYOLOAgentHome(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "agy", "run-agy"))
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, extraEnv ...string) string {
		t.Helper()
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		envFile := filepath.Join(dir, "agy.env")
		writeExecutable(t, filepath.Join(binDir, "agy"), "#!/bin/sh\nprintenv YOLO_AGENT_HOME > \""+envFile+"\" || true\nprintf '{\"status\":\"SUCCESS\"}\\n'\n")

		workDir := filepath.Join(dir, "work")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		brief := filepath.Join(dir, "brief.md")
		if err := os.WriteFile(brief, []byte(filledBrief(t, workDir)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		durableDir := filepath.Join(dir, "durable")
		if err := os.MkdirAll(filepath.Join(durableDir, "agent-homes", "tillr"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Pre-create sentinel so the test only exercises YOLO_AGENT_HOME propagation.
		if err := os.WriteFile(filepath.Join(durableDir, "agent-homes", "tillr", ".migrate-v1.done"), []byte("v1\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		baseEnv := testEnv(
			[]string{"YOLO_AGENT_HOME", "TILLR_RUN_ID", "TILLR_TRACE_DIR", "TILLR_NODE_ENDING_CONTRACT"},
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"YOLO_DURABLE_DIR="+durableDir,
		)
		baseEnv = append(baseEnv, extraEnv...)

		cmd := exec.Command(adapter, "--backend", "agy", "--model", "gemini-flash-low", "--brief", brief)
		cmd.Dir = workDir
		cmd.Env = baseEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run-agy failed: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatalf("read envFile: %v", err)
		}
		return strings.TrimSpace(string(raw))
	}

	t.Run("defaults to tillr when YOLO_DURABLE_DIR is set", func(t *testing.T) {
		if got := runCase(t); got != "tillr" {
			t.Fatalf("YOLO_AGENT_HOME = %q, want %q", got, "tillr")
		}
	})

	t.Run("respects explicit override", func(t *testing.T) {
		if got := runCase(t, "YOLO_AGENT_HOME=custom-bucket"); got != "custom-bucket" {
			t.Fatalf("YOLO_AGENT_HOME = %q, want %q", got, "custom-bucket")
		}
	})
}
