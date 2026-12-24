package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/domainpolicy"
	"github.com/mschulkind-oss/tillr/store"
)

func runCLICmd(t *testing.T, bin string, args ...string) (int, []byte) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, out
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), out
	}
	t.Fatalf("exec %s %v: %v\n%s", bin, args, err, out)
	return -1, nil
}

func TestChartFixtureDrainEndToEndNonGit(t *testing.T) {
	root := t.TempDir()
	if _, err := os.Stat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no .git directory in %s, stat err=%v", root, err)
	}

	scratchDir := t.TempDir()
	storePath := filepath.Join(scratchDir, "state.db")
	itemStub := filepath.Join(scratchDir, "tillr-item")
	hookProg := filepath.Join(scratchDir, "hook")
	policyPath := filepath.Join(scratchDir, "policy.json")
	laneRoot := filepath.Join(scratchDir, "lanes")

	if err := os.WriteFile(itemStub, []byte("#!/bin/sh\nif [ \"$*\" = 'state --help' ]; then\n  echo '--store --item --state --now --reason --by --resolves-via --require-verdicts'\n  exit 0\nfi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hookProg, []byte("#!/bin/sh\nif [ \"${1:-}\" = describe ]; then\n  printf '{\"hooks\":{\"complete-item\":[\"--item\",\"--run\",\"--store\",\"--root\",\"--artifact-dir\"]}}\\n'\n  exit 0\nfi\nprintf '{\"complete\":true,\"state\":\"published\",\"reason\":\"ok\"}\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeLoopPolicyFile(t, filepath.Join(root, "config", "tillr", "commands.json"), `{"step":{"argv":["`+hookProg+`"],"flags":{}}}`)
	writeLoopPolicyFile(t, filepath.Join(root, "config", "tillr", "workflows", "cmd@v1.json"), `{"name":"cmd","version":1,"stages":[{"id":"run","kind":"command","command_ref":"step","access":"read_only"}],"edges":[]}`)
	writeLoopPolicyFile(t, filepath.Join(root, "brief.md"), "{{.ItemID}}\n")
	writeLoopPolicyFile(t, policyPath, `{"default_backend":"fixture","preference":["fixture"],"max_failovers":1,"backends":{"fixture":{"adapter":"/bin/true","model":"fixture-model","effort":"low","timeout_seconds":60}}}`)

	// Custom charter definition.json file in the chart fixture pack, loaded into the store.
	charterPath := filepath.Join(root, "charter", "definition.json")
	defJSON := `{"definition":"chart-charter","version":1,"states":["queued","blocked","closed","published"],"ready":"queued","blocked":"blocked","closed":"closed","finished":["published","closed"],"transitions":[{"from":"queued","to":"published"}],"prerequisites":[],"completes":"hook","brief_template":"brief.md","hooks":{"argv":["` + hookProg + `"],"names":["complete-item"]}}`
	writeLoopPolicyFile(t, charterPath, defJSON)

	rawCharter, err := os.ReadFile(charterPath)
	if err != nil {
		t.Fatalf("read %s: %v", charterPath, err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, rawCharter); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// Custom chart pack manifest, TOML review loop, and TOML escalation ladder.
	writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), `[pack]
name = "chart"
schema = 1
description = "Minimal non-Git chart fixture pack"
`)
	writeLoopPolicyFile(t, filepath.Join(root, "loops", "chart-review.toml"), `workflow = "chart-review"
version = 1

[[steps]]
id = "review"
kind = "agent"
seat = "review"
access = "read_only"
`)
	writeLoopPolicyFile(t, filepath.Join(root, "escalation", "chart.toml"), `schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "owner"]
direct_to_owner = ["access", "owner"]

[[holds]]
id = "chart-hold"
class = "alarm"
where = "external"
mover = "recover trunk"
handler_kind = "drain"
handler_id = "drain:proveTrunkOrFileFixer"
sm_state = "held"
`)

	// 1. tillr policy check --json --dir <root> exits 0 and emits the compiled chart snapshot.
	tillrBin := siblingBinaries["cli"].Path(t)
	code, out := runCLICmd(t, tillrBin, "policy", "check", "--json", "--dir", root)
	if code != 0 {
		t.Fatalf("tillr policy check --json exited %d, want 0:\n%s", code, out)
	}
	var snap domainpolicy.Snapshot
	if err := json.Unmarshal(out, &snap); err != nil {
		t.Fatalf("unmarshal tillr policy check --json: %v\n%s", err, out)
	}
	if snap.RecordVersion != domainpolicy.RecordVersion {
		t.Fatalf("record_version = %d, want %d", snap.RecordVersion, domainpolicy.RecordVersion)
	}
	if snap.PackGraph.Root != "chart" || snap.PackGraph.Origin != "repository" {
		t.Fatalf("pack_graph = %+v, want root=chart origin=repository", snap.PackGraph)
	}
	if len(snap.Loops) != 1 || snap.Loops[0].Workflow != "chart-review" {
		t.Fatalf("loops = %+v, want 1 chart-review loop", snap.Loops)
	}
	if len(snap.EscalationHandlers) != 1 || snap.EscalationHandlers[0].ID != "chart-hold" || snap.EscalationHandlers[0].HandlerID != "drain:proveTrunkOrFileFixer" {
		t.Fatalf("escalation_handlers = %+v, want chart-hold -> drain:proveTrunkOrFileFixer", snap.EscalationHandlers)
	}
	if len(snap.StateMachineChecks) == 0 {
		t.Fatalf("expected non-empty state_machine_checks")
	}

	// 2. tillr-drain loop --check exits 0 with no .git directory present.
	code, out = invoke(t, "loop", "--check", "--root", root, "--store", storePath, "--item-bin", itemStub, "--brief-template", filepath.Join(root, "brief.md"))
	if code != 0 {
		t.Fatalf("tillr-drain loop --check exited %d, want 0:\n%s", code, out)
	}

	// 3. tillr-drain loop --exit-when-drained executes a full drain pass with no .git directory present.
	code, out = invoke(t, "loop",
		"--root", root,
		"--store", storePath,
		"--policy", policyPath,
		"--lane-root", laneRoot,
		"--item-bin", itemStub,
		"--brief-template", filepath.Join(root, "brief.md"),
		"--gate", "/bin/true",
		"--land", "/bin/true",
		"--verdict", "/bin/true",
		"--rolling=",
		"--exit-when-drained",
	)
	if code != 0 {
		t.Fatalf("tillr-drain loop --exit-when-drained exited %d, want 0:\n%s", code, out)
	}
}

