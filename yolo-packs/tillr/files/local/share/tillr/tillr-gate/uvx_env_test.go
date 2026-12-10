package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/shards"
	"github.com/mschulkind-oss/tillr/record"
)

func TestCheckEnvStripsUvxUnlessDeclaredInTools(t *testing.T) {
	binDir := t.TempDir()
	for _, name := range []string{"uvx", "sibling-tool"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOCACHE", t.TempDir())

	t.Run("stripped when uvx is not declared", func(t *testing.T) {
		env := shards.EnvSliceToMap(checkEnv(PlanCheck{
			CheckID: "go-test-example",
			Tools:   []string{"sh", "go", "git"},
		}))
		t.Setenv("PATH", env["PATH"])
		if found, err := exec.LookPath("uvx"); err == nil {
			t.Fatalf("expected uvx stripped from check PATH, found %q", found)
		}
		if _, err := exec.LookPath("sibling-tool"); err != nil {
			t.Fatalf("expected sibling-tool kept on check PATH: %v", err)
		}
	})

	t.Run("preserved when uvx is declared", func(t *testing.T) {
		env := shards.EnvSliceToMap(checkEnv(PlanCheck{
			CheckID: "documents",
			Tools:   []string{"uvx"},
		}))
		t.Setenv("PATH", env["PATH"])
		if _, err := exec.LookPath("uvx"); err != nil {
			t.Fatalf("expected uvx kept when declared in Tools: %v", err)
		}
	})
}

func TestCheckEnvBypassesGitShim(t *testing.T) {
	shimDir := t.TempDir()
	realDir := t.TempDir()
	shimGit := filepath.Join(shimDir, "git")
	realGit := filepath.Join(realDir, "git")
	if err := os.WriteFile(shimGit, []byte("#!/bin/sh\n_yg_tool=git\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realGit, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+realDir)
	t.Setenv("GOCACHE", t.TempDir())

	env := shards.EnvSliceToMap(checkEnv(PlanCheck{
		CheckID: "go-test-example",
		Tools:   []string{"sh", "go", "git"},
	}))
	t.Setenv("PATH", env["PATH"])
	got, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("expected real git on check PATH: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(got)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", got, err)
	}
	wantReal, err := filepath.EvalSymlinks(realGit)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", realGit, err)
	}
	if resolved != wantReal {
		t.Fatalf("expected git shim bypassed to %q, got %q (resolved %q)", wantReal, got, resolved)
	}
}

func TestRunReportsToolNotDeclaredWhenStrippedToolOmittedAndRunsWhenDeclared(t *testing.T) {
	binDir := t.TempDir()
	uvxPath := filepath.Join(binDir, "uvx")
	if err := os.WriteFile(uvxPath, []byte("#!/bin/sh\necho uvx-ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOCACHE", t.TempDir())

	makePlan := func(check PlanCheck) record.Envelope {
		payload, err := json.Marshal(PlanPayload{
			PlanID:         "p-uvx",
			BaseSHA:        "1111111111",
			TreeSHA:        "1111111111",
			RegistryDigest: "d-uvx",
			Checks:         []PlanCheck{check},
		})
		if err != nil {
			t.Fatal(err)
		}
		return record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          PlanKind,
			ID:            "p-uvx",
			Producer:      record.Producer{System: record.System, Utility: "gate", Version: Version},
			CreatedAt:     time.Unix(1700000000, 0).UTC(),
			Payload:       payload,
		}
	}

	assertToolNotDeclared := func(t *testing.T, command []string) {
		t.Helper()
		worktree := t.TempDir()
		logs := filepath.Join(t.TempDir(), "logs")
		env, err := Run(makePlan(PlanCheck{
			CheckID:   "documents",
			Command:   command,
			TimeoutMS: 5000,
		}), worktree, logs)
		if err == nil {
			t.Fatalf("expected error when uvx is not declared in Tools")
		}
		if got := exitCode(err); got != record.ExitExternal {
			t.Fatalf("exitCode(err) = %d, want %d: %v", got, record.ExitExternal, err)
		}
		for _, want := range []string{"tool not declared", "uvx", `"tools"`} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("expected error %q to contain %q", err.Error(), want)
			}
		}
		var verdict VerdictPayload
		if err := json.Unmarshal(env.Payload, &verdict); err != nil {
			t.Fatal(err)
		}
		if len(verdict.Checks) != 1 {
			t.Fatalf("got %d checks, want 1", len(verdict.Checks))
		}
		gotCheck := verdict.Checks[0]
		if gotCheck.Result != ResultError {
			t.Fatalf("check result = %q, want %q", gotCheck.Result, ResultError)
		}
		for _, want := range []string{"tool not declared", "uvx", `"tools"`} {
			if !strings.Contains(gotCheck.Cause, want) {
				t.Fatalf("expected verdict check cause %q to contain %q", gotCheck.Cause, want)
			}
		}
		logBytes, readErr := os.ReadFile(gotCheck.LogRef)
		if readErr != nil {
			t.Fatalf("reading check log %q: %v", gotCheck.LogRef, readErr)
		}
		for _, want := range []string{"tool not declared", "uvx", `"tools"`} {
			if !strings.Contains(string(logBytes), want) {
				t.Fatalf("expected check log %q to contain %q", string(logBytes), want)
			}
		}
	}

	t.Run("direct command naming stripped tool is caught before running", func(t *testing.T) {
		assertToolNotDeclared(t, []string{"uvx", "--version"})
	})

	t.Run("child command exiting with missing stripped tool is caught", func(t *testing.T) {
		assertToolNotDeclared(t, []string{"sh", "-c", "uvx --version"})
	})

	t.Run("same checks run with uvx on PATH when declared in tools", func(t *testing.T) {
		for _, command := range [][]string{
			{"uvx", "--version"},
			{"sh", "-c", "uvx --version"},
		} {
			worktree := t.TempDir()
			logs := filepath.Join(t.TempDir(), "logs")
			env, err := Run(makePlan(PlanCheck{
				CheckID:   "documents",
				Command:   command,
				Tools:     []string{"uvx"},
				TimeoutMS: 5000,
			}), worktree, logs)
			if err != nil {
				t.Fatalf("command %v failed when uvx declared in Tools: %v", command, err)
			}
			var verdict VerdictPayload
			if err := json.Unmarshal(env.Payload, &verdict); err != nil {
				t.Fatal(err)
			}
			if verdict.Result != ResultPass || len(verdict.Checks) != 1 || verdict.Checks[0].Result != ResultPass {
				t.Fatalf("unexpected verdict when uvx declared: %+v", verdict)
			}
			logBytes, readErr := os.ReadFile(verdict.Checks[0].LogRef)
			if readErr != nil {
				t.Fatalf("reading check log: %v", readErr)
			}
			if !strings.Contains(string(logBytes), "uvx-ran") {
				t.Fatalf("expected uvx-ran in log, got %q", string(logBytes))
			}
		}
	})
}

