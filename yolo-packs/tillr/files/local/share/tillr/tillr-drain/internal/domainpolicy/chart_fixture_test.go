package domainpolicy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	tillrpolicy "github.com/mschulkind-oss/tillr/domainpolicy"
)

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestChartFixtureNonGitPolicyAndHolder(t *testing.T) {
	root := t.TempDir()
	if _, err := os.Stat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no .git directory in %s, stat err=%v", root, err)
	}

	writeFixtureFile(t, filepath.Join(root, "pack.toml"), `[pack]
name = "chart"
schema = 1
description = "Minimal non-Git chart fixture pack"
`)
	writeFixtureFile(t, filepath.Join(root, "loops", "chart-review.toml"), `workflow = "chart-review"
version = 1

[[steps]]
id = "review"
kind = "agent"
seat = "review"
access = "read_only"
`)
	writeFixtureFile(t, filepath.Join(root, "escalation", "chart.toml"), `schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]

[[holds]]
id = "chart-hold"
class = "alarm"
where = "external"
mover = "hook"
handler_kind = "hook"
handler_id = "hook:chart-health"
sm_state = "held"
`)

	ep, err := Compile(root)
	if err != nil {
		t.Fatalf("Compile(%s): %v", root, err)
	}
	raw, err := ep.SnapshotJSON()
	if err != nil {
		t.Fatalf("SnapshotJSON: %v", err)
	}
	var snap tillrpolicy.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.RecordVersion != tillrpolicy.RecordVersion {
		t.Fatalf("record_version = %d, want %d", snap.RecordVersion, tillrpolicy.RecordVersion)
	}
	if snap.PackGraph.Root != "chart" || snap.PackGraph.Origin != "repository" {
		t.Fatalf("pack_graph = %+v, want root=chart origin=repository", snap.PackGraph)
	}
	if len(snap.Loops) != 1 || snap.Loops[0].Workflow != "chart-review" {
		t.Fatalf("loops = %+v, want 1 chart-review loop", snap.Loops)
	}
	if len(snap.EscalationHandlers) != 1 || snap.EscalationHandlers[0].ID != "chart-hold" || snap.EscalationHandlers[0].HandlerID != "hook:chart-health" {
		t.Fatalf("escalation_handlers = %+v, want chart-hold -> hook:chart-health", snap.EscalationHandlers)
	}
	if len(snap.StateMachineChecks) == 0 {
		t.Fatalf("expected non-empty state_machine_checks")
	}

	h := NewHolder(ep)
	passPolicy := h.BeginPass()
	if passPolicy == nil || passPolicy.Snapshot().PackGraph.Root != "chart" {
		t.Fatalf("Holder pass policy = %+v, want chart", passPolicy)
	}
	h.EndPass()
}

func TestDefaultGitLandingFallbackPolicy(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"pack.toml", "loops", "escalation"} {
		if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no %s in zero-config fixture %s, stat err=%v", rel, root, err)
		}
	}

	ep, err := Compile(root)
	if err != nil {
		t.Fatalf("Compile(%s): %v", root, err)
	}
	raw, err := ep.SnapshotJSON()
	if err != nil {
		t.Fatalf("SnapshotJSON: %v", err)
	}
	var snap tillrpolicy.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.RecordVersion != tillrpolicy.RecordVersion {
		t.Fatalf("record_version = %d, want %d", snap.RecordVersion, tillrpolicy.RecordVersion)
	}
	if snap.PackGraph.Root != definition.GitLeanName || snap.PackGraph.Origin != "builtin" {
		t.Fatalf("pack_graph = %+v, want root=%s origin=builtin", snap.PackGraph, definition.GitLeanName)
	}
	if len(snap.Loops) == 0 || len(snap.EscalationHandlers) == 0 || len(snap.StateMachineChecks) == 0 {
		t.Fatalf("expected non-empty builtin loops/handlers/sm_checks, got loops=%d handlers=%d sm=%d", len(snap.Loops), len(snap.EscalationHandlers), len(snap.StateMachineChecks))
	}
}
