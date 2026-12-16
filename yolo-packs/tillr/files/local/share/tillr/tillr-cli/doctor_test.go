package main_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

var (
	doctorStoreOnce  sync.Once
	doctorStoreBytes []byte
	doctorStoreErr   error
)

func seedDoctorStore(t *testing.T, storePath string) {
	t.Helper()
	doctorStoreOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-doctor-store-*")
		if err != nil {
			doctorStoreErr = err
			return
		}
		defer os.RemoveAll(dir)
		p := filepath.Join(dir, "state.db")
		s, err := store.Open(context.Background(), p, true)
		if err != nil {
			doctorStoreErr = err
			return
		}
		if err := s.Close(); err != nil {
			doctorStoreErr = err
			return
		}
		tmplDB, err := sql.Open("sqlite", "file:"+p)
		if err != nil {
			doctorStoreErr = err
			return
		}
		_, ckptErr := tmplDB.Exec(`PRAGMA journal_mode=DELETE`)
		_ = tmplDB.Close()
		if ckptErr != nil {
			doctorStoreErr = ckptErr
			return
		}
		doctorStoreBytes, doctorStoreErr = os.ReadFile(p)
	})
	if doctorStoreErr != nil {
		t.Fatalf("seed doctor store template: %v", doctorStoreErr)
	}
	if err := os.WriteFile(storePath, doctorStoreBytes, 0o644); err != nil {
		t.Fatal(err)
	}
}

func buildDoctorFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(root, ".tillr", "state.db")
	seedDoctorStore(t, storePath)

	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[lanes]\nexpress = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	adapterDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(adapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	adapterPath := filepath.Join(adapterDir, "run-fixture")
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	policyDir := filepath.Join(root, "config", "tillr")
	if err := os.MkdirAll(policyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	policyBody := fmt.Sprintf(`{
  "default_backend": "fixture",
  "seats": {"build": "fixture"},
  "backends": {
    "fixture": {
      "adapter": "bin/run-fixture",
      "model": "example/model"
    }
  }
}`)
	if err := os.WriteFile(filepath.Join(policyDir, "backend-policy.json"), []byte(policyBody), 0o644); err != nil {
		t.Fatal(err)
	}

	wfDir := filepath.Join(policyDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "planned-build@v1.json"), []byte(`{"id":"planned-build@v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	rulesDir := filepath.Join(policyDir, "watch")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ruleTOML := `[[rule]]
id = "test-rule"
scope = "core"
severity = "warning"

[rule.reads]
events = ["fixture.seed"]

[rule.when]
group_by = "item_id"
pattern = "predicate_match"
window = "1h"

[rule.guidance]
summary = "The drain recorded a fault for {{subject}}."
check = ["Run tillr drain why {{subject}}."]
do = ["Read the fault detail."]

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	if err := os.WriteFile(filepath.Join(rulesDir, "rule.toml"), []byte(ruleTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	checkJSON := `{"id":"go-test","label":"go test","command":["go","test","./..."],"scope":"tree","tier":"fast"}`
	if err := os.WriteFile(filepath.Join(checksDir, "go-test.json"), []byte(checkJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	briefPath := filepath.Join(root, "brief-template.md")
	if err := os.WriteFile(briefPath, []byte("# Brief\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	return root
}

func doctorLines(t *testing.T, stdout string) []string {
	t.Helper()
	trimmed := strings.TrimSuffix(stdout, "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func TestDoctorPassesCompleteFixture(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	briefPath := filepath.Join(root, "brief-template.md")

	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", briefPath)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	lines := doctorLines(t, stdout)
	if len(lines) != 10 {
		t.Fatalf("got %d lines, want 10:\n%s", len(lines), stdout)
	}
	wantOrder := []string{"store", "settings", "policy", "brief-template", "charter", "default-workflow", "review-rules", "watch-rules", "gate-checks"}
	for i, name := range wantOrder {
		if !strings.HasPrefix(lines[i], "ok   "+name+":") {
			t.Errorf("line %d = %q, want prefix %q", i, lines[i], "ok   "+name+":")
		}
	}
	warning := lines[len(lines)-1]
	for _, want := range []string{"WARN gate-policy:", "before-merge", "green", `landing_strategy: "after-merge"`, "auto_revert: true", `lane_base: "tip"`, "120 minutes / 30 commits", "multi-lane throughput"} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q does not contain %q", warning, want)
		}
	}
}

func copyDoctorDir(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			copyDoctorDir(t, srcPath, dstPath)
			continue
		}
		raw, err := os.ReadFile(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dstPath, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDoctorCharterValidation(t *testing.T) {
	t.Parallel()

	t.Run("git-lean name passes", func(t *testing.T) {
		root := buildDoctorFixture(t)
		charterSrc := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean")
		charterDst := filepath.Join(root, "config", "tillr", "charters", "git-lean")
		copyDoctorDir(t, charterSrc, charterDst)
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\nname = \"git-lean\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "ok   charter:") || !strings.Contains(stdout, "git-lean") {
			t.Fatalf("charter check did not pass cleanly:\n%s", stdout)
		}
	})

	t.Run("missing charter directory reports path", func(t *testing.T) {
		root := buildDoctorFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("charter = \"missing-charter\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL charter:") || !strings.Contains(stdout, "config/tillr/charters/missing-charter") {
			t.Fatalf("missing charter diagnostic is not actionable:\n%s", stdout)
		}
	})

	t.Run("malformed workflow reports workflow path", func(t *testing.T) {
		root := buildDoctorFixture(t)
		charterSrc := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean")
		charterDst := filepath.Join(root, "config", "tillr", "charters", "git-lean")
		copyDoctorDir(t, charterSrc, charterDst)
		badWorkflow := filepath.Join(charterDst, "workflows", "single-worker@v1.json")
		if err := os.WriteFile(badWorkflow, []byte(`{"name":"bad"`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\npath = \"config/tillr/charters/git-lean\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL charter:") || !strings.Contains(stdout, badWorkflow) || !strings.Contains(stdout, "invalid json") {
			t.Fatalf("malformed workflow diagnostic is not actionable:\n%s", stdout)
		}
	})

	t.Run("malformed definition reports invalid definition", func(t *testing.T) {
		root := buildDoctorFixture(t)
		charterSrc := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean")
		charterDst := filepath.Join(root, "config", "tillr", "charters", "git-lean")
		copyDoctorDir(t, charterSrc, charterDst)
		badDefinition := filepath.Join(charterDst, "definition.json")
		if err := os.WriteFile(badDefinition, []byte(`{"name":`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\npath = \"config/tillr/charters/git-lean\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL charter:") || !strings.Contains(stdout, badDefinition) || !strings.Contains(stdout, "invalid definition") {
			t.Fatalf("malformed definition diagnostic is not actionable:\n%s", stdout)
		}
	})

	t.Run("explicit workflows_dir valid relative to root", func(t *testing.T) {
		root := buildDoctorFixture(t)
		charterSrc := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean")
		charterDst := filepath.Join(root, "config", "tillr", "charters", "git-lean")
		copyDoctorDir(t, charterSrc, charterDst)
		customDir := filepath.Join(root, "custom-workflows")
		copyDoctorDir(t, filepath.Join(charterDst, "workflows"), customDir)
		if err := os.RemoveAll(filepath.Join(charterDst, "workflows")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\npath = \"config/tillr/charters/git-lean\"\nworkflows = \"custom-workflows\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "ok   charter:") {
			t.Fatalf("explicit workflows_dir did not pass cleanly:\n%s", stdout)
		}
	})

	t.Run("configured workflows directory with no JSON fails", func(t *testing.T) {
		root := buildDoctorFixture(t)
		charterSrc := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean")
		charterDst := filepath.Join(root, "config", "tillr", "charters", "git-lean")
		copyDoctorDir(t, charterSrc, charterDst)
		emptyDir := filepath.Join(root, "empty-workflows")
		if err := os.MkdirAll(emptyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(emptyDir, "notes.txt"), []byte("not a workflow"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\npath = \"config/tillr/charters/git-lean\"\nworkflows = \"empty-workflows\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL charter:") || !strings.Contains(stdout, emptyDir) || !strings.Contains(stdout, "no JSON workflow definitions") {
			t.Fatalf("empty workflows diagnostic is not actionable:\n%s", stdout)
		}
	})

	t.Run("explicit workflows_dir missing relative to root", func(t *testing.T) {
		root := buildDoctorFixture(t)
		charterSrc := filepath.Join("..", "..", "config", "tillr", "charters", "git-lean")
		charterDst := filepath.Join(root, "config", "tillr", "charters", "git-lean")
		copyDoctorDir(t, charterSrc, charterDst)
		missingDir := filepath.Join(root, "missing-workflows")
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\npath = \"config/tillr/charters/git-lean\"\nworkflows_dir = \"missing-workflows\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL charter:") || !strings.Contains(stdout, missingDir) {
			t.Fatalf("missing workflows_dir diagnostic is not actionable:\n%s", stdout)
		}
	})

	t.Run("standalone workflows_dir fails charter", func(t *testing.T) {
		root := buildDoctorFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[charter]\nworkflows_dir = \"custom-workflows\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\n%s", code, stdout)
		}
		if !strings.Contains(stdout, "FAIL charter:") || !strings.Contains(stdout, "name or path") || !strings.Contains(stdout, "[charter] workflows") {
			t.Fatalf("standalone workflows_dir diagnostic is not actionable:\n%s", stdout)
		}
	})

	t.Run("no custom charter stays green", func(t *testing.T) {
		root := buildDoctorFixture(t)
		code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "ok   charter: no custom charter configured") {
			t.Fatalf("no-custom charter check was not green:\n%s", stdout)
		}
	})
}

func TestDoctorOmitsGatePolicyWarningWhenConfigured(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	gatePolicyPath := filepath.Join(root, "config", "tillr", "gate-policy.json")
	if err := os.WriteFile(gatePolicyPath, []byte(`{"landing_strategy":"after-merge"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if strings.Contains(stdout, "WARN gate-policy:") {
		t.Errorf("configured gate policy still produced warning:\n%s", stdout)
	}
}

func TestDoctorHelpAndUsage(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--help")
	if code != 0 {
		t.Fatalf("--help exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "Usage: tillr doctor") {
		t.Errorf("--help stdout = %q, want Usage: tillr doctor", stdout)
	}

	code, stdout, stderr = runWrapper(t, t.TempDir(), "", "doctor", "--unknown-flag")
	if code != 2 {
		t.Errorf("unknown flag exit code = %d, want 2", code)
	}
	if stdout != "" || stderr == "" {
		t.Errorf("unknown flag stdout=%q stderr=%q", stdout, stderr)
	}

	code, stdout, stderr = runWrapper(t, t.TempDir(), "", "doctor", "extra-arg")
	if code != 2 {
		t.Errorf("extra arg exit code = %d, want 2", code)
	}
	if stdout != "" || stderr == "" {
		t.Errorf("extra arg stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestDoctorReadOnlyOnEmptyDir(t *testing.T) {
	t.Parallel()
	emptyDir := t.TempDir()
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", emptyDir)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	lines := doctorLines(t, stdout)
	if len(lines) != 9 {
		t.Fatalf("got %d lines, want 9:\n%s", len(lines), stdout)
	}
	entries, err := os.ReadDir(emptyDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("doctor modified emptyDir: found %v", entries)
	}
}

func TestDoctorFailingChecks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		mutate   func(t *testing.T, root string) []string
		wantName string
		wantFix  string
	}{
		{
			name: "missing store",
			mutate: func(t *testing.T, root string) []string {
				if err := os.Remove(filepath.Join(root, ".tillr", "state.db")); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "store",
			wantFix:  "tillr store init --store",
		},
		{
			name: "malformed settings",
			mutate: func(t *testing.T, root string) []string {
				if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("not = [valid\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "settings",
			wantFix:  ".tillr.toml",
		},
		{
			name: "missing policy",
			mutate: func(t *testing.T, root string) []string {
				if err := os.Remove(filepath.Join(root, "config", "tillr", "backend-policy.json")); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "policy",
			wantFix:  "--policy",
		},
		{
			name: "missing adapter",
			mutate: func(t *testing.T, root string) []string {
				if err := os.Remove(filepath.Join(root, "bin", "run-fixture")); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "policy",
			wantFix:  "bin/run-fixture",
		},
		{
			name: "policy omits a seat the seat catalog declares",
			mutate: func(t *testing.T, root string) []string {
				catalog := `{"read_only_seats":[],"seat_purposes":{"build":"Build it.","review":"Review it."}}`
				if err := os.WriteFile(filepath.Join(root, "config", "tillr", "seats.json"), []byte(catalog), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "policy",
			wantFix:  "backend-policy.json",
		},
		{
			name: "non-executable adapter",
			mutate: func(t *testing.T, root string) []string {
				if err := os.Chmod(filepath.Join(root, "bin", "run-fixture"), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "policy",
			wantFix:  "chmod +x bin/run-fixture",
		},
		{
			name: "missing brief template",
			mutate: func(t *testing.T, root string) []string {
				return []string{"--brief-template", filepath.Join(root, "missing-brief.md")}
			},
			wantName: "brief-template",
			wantFix:  "--brief-template",
		},
		{
			name: "missing default workflow",
			mutate: func(t *testing.T, root string) []string {
				if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[workflows.default]\nbuild = \"missing-wf@v1\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "default-workflow",
			wantFix:  "config/tillr/workflows/missing-wf@v1.json",
		},
		{
			name: "watch rules path is a file",
			mutate: func(t *testing.T, root string) []string {
				p := filepath.Join(root, "config", "tillr", "watch")
				if err := os.RemoveAll(p); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("not a dir\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "watch-rules",
			wantFix:  "config/tillr/watch",
		},
		{
			name: "invalid watch rule",
			mutate: func(t *testing.T, root string) []string {
				if err := os.WriteFile(filepath.Join(root, "config", "tillr", "watch", "bad.toml"), []byte("not = [valid\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "watch-rules",
			wantFix:  "bad.toml",
		},
		{
			name: "missing gate checks",
			mutate: func(t *testing.T, root string) []string {
				if err := os.RemoveAll(filepath.Join(root, "tools", "gate", "checks")); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "gate-checks",
			wantFix:  "[gate] checks_dir",
		},
		{
			name: "empty gate checks",
			mutate: func(t *testing.T, root string) []string {
				if err := os.Remove(filepath.Join(root, "tools", "gate", "checks", "go-test.json")); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "gate-checks",
			wantFix:  "tools/gate/checks",
		},
		{
			name: "malformed gate check",
			mutate: func(t *testing.T, root string) []string {
				if err := os.WriteFile(filepath.Join(root, "tools", "gate", "checks", "go-test.json"), []byte(`{"id":"only-id"}`), 0o644); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantName: "gate-checks",
			wantFix:  "go-test.json",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := buildDoctorFixture(t)
			extraArgs := tc.mutate(t, root)
			args := []string{"doctor", "--root", root}
			hasBrief := false
			for _, a := range extraArgs {
				if a == "--brief-template" {
					hasBrief = true
				}
			}
			if !hasBrief {
				args = append(args, "--brief-template", filepath.Join(root, "brief-template.md"))
			}
			args = append(args, extraArgs...)

			code, stdout, _ := runWrapper(t, t.TempDir(), "", args...)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1\nstdout:\n%s", code, stdout)
			}
			lines := doctorLines(t, stdout)
			if len(lines) != 10 {
				t.Fatalf("got %d lines, want 10:\n%s", len(lines), stdout)
			}
			var found string
			for _, line := range lines {
				if strings.HasPrefix(line, "FAIL "+tc.wantName+":") {
					found = line
					break
				}
			}
			if found == "" {
				t.Fatalf("no FAIL line for %q in:\n%s", tc.wantName, stdout)
			}
			if !strings.Contains(found, tc.wantFix) {
				t.Errorf("FAIL line %q does not contain %q", found, tc.wantFix)
			}
		})
	}
}

func TestDoctorAcceptsProducerWatchRules(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	ruleTOML := `[[rule]]
id = "drain-backend-closed"
scope = "core"
severity = "warning"

[rule.reads]
events = ["drain.backend-outcome"]

[rule.when]
group_by = "object_id"
pattern = "predicate_match"
window = "1h"

[rule.guidance]
summary = "Backend {{subject}} closed."
check = ["Run tillr drain status."]
do = ["Inspect backend health."]

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "watch", "drain-backend-closed.toml"), []byte(ruleTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runWrapper(t, t.TempDir(), "",
		"doctor", "--root", root, "--brief-template", filepath.Join(root, "brief-template.md"))
	if code != 0 {
		t.Fatalf("exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	lines := doctorLines(t, stdout)
	if len(lines) != 10 {
		t.Fatalf("got %d lines, want 10:\n%s", len(lines), stdout)
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "ok   ") && !strings.HasPrefix(line, "WARN gate-policy:") {
			t.Errorf("expected ok or warning line, got: %q", line)
		}
	}

	// Also verify the repository's own shipped watch rules directory passes.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runWrapper(t, t.TempDir(), "",
		"doctor", "--root", root,
		"--brief-template", filepath.Join(root, "brief-template.md"),
		"--rules", filepath.Join(repoRoot, "tools", "tillr-watch", "rules"))
	if code != 0 {
		t.Fatalf("shipped watch rules exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

func TestDoctorReviewValidatesRulebooksAndScope(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	briefPath := filepath.Join(root, "brief-template.md")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[review]\nin_scope = [\"tools/\"]\ncompliance_dir = \"policy\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "policy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	good := "id = \"repo-pack\"\nsummary = \"Pack rules.\"\ninclude = [\"yolo-packs/**\"]\nsources = [\"AGENTS.md\"]\n"
	if err := os.WriteFile(filepath.Join(root, "policy", "pack.toml"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", briefPath)
	if code != 0 || !strings.Contains(stdout, "ok   review-rules: 3 rulebook(s), 1 from policy") {
		t.Fatalf("good rulebook: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	bad := strings.Replace(good, "AGENTS.md", "MISSING.md", 1)
	if err := os.WriteFile(filepath.Join(root, "policy", "pack.toml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", briefPath)
	if code == 0 || !strings.Contains(stdout, "FAIL review-rules:") || !strings.Contains(stdout, "MISSING.md") {
		t.Fatalf("missing source: code=%d stdout=%q", code, stdout)
	}
}

func TestDoctorReviewRefusesInvalidScope(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	briefPath := filepath.Join(root, "brief-template.md")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[review]\nin_scope = [\"../outside\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", briefPath)
	if code == 0 || !strings.Contains(stdout, "FAIL settings:") || !strings.Contains(stdout, "review.in_scope") || !strings.Contains(stdout, "FAIL review-rules:") {
		t.Fatalf("code=%d stdout=%q", code, stdout)
	}
}

func TestDoctorMissingWatchRulesUsesShippedDefaults(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	briefPath := filepath.Join(root, "brief-template.md")
	if err := os.RemoveAll(filepath.Join(root, "config", "tillr", "watch")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", briefPath)
	if code != 0 || !strings.Contains(stdout, "ok   watch-rules:") || !strings.Contains(stdout, "not present; using shipped rules only") {
		t.Fatalf("missing watch rules: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestDoctorMissingGateChecksFixHint(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	briefPath := filepath.Join(root, "brief-template.md")
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.RemoveAll(checksDir); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "doctor", "--root", root, "--brief-template", briefPath)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	var gateLine string
	for _, line := range doctorLines(t, stdout) {
		if strings.HasPrefix(line, "FAIL gate-checks:") {
			gateLine = line
			break
		}
	}
	if gateLine == "" {
		t.Fatalf("no FAIL gate-checks line in:\n%s", stdout)
	}
	_, fixPart, ok := strings.Cut(gateLine, "— fix: ")
	if !ok {
		t.Fatalf("gate-checks line missing fix separator: %q", gateLine)
	}
	for _, want := range []string{"create " + checksDir, "[gate] checks_dir", ".tillr.toml", "--checks"} {
		if !strings.Contains(fixPart, want) {
			t.Errorf("fix hint %q missing %q", fixPart, want)
		}
	}
}
