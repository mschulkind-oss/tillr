// Architecture and invariants: docs/reference/goldfish-cli-anti-rot.md
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type goldfishManifest struct {
	DiscoveryArgs []string         `json:"discovery_args"`
	Binaries      []goldfishBinary `json:"binaries"`
}

type goldfishBinary struct {
	Name          string          `json:"name"`
	Module        string          `json:"module"`
	Pkg           string          `json:"pkg"`
	GoldfishLevel int             `json:"goldfish_level"`
	DiscoveryArgs []string        `json:"discovery_args,omitempty"`
	Probes        []goldfishProbe `json:"probes"`
}

type goldfishProbe struct {
	Name                 string   `json:"name"`
	Kind                 string   `json:"kind"`
	Args                 []string `json:"args"`
	ExpectExit           *int     `json:"expect_exit,omitempty"`
	ExpectNonzero        bool     `json:"expect_nonzero,omitempty"`
	ExpectJSON           bool     `json:"expect_json,omitempty"`
	ExpectSchemaV1       bool     `json:"expect_schema_v1,omitempty"`
	ExpectStdoutContains []string `json:"expect_stdout_contains,omitempty"`
	ExpectStderrContains []string `json:"expect_stderr_contains,omitempty"`
}

type goldfishSchemaV1 struct {
	SchemaVersion int             `json:"schemaVersion"`
	Name          string          `json:"name"`
	Version       string          `json:"version"`
	Commands      json.RawMessage `json:"commands"`
}

func loadGoldfishManifest(path string) (goldfishManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return goldfishManifest{}, fmt.Errorf("read %s: %w", path, err)
	}
	var m goldfishManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return goldfishManifest{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return m, nil
}

func validateGoldfishManifest(m goldfishManifest, repoRoot string) error {
	if len(m.DiscoveryArgs) == 0 {
		return fmt.Errorf("top-level discovery_args must be non-empty")
	}
	for i, arg := range m.DiscoveryArgs {
		if strings.TrimSpace(arg) == "" {
			return fmt.Errorf("top-level discovery_args[%d] must be non-empty", i)
		}
	}
	if len(m.Binaries) == 0 {
		return fmt.Errorf("binaries must be non-empty")
	}

	seenBinaries := make(map[string]bool, len(m.Binaries))
	statemapLevel := -1

	for _, b := range m.Binaries {
		if strings.TrimSpace(b.Name) == "" {
			return fmt.Errorf("binary entry has empty name")
		}
		if seenBinaries[b.Name] {
			return fmt.Errorf("duplicate binary name %q", b.Name)
		}
		seenBinaries[b.Name] = true

		if strings.TrimSpace(b.Module) == "" {
			return fmt.Errorf("binary %q: module must be non-empty", b.Name)
		}
		if strings.TrimSpace(b.Pkg) == "" {
			return fmt.Errorf("binary %q: pkg must be non-empty", b.Name)
		}
		if b.GoldfishLevel < 0 || b.GoldfishLevel > 2 {
			return fmt.Errorf("binary %q: goldfish_level %d must be in 0..2", b.Name, b.GoldfishLevel)
		}
		if b.Name == "statemap" {
			statemapLevel = b.GoldfishLevel
		}

		modDir := filepath.Join(repoRoot, filepath.FromSlash(b.Module))
		info, err := os.Stat(modDir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("binary %q: module directory %q does not exist", b.Name, b.Module)
		}

		for i, arg := range b.DiscoveryArgs {
			if strings.TrimSpace(arg) == "" {
				return fmt.Errorf("binary %q: discovery_args[%d] must be non-empty", b.Name, i)
			}
		}

		if len(b.Probes) == 0 {
			return fmt.Errorf("binary %q: probes must be non-empty", b.Name)
		}

		seenProbes := make(map[string]bool, len(b.Probes))
		hasReadOnly := false
		hasRefusal := false

		for _, p := range b.Probes {
			if strings.TrimSpace(p.Name) == "" {
				return fmt.Errorf("binary %q: probe has empty name", b.Name)
			}
			if seenProbes[p.Name] {
				return fmt.Errorf("binary %q: duplicate probe name %q", b.Name, p.Name)
			}
			seenProbes[p.Name] = true

			switch p.Kind {
			case "read-only":
				hasReadOnly = true
			case "refusal":
				hasRefusal = true
			default:
				return fmt.Errorf("binary %q probe %q: kind %q must be \"read-only\" or \"refusal\"", b.Name, p.Name, p.Kind)
			}

			if len(p.Args) == 0 {
				return fmt.Errorf("binary %q probe %q: args must be non-empty", b.Name, p.Name)
			}
			hasExact := p.ExpectExit != nil
			if hasExact == p.ExpectNonzero {
				return fmt.Errorf("binary %q probe %q: exactly one of expect_exit or expect_nonzero: true must be set", b.Name, p.Name)
			}
		}

		if !hasReadOnly {
			return fmt.Errorf("binary %q: must declare at least one read-only probe", b.Name)
		}
		if !hasRefusal {
			return fmt.Errorf("binary %q: must declare at least one refusal probe", b.Name)
		}
	}

	if statemapLevel < 2 {
		return fmt.Errorf("statemap must be present with goldfish_level >= 2 (got %d)", statemapLevel)
	}
	return nil
}