func TestCheckEnvPinsSharedGoCacheWhenUnset(t *testing.T) {
	t.Setenv("GOCACHE", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	env := shards.EnvSliceToMap(checkEnv(PlanCheck{}))
	if want := shards.SharedCacheDir(map[string]string{"XDG_CACHE_HOME": os.Getenv("XDG_CACHE_HOME")}); env["GOCACHE"] != want {
		t.Fatalf("GOCACHE = %q, want %q", env["GOCACHE"], want)
	}
	shared := t.TempDir()
	t.Setenv("GOCACHE", shared)
	if got := shards.EnvSliceToMap(checkEnv(PlanCheck{}))["GOCACHE"]; got != shared {
		t.Fatalf("explicit GOCACHE = %q, want %q", got, shared)
	}
}

func TestCheckEnvEnsuresTrimpathInGoFlags(t *testing.T) {
	t.Run("adds trimpath by default", func(t *testing.T) {
		t.Setenv("GOFLAGS", "")
		t.Setenv("TILLR_GATE_TRIMPATH", "")
		env := shards.EnvSliceToMap(checkEnv(PlanCheck{}))
		if env["GOFLAGS"] != "-trimpath" {
			t.Fatalf("GOFLAGS = %q, want -trimpath", env["GOFLAGS"])
		}
	})

	t.Run("appends trimpath to existing GOFLAGS without duplication", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-mod=mod")
		t.Setenv("TILLR_GATE_TRIMPATH", "")
		env := shards.EnvSliceToMap(checkEnv(PlanCheck{}))
		if env["GOFLAGS"] != "-mod=mod -trimpath" {
			t.Fatalf("GOFLAGS = %q, want %q", env["GOFLAGS"], "-mod=mod -trimpath")
		}
		t.Setenv("GOFLAGS", "-mod=mod -trimpath")
		env = shards.EnvSliceToMap(checkEnv(PlanCheck{}))
		if env["GOFLAGS"] != "-mod=mod -trimpath" {
			t.Fatalf("GOFLAGS = %q, want no duplicate -trimpath", env["GOFLAGS"])
		}
	})

	t.Run("respects TILLR_GATE_TRIMPATH=0 opt-out", func(t *testing.T) {
		t.Setenv("GOFLAGS", "-mod=mod")
		t.Setenv("TILLR_GATE_TRIMPATH", "0")
		env := shards.EnvSliceToMap(checkEnv(PlanCheck{}))
		if env["GOFLAGS"] != "-mod=mod" {
			t.Fatalf("GOFLAGS = %q, want -mod=mod when opted out", env["GOFLAGS"])
		}
	})

	t.Run("respects per-check opt-out via check.Env", func(t *testing.T) {
		t.Setenv("GOFLAGS", "")
		t.Setenv("TILLR_GATE_TRIMPATH", "")
		env := shards.EnvSliceToMap(checkEnv(PlanCheck{
			Env: map[string]string{"TILLR_GATE_TRIMPATH": "0"},
		}))
		if strings.Contains(env["GOFLAGS"], "-trimpath") {
			t.Fatalf("GOFLAGS = %q, want no -trimpath when check opts out", env["GOFLAGS"])
		}
		env = shards.EnvSliceToMap(checkEnv(PlanCheck{
			Env: map[string]string{"GOFLAGS": "-trimpath=false"},
		}))
		if env["GOFLAGS"] != "-trimpath=false" {
			t.Fatalf("GOFLAGS = %q, want -trimpath=false preserved", env["GOFLAGS"])
		}
	})
}
