package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunEmitsSlownessProfileAlongsideVerdictAndFlags(t *testing.T) {
	worktree := tree(t)
	plan := planRecord(t, planIn{
		PlanID: "p-prof-1", BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197", RegistryDigest: "d-1",
		Checks: []planCheck{
			{CheckID: "non-go-pass", Command: []string{"sh", "-c", "exit 0"}, TimeoutMS: 5000},
		},
	})

	// 1. Default path alongside --output
	outDir := scratch(t, "default-profile")
	verdictPath := filepath.Join(outDir, "gate.verdict.json")
	code, stderr := run(t, "run", "--input", plan, "--worktree", worktree, "--output", verdictPath)
	if code != 0 {
		t.Fatalf("run exited %d: %s", code, stderr)
	}
	defaultProfilePath := filepath.Join(outDir, "gate.slowness-profile.json")
	raw, err := os.ReadFile(defaultProfilePath)
	if err != nil {
		t.Fatalf("expected gate.slowness-profile.json alongside verdict: %v", err)
	}
	var prof struct {
		RecordVersion int    `json:"record_version"`
		Kind          string `json:"kind"`
		VerdictID     string `json:"verdict_id"`
		GeneratedAt   string `json:"generated_at"`
		Checks        []struct {
			CheckID            string `json:"check_id"`
			Execution          string `json:"execution"`
			Result             string `json:"result"`
			TopTests           []any  `json:"top_tests"`
			StructuralFindings []any  `json:"structural_findings"`
			Builds             struct {
				TestSubprocessBuilds []any `json:"test_subprocess_builds"`
			} `json:"builds"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatalf("decode profile: %v\n%s", err, raw)
	}
	if prof.RecordVersion != 1 || prof.Kind != "gate.slowness-profile" || prof.VerdictID == "" || prof.GeneratedAt == "" {
		t.Fatalf("unexpected profile header: %+v", prof)
	}
	if len(prof.Checks) != 1 || prof.Checks[0].CheckID != "non-go-pass" || prof.Checks[0].Execution != "ran" {
		t.Fatalf("unexpected checks: %+v", prof.Checks)
	}
	if prof.Checks[0].TopTests == nil || prof.Checks[0].StructuralFindings == nil || prof.Checks[0].Builds.TestSubprocessBuilds == nil {
		t.Fatalf("expected non-nil empty arrays: %+v", prof.Checks[0])
	}

	// 2. --profile-out flag override
	flagProfilePath := filepath.Join(scratch(t, "flag-profile"), "custom.profile.json")
	code, stderr = run(t, "run", "--input", plan, "--worktree", worktree, "--output", filepath.Join(scratch(t, "flag-v"), "v.json"), "--profile-out", flagProfilePath)
	if code != 0 {
		t.Fatalf("run --profile-out exited %d: %s", code, stderr)
	}
	if _, err := os.Stat(flagProfilePath); err != nil {
		t.Fatalf("expected --profile-out file at %s: %v", flagProfilePath, err)
	}

	// 3. TILLR_GATE_PROFILE_OUT env var override
	envProfilePath := filepath.Join(scratch(t, "env-profile"), "env.profile.json")
	cmd := exec.Command(gateBinary(t), "run", "--input", plan, "--worktree", worktree, "--output", filepath.Join(scratch(t, "env-v"), "v.json"))
	cmd.Env = append(os.Environ(), "TILLR_GATE_PROFILE_OUT="+envProfilePath)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("run with TILLR_GATE_PROFILE_OUT failed: %v\n%s", err, outBuf.String())
	}
	if _, err := os.Stat(envProfilePath); err != nil {
		t.Fatalf("expected TILLR_GATE_PROFILE_OUT file at %s: %v", envProfilePath, err)
	}
}

func TestRunProfileWriteFailureIsNonFatal(t *testing.T) {
	worktree := tree(t)
	plan := planRecord(t, planIn{
		PlanID: "p-prof-err", BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197", RegistryDigest: "d-1",
		Checks: []planCheck{
			{CheckID: "passing-check", Command: []string{"sh", "-c", "exit 0"}, TimeoutMS: 5000},
		},
	})
	blocker := write(t, "blocker-file", "not-a-dir")
	badProfileOut := filepath.Join(blocker, "gate.slowness-profile.json")
	verdictPath := filepath.Join(scratch(t, "nonfatal-v"), "gate.verdict.json")

	cmd := exec.Command(gateBinary(t), "run", "--input", plan, "--worktree", worktree, "--output", verdictPath, "--profile-out", badProfileOut)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("expected exit 0 despite profile write failure, got %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "warning: writing slowness profile") {
		t.Fatalf("expected warning on stderr, got: %s", stderr.String())
	}
	if _, err := os.Stat(verdictPath); err != nil {
		t.Fatalf("expected verdict written at %s: %v", verdictPath, err)
	}
}