func checkProbeResult(probe goldfishProbe, exitCode int, stdout, stderr []byte, cwdFiles, homeFiles []string) error {
	if probe.ExpectExit != nil && exitCode != *probe.ExpectExit {
		return fmt.Errorf("exit code = %d, want %d (stdout=%q, stderr=%q)", exitCode, *probe.ExpectExit, string(stdout), string(stderr))
	}
	if probe.ExpectNonzero && exitCode == 0 {
		return fmt.Errorf("exit code = 0, want non-zero (stdout=%q, stderr=%q)", string(stdout), string(stderr))
	}
	if idx := bytes.Index(stdout, []byte("\x1b[")); idx >= 0 {
		return fmt.Errorf("stdout contains ANSI CSI escape at byte %d: %q", idx, snippetAround(stdout, idx))
	}
	if idx := bytes.Index(stderr, []byte("\x1b[")); idx >= 0 {
		return fmt.Errorf("stderr contains ANSI CSI escape at byte %d: %q", idx, snippetAround(stderr, idx))
	}
	if len(cwdFiles) > 0 {
		return fmt.Errorf("wrote unexpected file(s) to isolated cwd: %v", cwdFiles)
	}
	if len(homeFiles) > 0 {
		return fmt.Errorf("wrote unexpected file(s) to isolated HOME: %v", homeFiles)
	}
	if probe.ExpectJSON || probe.ExpectSchemaV1 {
		trimmed := bytes.TrimSpace(stdout)
		if len(trimmed) == 0 || !json.Valid(trimmed) {
			return fmt.Errorf("stdout is not valid JSON: %q", string(stdout))
		}
		if probe.ExpectSchemaV1 {
			var s goldfishSchemaV1
			if err := json.Unmarshal(trimmed, &s); err != nil {
				return fmt.Errorf("decode CLI Schema v1: %w", err)
			}
			if s.SchemaVersion != 1 {
				return fmt.Errorf("schemaVersion = %d, want 1", s.SchemaVersion)
			}
			if strings.TrimSpace(s.Name) == "" {
				return fmt.Errorf("schema v1 name is empty")
			}
			if strings.TrimSpace(s.Version) == "" {
				return fmt.Errorf("schema v1 version is empty")
			}
			if len(bytes.TrimSpace(s.Commands)) == 0 || string(bytes.TrimSpace(s.Commands)) == "null" {
				return fmt.Errorf("schema v1 commands is empty")
			}
			var cmds []json.RawMessage
			if err := json.Unmarshal(s.Commands, &cmds); err != nil || len(cmds) == 0 {
				return fmt.Errorf("schema v1 commands must be a non-empty array")
			}
		}
	}
	for _, want := range probe.ExpectStdoutContains {
		if !strings.Contains(string(stdout), want) {
			return fmt.Errorf("stdout missing expected substring %q (got %q)", want, string(stdout))
		}
	}
	for _, want := range probe.ExpectStderrContains {
		if !strings.Contains(string(stderr), want) {
			return fmt.Errorf("stderr missing expected substring %q (got %q)", want, string(stderr))
		}
	}
	return nil
}

func snippetAround(b []byte, idx int) string {
	start := idx - 16
	if start < 0 {
		start = 0
	}
	end := idx + 32
	if end > len(b) {
		end = len(b)
	}
	return string(b[start:end])
}

func TestGoldfishManifestValid(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	m, err := loadGoldfishManifest(filepath.Join(repoRoot, "goldfish.json"))
	if err != nil {
		t.Fatalf("load goldfish.json: %v", err)
	}
	if err := validateGoldfishManifest(m, repoRoot); err != nil {
		t.Fatalf("validate goldfish.json: %v", err)
	}

	wantCovered := []string{
		"statemap",
		"tillr",
		"tillr-store",
		"tillr-item",
		"tillr-land",
		"tillr-drain",
		"tillr-run",
		"tillr-gate",
		"tillr-view",
		"tillr-watch",
		"tillr-trace",
		"tillr-loop",
		"tillr-roll",
		"tillr-bridge",
		"tillr-audit",
	}
	got := make(map[string]bool, len(m.Binaries))
	for _, b := range m.Binaries {
		got[b.Name] = true
	}
	for _, name := range wantCovered {
		if !got[name] {
			t.Errorf("goldfish.json missing required covered binary %q", name)
		}
	}
}