func TestDefaultGitLandingFallbackDrainCheck(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	for _, rel := range []string{"pack.toml", "loops", "escalation"} {
		if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no %s in zero-config fixture %s, stat err=%v", rel, root, err)
		}
	}

	// 1. tillr policy check --json --dir <root> exits 0 using embedded builtin default pack.
	tillrBin := siblingBinaries["cli"].Path(t)
	code, out := runCLICmd(t, tillrBin, "policy", "check", "--json", "--dir", root)
	if code != 0 {
		t.Fatalf("tillr policy check --json exited %d, want 0:\n%s", code, out)
	}
	var snap domainpolicy.Snapshot
	if err := json.Unmarshal(out, &snap); err != nil {
		t.Fatalf("unmarshal tillr policy check --json: %v\n%s", err, out)
	}
	if snap.RecordVersion != domainpolicy.RecordVersion {
		t.Fatalf("record_version = %d, want %d", snap.RecordVersion, domainpolicy.RecordVersion)
	}
	if snap.PackGraph.Root != definition.GitLeanName || snap.PackGraph.Origin != "builtin" {
		t.Fatalf("pack_graph = %+v, want root=%s origin=builtin", snap.PackGraph, definition.GitLeanName)
	}

	// 2. tillr-drain loop --check exits 0 with zero migration required.
	code, out = invoke(t, "loop", "--check", "--root", root, "--store", storePath, "--item-bin", itemStub, "--brief-template", filepath.Join(root, "brief.md"))
	if code != 0 {
		t.Fatalf("tillr-drain loop --check zero-config exited %d, want 0:\n%s", code, out)
	}
}
