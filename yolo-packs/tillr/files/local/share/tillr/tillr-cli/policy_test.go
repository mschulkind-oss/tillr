package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/domainpolicy"
)

func writePolicyFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestPolicyCheckJSONZeroConfigDefault(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "policy", "check", "--json", "--dir", repo)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr = %s", code, stderr)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}

	var snap domainpolicy.Snapshot
	if err := json.Unmarshal([]byte(stdout), &snap); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, stdout)
	}
	if snap.RecordVersion != 1 {
		t.Errorf("record_version = %d, want 1", snap.RecordVersion)
	}
	if snap.PackGraph.Origin != "builtin" {
		t.Errorf("pack_graph.origin = %q, want builtin", snap.PackGraph.Origin)
	}
	if snap.PackGraph.Source != domainpolicy.BuiltinScheme+snap.PackGraph.Root {
		t.Errorf("pack_graph.source = %q, want %s", snap.PackGraph.Source, domainpolicy.BuiltinScheme+snap.PackGraph.Root)
	}
	if len(snap.Loops) == 0 {
		t.Errorf("expected compiled loops in default embedded snapshot")
	}
	if len(snap.EscalationHandlers) == 0 {
		t.Errorf("expected escalation handlers in default embedded snapshot")
	}
	if len(snap.StateMachineChecks) == 0 {
		t.Errorf("expected state machine checks in default embedded snapshot")
	}
}

func TestPolicyCheckJSONCustomPack(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	writePolicyFile(t, filepath.Join(repo, "pack.toml"), `
[pack]
name = "chart"
schema = 1
description = "Non-Git chart pack"
`)
	writePolicyFile(t, filepath.Join(repo, "loops", "artifact-review.toml"), `
workflow = "artifact-review"
version = 1

[[steps]]
id = "produce"
kind = "agent"
seat = "build"
access = "write"
`)
	writePolicyFile(t, filepath.Join(repo, "escalation", "default.toml"), `
schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]

[[holds]]
id = "upstream-down"
class = "alarm"
where = "external"
mover = "health hook"
handler_kind = "hook"
handler_id = "hook:health"
sm_state = "held"
`)

	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "policy", "check", "--json", "--dir", repo)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr = %s", code, stderr)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}

	var snap domainpolicy.Snapshot
	if err := json.Unmarshal([]byte(stdout), &snap); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, stdout)
	}
	if snap.RecordVersion != 1 {
		t.Errorf("record_version = %d, want 1", snap.RecordVersion)
	}
	if snap.PackGraph.Root != "chart" {
		t.Errorf("pack_graph.root = %q, want chart", snap.PackGraph.Root)
	}
	if len(snap.Loops) != 1 || snap.Loops[0].Workflow != "artifact-review" {
		t.Errorf("unexpected loops: %+v", snap.Loops)
	}
	if len(snap.EscalationHandlers) != 1 || snap.EscalationHandlers[0].HandlerID != "hook:health" {
		t.Errorf("unexpected handlers: %+v", snap.EscalationHandlers)
	}
	if len(snap.StateMachineChecks) != 1 || snap.StateMachineChecks[0].Status != "ok" {
		t.Errorf("unexpected sm checks: %+v", snap.StateMachineChecks)
	}

	// Verify non-JSON mode also succeeds with exit 0.
	code2, stdout2, stderr2 := runWrapper(t, t.TempDir(), "", "policy", "check", "--dir", repo)
	if code2 != 0 {
		t.Fatalf("non-json exit code = %d, want 0; stderr = %s", code2, stderr2)
	}
	if !strings.Contains(stdout2, "pack=chart") {
		t.Errorf("unexpected non-json stdout: %q", stdout2)
	}
}

func TestPolicyCheckExit2OnInvalidPolicies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantErr string
	}{
		{
			name: "unknown keys",
			setup: func(t *testing.T, dir string) {
				writePolicyFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\nunknown_key = true\n")
			},
			wantErr: "pack.toml",
		},
		{
			name: "duplicate keys",
			setup: func(t *testing.T, dir string) {
				writePolicyFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writePolicyFile(t, filepath.Join(dir, "loops", "a.toml"), "workflow = \"a\"\nworkflow = \"b\"\nversion = 1\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
			},
			wantErr: "loops/a.toml",
		},
		{
			name: "cyclic extends",
			setup: func(t *testing.T, dir string) {
				writePolicyFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writePolicyFile(t, filepath.Join(dir, "loops", "a.toml"), "workflow = \"a\"\nversion = 1\nextends = \"b\"\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
				writePolicyFile(t, filepath.Join(dir, "loops", "b.toml"), "workflow = \"b\"\nversion = 1\nextends = \"a\"\n[[steps]]\nid = \"s2\"\nkind = \"agent\"\n")
			},
			wantErr: "cyclic extends",
		},
		{
			name: "dangling handler ID (empty)",
			setup: func(t *testing.T, dir string) {
				writePolicyFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writePolicyFile(t, filepath.Join(dir, "escalation", "default.toml"), "schema = 1\ndomain = \"chart\"\n[ladder.default]\nrungs = [\"worker\", \"owner\"]\ndirect_to_owner = [\"access\", \"owner\"]\n[[holds]]\nid = \"h1\"\nclass = \"alarm\"\nwhere = \"external\"\nmover = \"hook\"\nhandler_kind = \"hook\"\nhandler_id = \"\"\nsm_state = \"held\"\n")
			},
			wantErr: "handler_id must be non-empty",
		},
		{
			name: "dangling handler ID (unknown rung)",
			setup: func(t *testing.T, dir string) {
				writePolicyFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writePolicyFile(t, filepath.Join(dir, "escalation", "default.toml"), "schema = 1\ndomain = \"chart\"\n[ladder.default]\nrungs = [\"worker\", \"owner\"]\ndirect_to_owner = [\"access\", \"owner\"]\n[[holds]]\nid = \"h1\"\nclass = \"alarm\"\nwhere = \"queue\"\nmover = \"whale\"\nhandler_kind = \"rung\"\nhandler_id = \"rung:nonexistent\"\nsm_state = \"held\"\n")
			},
			wantErr: "closed 7-value HandlerKinds",
		},
		{
			name: "missing lockfile SHAs",
			setup: func(t *testing.T, dir string) {
				writePolicyFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n\n[imports.org]\nsource = \"https://example.com/pack.git\"\nversion = \"sha:9f2c8b4e1a7d3c6e5b0a8f1d2e3c4b5a6d7e8f9a\"\n")
				writePolicyFile(t, filepath.Join(dir, "packs.lock"), "schema = 1\n[[entries]]\nbinding = \"org\"\nsource = \"https://example.com/pack.git\"\nresolved_sha = \"\"\n")
			},
			wantErr: "invalid resolved_sha",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			tc.setup(t, repo)
			code, stdout, stderr := runWrapper(t, t.TempDir(), "", "policy", "check", "--json", "--dir", repo)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2; stdout=%q stderr=%q", code, stdout, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty on error", stdout)
			}
			if !strings.Contains(stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want substring %q", stderr, tc.wantErr)
			}
		})
	}
}

func TestPolicyUsageAndHelp(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "policy", "--help")
	if code != 0 || !strings.Contains(stdout, "check") || stderr != "" {
		t.Fatalf("policy --help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runWrapper(t, t.TempDir(), "", "policy")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "check") {
		t.Fatalf("policy (no face): code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runWrapper(t, t.TempDir(), "", "policy", "bogus")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "bogus") {
		t.Fatalf("policy bogus: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