func TestValidateGoldfishManifestRejectsInvalidInputs(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	zero := 0
	validBase := func() goldfishManifest {
		return goldfishManifest{
			DiscoveryArgs: []string{"__schema"},
			Binaries: []goldfishBinary{
				{
					Name:          "statemap",
					Module:        "tools/statemap",
					Pkg:           "./cmd/statemap",
					GoldfishLevel: 2,
					Probes: []goldfishProbe{
						{Name: "help", Kind: "read-only", Args: []string{"--help"}, ExpectExit: &zero},
						{Name: "bad", Kind: "refusal", Args: []string{"__bad__"}, ExpectNonzero: true},
					},
				},
			},
		}
	}

	cases := []struct {
		name    string
		mutate  func(*goldfishManifest)
		wantErr string
	}{
		{
			name:    "empty discovery_args",
			mutate:  func(m *goldfishManifest) { m.DiscoveryArgs = nil },
			wantErr: "discovery_args",
		},
		{
			name:    "empty binaries",
			mutate:  func(m *goldfishManifest) { m.Binaries = nil },
			wantErr: "binaries",
		},
		{
			name: "duplicate binary name",
			mutate: func(m *goldfishManifest) {
				m.Binaries = append(m.Binaries, m.Binaries[0])
			},
			wantErr: "duplicate binary",
		},
		{
			name: "invalid goldfish_level",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].GoldfishLevel = 3
			},
			wantErr: "goldfish_level",
		},
		{
			name: "statemap below level 2",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].GoldfishLevel = 1
			},
			wantErr: "statemap",
		},
		{
			name: "missing module directory",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].Module = "tools/does-not-exist"
			},
			wantErr: "does not exist",
		},
		{
			name: "missing refusal probe",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].Probes = m.Binaries[0].Probes[:1]
			},
			wantErr: "refusal",
		},
		{
			name: "duplicate probe name",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].Probes = append(m.Binaries[0].Probes, m.Binaries[0].Probes[0])
			},
			wantErr: "duplicate probe",
		},
		{
			name: "empty probe args",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].Probes[0].Args = nil
			},
			wantErr: "args",
		},
		{
			name: "both expect_exit and expect_nonzero",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].Probes[0].ExpectNonzero = true
			},
			wantErr: "expect_exit or expect_nonzero",
		},
		{
			name: "neither expect_exit nor expect_nonzero",
			mutate: func(m *goldfishManifest) {
				m.Binaries[0].Probes[0].ExpectExit = nil
				m.Binaries[0].Probes[0].ExpectNonzero = false
			},
			wantErr: "expect_exit or expect_nonzero",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validBase()
			tc.mutate(&m)
			err := validateGoldfishManifest(m, repoRoot)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestCheckProbeResult(t *testing.T) {
	zero := 0
	t.Run("valid schema v1 probe passes", func(t *testing.T) {
		p := goldfishProbe{
			Name:                 "schema",
			Kind:                 "read-only",
			Args:                 []string{"__schema"},
			ExpectExit:           &zero,
			ExpectJSON:           true,
			ExpectSchemaV1:       true,
			ExpectStdoutContains: []string{`"statemap"`},
		}
		out := []byte(`{"schemaVersion":1,"name":"statemap","version":"0.1.0","commands":[{"name":"check"}]}`)
		if err := checkProbeResult(p, 0, out, nil, nil, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("rejects ANSI in stdout", func(t *testing.T) {
		p := goldfishProbe{Name: "help", Kind: "read-only", Args: []string{"--help"}, ExpectExit: &zero}
		if err := checkProbeResult(p, 0, []byte("\x1b[31mred\x1b[0m"), nil, nil, nil); err == nil {
			t.Fatal("expected ANSI error, got nil")
		}
	})

	t.Run("rejects side effect in HOME", func(t *testing.T) {
		p := goldfishProbe{Name: "help", Kind: "read-only", Args: []string{"--help"}, ExpectExit: &zero}
		if err := checkProbeResult(p, 0, []byte("ok"), nil, nil, []string{".config"}); err == nil {
			t.Fatal("expected side-effect error, got nil")
		}
	})

	t.Run("rejects invalid JSON", func(t *testing.T) {
		p := goldfishProbe{Name: "schema", Kind: "read-only", Args: []string{"__schema"}, ExpectExit: &zero, ExpectJSON: true}
		if err := checkProbeResult(p, 0, []byte("{not-json"), nil, nil, nil); err == nil {
			t.Fatal("expected JSON error, got nil")
		}
	})

	t.Run("rejects schema v1 missing commands", func(t *testing.T) {
		p := goldfishProbe{Name: "schema", Kind: "read-only", Args: []string{"__schema"}, ExpectExit: &zero, ExpectSchemaV1: true}
		if err := checkProbeResult(p, 0, []byte(`{"schemaVersion":1,"name":"x","version":"1","commands":[]}`), nil, nil, nil); err == nil {
			t.Fatal("expected schema v1 commands error, got nil")
		}
	})
}
