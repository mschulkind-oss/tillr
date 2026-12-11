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

func invokeSplit(t *testing.T, args ...string) (int, []byte, []byte) {
	t.Helper()
	cmd := exec.Command(drainBin(t), args...)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), stdout.Bytes(), stderr.Bytes()
	}
	if err != nil {
		t.Fatalf("running %v failed: %v", args, err)
	}
	return 0, stdout.Bytes(), stderr.Bytes()
}

func writePrecommitHook(t *testing.T, root, content string) {
	t.Helper()
	hookPath := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hookPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(hookPath), err)
	}
	if err := os.WriteFile(hookPath, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", hookPath, err)
	}
}

func TestLoopCheckPrecommitHookWarning(t *testing.T) {
	cases := []struct {
		name        string
		hook        *string
		wantWarning bool
	}{
		{
			name:        "missing hook",
			hook:        nil,
			wantWarning: false,
		},
		{
			name:        "non-matching hook",
			hook:        strPtr("#!/bin/sh\njust format --check\n"),
			wantWarning: false,
		},
		{
			name:        "commented go test all",
			hook:        strPtr("#!/bin/sh\n# go test ./...\necho ok\n"),
			wantWarning: false,
		},
		{
			name:        "targeted go test",
			hook:        strPtr("#!/bin/sh\ngo test ./drain\n"),
			wantWarning: false,
		},
		{
			name:        "TILLR_SHIM_DIR guarded",
			hook:        strPtr("#!/bin/sh\nif [ -z \"${TILLR_SHIM_DIR:-}\" ]; then\n  go test ./...\nfi\n"),
			wantWarning: false,
		},
		{
			name:        "unguarded go test all",
			hook:        strPtr("#!/bin/sh\ngo test ./...\n"),
			wantWarning: true,
		},
		{
			name:        "unguarded go test race all",
			hook:        strPtr("#!/bin/sh\ngo test -race ./...\n"),
			wantWarning: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
			if tc.hook != nil {
				writePrecommitHook(t, root, *tc.hook)
			}

			code, stdout, stderr := invokeSplit(t,
				"loop", "--check", "--json",
				"--root", root,
				"--store", storePath,
				"--item-bin", itemStub,
				"--brief-template", filepath.Join(root, "brief.md"),
			)
			if code != 0 {
				t.Fatalf("loop --check --json exited %d, want 0; stderr=%s", code, stderr)
			}

			var parsed struct {
				SchemaMigrationRequired bool `json:"schema_migration_required"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(stdout), &parsed); err != nil {
				t.Fatalf("stdout is not valid JSON (%v): %q", err, stdout)
			}

			errText := string(stderr)
			hasPrecommit := strings.Contains(errText, ".git/hooks/pre-commit")
			hasShimDir := strings.Contains(errText, "TILLR_SHIM_DIR")
			if tc.wantWarning {
				if !hasPrecommit || !hasShimDir {
					t.Fatalf("expected stderr warning naming .git/hooks/pre-commit and TILLR_SHIM_DIR, got: %q", errText)
				}
			} else {
				if hasPrecommit || hasShimDir {
					t.Fatalf("expected no pre-commit warning on stderr, got: %q", errText)
				}
			}
		})
	}
}

func strPtr(s string) *string {
	return &s
}
