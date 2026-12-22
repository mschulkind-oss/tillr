//go:build goldfish_cli

// Architecture and invariants: docs/reference/goldfish-cli-anti-rot.md
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const hangGuard = 5 * time.Minute

type goldfishCheckReport struct {
	OK       bool `json:"ok"`
	Passed   int  `json:"passed"`
	Failed   int  `json:"failed"`
	Findings []struct {
		ID     string `json:"id"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
		Fix    string `json:"fix"`
	} `json:"findings"`
}

func TestGoldfishCLIAntiRot(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	manifestPath := filepath.Join(repoRoot, "goldfish.json")
	m, err := loadGoldfishManifest(manifestPath)
	if err != nil {
		t.Fatalf("load goldfish.json: %v", err)
	}
	if err := validateGoldfishManifest(m, repoRoot); err != nil {
		t.Fatalf("validate goldfish.json: %v", err)
	}

	goldfishBin, goldfishErr := exec.LookPath("goldfish")
	if goldfishErr != nil {
		if !errors.Is(goldfishErr, exec.ErrNotFound) {
			t.Fatalf("look up goldfish: %v", goldfishErr)
		}
		t.Logf("goldfish not on PATH; skipping goldfish check --level N (Layer A pure-Go probes still enforced)")
	}

	parentPath := os.Getenv("PATH")

	for _, bin := range m.Binaries {
		bin := bin
		t.Run(bin.Name, func(t *testing.T) {
			t.Parallel()
			buildDir := t.TempDir()
			binPath := filepath.Join(buildDir, bin.Name)
			modDir := filepath.Join(repoRoot, filepath.FromSlash(bin.Module))

			buildCtx, buildCancel := context.WithTimeout(context.Background(), hangGuard)
			defer buildCancel()
			buildCmd := exec.CommandContext(buildCtx, "go", "-C", modDir, "build", "-buildvcs=false", "-ldflags=-s -w", "-o", binPath, bin.Pkg)
			buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
			if out, err := buildCmd.CombinedOutput(); err != nil {
				t.Fatalf("build %s (%s %s): %v\n%s", bin.Name, bin.Module, bin.Pkg, err, string(out))
			}

			// Layer A: unconditional pure-Go probe assertions.
			for _, probe := range bin.Probes {
				probe := probe
				t.Run("probe/"+probe.Name, func(t *testing.T) {
					t.Parallel()
					cwd := t.TempDir()
					home := t.TempDir()

					ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
					defer cancel()

					cmd := exec.CommandContext(ctx, binPath, probe.Args...)
					cmd.Dir = cwd
					cmd.Env = []string{
						"HOME=" + home,
						"PATH=" + parentPath,
						"NO_COLOR=1",
						"TERM=dumb",
					}
					var stdout, stderr bytes.Buffer
					cmd.Stdout = &stdout
					cmd.Stderr = &stderr

					err := cmd.Run()
					exitCode := 0
					if err != nil {
						var exitErr *exec.ExitError
						if errors.As(err, &exitErr) {
							exitCode = exitErr.ExitCode()
						} else {
							t.Fatalf("run %s %v: %v (stderr=%q)", bin.Name, probe.Args, err, stderr.String())
						}
					}

					cwdFiles, err := readDirNames(cwd)
					if err != nil {
						t.Fatalf("read isolated cwd: %v", err)
					}
					homeFiles, err := readDirNames(home)
					if err != nil {
						t.Fatalf("read isolated HOME: %v", err)
					}

					if err := checkProbeResult(probe, exitCode, stdout.Bytes(), stderr.Bytes(), cwdFiles, homeFiles); err != nil {
						t.Fatalf("%s probe %q (%v): %v", bin.Name, probe.Name, probe.Args, err)
					}
				})
			}

			// Layer B: goldfish check --level N when goldfish is on PATH.
			if goldfishErr == nil && bin.GoldfishLevel >= 1 {
				t.Run(fmt.Sprintf("goldfish-level-%d", bin.GoldfishLevel), func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
					defer cancel()

					cmd := exec.CommandContext(
						ctx,
						goldfishBin,
						"check",
						binPath,
						"--level", strconv.Itoa(bin.GoldfishLevel),
						"--probes", manifestPath,
						"--output", "json",
					)
					// Preserve parent environment so launcher shims (e.g. ~/.yolo/bin/launch/goldfish)
					// can resolve the real goldfish binary; goldfish isolates HOME and cwd for the target binary.
					cmd.Env = os.Environ()

					var stdout, stderr bytes.Buffer
					cmd.Stdout = &stdout
					cmd.Stderr = &stderr

					runErr := cmd.Run()
					trimmed := bytes.TrimSpace(stdout.Bytes())
					var report goldfishCheckReport
					if len(trimmed) == 0 || json.Unmarshal(trimmed, &report) != nil {
						t.Fatalf("goldfish check returned invalid JSON (err=%v): stdout=%q stderr=%q", runErr, stdout.String(), stderr.String())
					}

					if runErr != nil || !report.OK {
						var failures []string
						for _, f := range report.Findings {
							if !f.OK {
								line := fmt.Sprintf("%s: %s", f.ID, f.Detail)
								if strings.TrimSpace(f.Fix) != "" {
									line += fmt.Sprintf(" (fix: %s)", f.Fix)
								}
								failures = append(failures, line)
							}
						}
						t.Fatalf("goldfish check --level %d failed for %s (runErr=%v, passed=%d, failed=%d):\n  %s",
							bin.GoldfishLevel, bin.Name, runErr, report.Passed, report.Failed, strings.Join(failures, "\n  "))
					}
				})
			}
		})
	}
}

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}
