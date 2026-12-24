package domainpolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecodeStrictTOML(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		raw     string
		wantErr bool
		wantSub string
	}{
		{
			name:    "valid pack manifest",
			path:    "repo/pack.toml",
			raw:     "[pack]\nname = \"chart\"\nschema = 1\n",
			wantErr: false,
		},
		{
			name:    "unknown key rejected with file path",
			path:    "repo/pack.toml",
			raw:     "[pack]\nname = \"chart\"\nschema = 1\nunknown_field = true\n",
			wantErr: true,
			wantSub: "repo/pack.toml:",
		},
		{
			name:    "duplicate key rejected with file path",
			path:    "repo/loops/review.toml",
			raw:     "[pack]\nname = \"chart\"\nname = \"other\"\nschema = 1\n",
			wantErr: true,
			wantSub: "repo/loops/review.toml:",
		},
		{
			name:    "malformed TOML rejected with file path",
			path:    "repo/escalation/default.toml",
			raw:     "[pack\nname = \"broken\"\n",
			wantErr: true,
			wantSub: "repo/escalation/default.toml:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var dst PackManifest
			err := DecodeStrictTOML(tc.path, []byte(tc.raw), &dst)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if !strings.HasPrefix(err.Error(), tc.wantSub) {
					t.Fatalf("expected error prefix %q, got %q", tc.wantSub, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if dst.Pack.Name != "chart" || dst.Pack.Schema != 1 {
				t.Fatalf("unexpected decoded manifest: %+v", dst)
			}
		})
	}
}

func TestCompileEmptyRepoResolvesToEmbeddedDefault(t *testing.T) {
	dir := t.TempDir()

	pol, err := Compile(dir)
	if err != nil {
		t.Fatalf("Compile(empty) failed: %v", err)
	}

	rawBuiltinPack, err := os.ReadFile(filepath.Join("builtin", "default", "pack.toml"))
	if err != nil {
		t.Fatalf("read builtin/default/pack.toml: %v", err)
	}
	var expectedPack PackManifest
	if err := DecodeStrictTOML("builtin/default/pack.toml", rawBuiltinPack, &expectedPack); err != nil {
		t.Fatalf("decode builtin/default/pack.toml: %v", err)
	}

	snap := pol.Snapshot()
	if snap.RecordVersion != RecordVersion {
		t.Fatalf("RecordVersion = %d, want %d", snap.RecordVersion, RecordVersion)
	}
	if snap.PackGraph.Root != expectedPack.Pack.Name {
		t.Fatalf("PackGraph.Root = %q, want %q", snap.PackGraph.Root, expectedPack.Pack.Name)
	}
	if snap.PackGraph.Origin != "builtin" {
		t.Fatalf("PackGraph.Origin = %q, want %q", snap.PackGraph.Origin, "builtin")
	}
	if len(snap.Loops) != 1 || snap.Loops[0].Workflow != "post-gate-review" {
		t.Fatalf("unexpected Loops: %+v", snap.Loops)
	}
	if len(snap.EscalationHandlers) != 3 {
		t.Fatalf("len(EscalationHandlers) = %d, want 3", len(snap.EscalationHandlers))
	}
	if len(snap.StateMachineChecks) != 3 {
		t.Fatalf("len(StateMachineChecks) = %d, want 3", len(snap.StateMachineChecks))
	}

	// Verify EffectivePolicy immutability against caller mutations.
	mutLoops := pol.Loops()
	mutLoops[0].Workflow = "mutated"
	mutLoops[0].Steps[0].ID = "mutated-step"
	if pol.Loops()[0].Workflow != "post-gate-review" || pol.Loops()[0].Steps[0].ID == "mutated-step" {
		t.Fatalf("EffectivePolicy was mutated through returned slice")
	}
}

func TestCompileRejectsInvalidConfigsWithoutFallback(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantErr string
	}{
		{
			name: "unknown key in pack.toml",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\nbogus = 123\n")
			},
			wantErr: "pack.toml:",
		},
		{
			name: "duplicate key in loops file",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeFile(t, filepath.Join(dir, "loops", "a.toml"), "workflow = \"art\"\nworkflow = \"dup\"\nversion = 1\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
			},
			wantErr: "loops/a.toml:",
		},
		{
			name: "malformed TOML in escalation file",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeFile(t, filepath.Join(dir, "escalation", "default.toml"), "schema = 1\ndomain = \"chart\"\n[[holds]\nid = \"broken\"\n")
			},
			wantErr: "escalation/default.toml:",
		},
		{
			name: "cyclic extends in loops",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeFile(t, filepath.Join(dir, "loops", "a.toml"), "workflow = \"a\"\nversion = 1\nextends = \"b\"\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
				writeFile(t, filepath.Join(dir, "loops", "b.toml"), "workflow = \"b\"\nversion = 1\nextends = \"a\"\n[[steps]]\nid = \"s2\"\nkind = \"agent\"\n")
			},
			wantErr: "cyclic extends",
		},
		{
			name: "remote import missing packs.lock",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n\n[imports.org]\nsource = \"https://example.com/pack.git\"\nversion = \"sha:9f2c8b4e1a7d3c6e5b0a8f1d2e3c4b5a6d7e8f9a\"\n")
			},
			wantErr: "requires packs.lock",
		},
		{
			name: "unknown sm_state in escalation hold",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeFile(t, filepath.Join(dir, "escalation", "default.toml"), "schema = 1\ndomain = \"chart\"\n\n[ladder.default]\nrungs = [\"worker\", \"owner\"]\ndirect_to_owner = [\"access\", \"owner\"]\n\n[[holds]]\nid = \"api-down\"\nclass = \"alarm\"\nwhere = \"external\"\nmover = \"hook\"\nhandler_kind = \"hook\"\nhandler_id = \"hook:health\"\nsm_state = \"nonexistent_state\"\n")
			},
			wantErr: "unknown sm_state",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(t, dir)
			pol, err := Compile(dir, WithKnownSMStates("held", "owner_wait"))
			if err == nil {
				t.Fatalf("expected error containing %q, got policy %+v", tc.wantErr, pol.Snapshot())
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestValidatorHooksAndDeterministicSnapshotJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "pack.toml"), `
[pack]
name = "chart"
schema = 1
description = "Non-Git chart domain pack"
`)
	writeFile(t, filepath.Join(dir, "loops", "artifact-review.toml"), `
workflow = "artifact-review"
version = 1

[[steps]]
id = "produce-artifact"
kind = "agent"
seat = "build"
access = "write"
description_file = "../assets/prompts/produce-artifact.md"
`)
	writeFile(t, filepath.Join(dir, "escalation", "default.toml"), `
schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "reviewer", "owner"]
optional_rungs = []
direct_to_owner = ["access", "owner"]

[[holds]]
id = "upstream-api-down"
class = "alarm"
where = "external"
mover = "upstream health check hook"
handler_kind = "hook"
handler_id = "hook:check-upstream-health"
sm_state = "held"
timeout = "15m"
on_timeout = "escalate:owner"
`)

	var packCalled, loopsCalled, escCalled, smCalled bool

	pol, err := Compile(
		dir,
		WithKnownSMStates("held", "owner_wait"),
		WithRegisteredHandlers("hook:check-upstream-health"),
		WithPackValidator(PackValidatorFunc(func(ctx PackValidationContext) error {
			packCalled = true
			return nil
		})),
		WithReviewLoopsValidator(ReviewLoopsValidatorFunc(func(ctx LoopsValidationContext) error {
			loopsCalled = true
			return nil
		})),
		WithEscalationValidator(EscalationValidatorFunc(func(ctx EscalationValidationContext) error {
			escCalled = true
			return nil
		})),
		WithStateMachineChecker(StateMachineCheckerFunc(func(ctx StateMachineCheckContext) ([]StateMachineCheck, error) {
			smCalled = true
			return []StateMachineCheck{{
				Target:  "custom-sm-hook",
				SMState: "held",
				Status:  "ok",
			}}, nil
		})),
	)
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	if !packCalled || !loopsCalled || !escCalled || !smCalled {
		t.Fatalf("expected all validator hooks called: pack=%v loops=%v esc=%v sm=%v",
			packCalled, loopsCalled, escCalled, smCalled)
	}

	raw1, err := pol.SnapshotJSON()
	if err != nil {
		t.Fatalf("SnapshotJSON failed: %v", err)
	}
	raw2, err := pol.SnapshotJSON()
	if err != nil {
		t.Fatalf("SnapshotJSON (2nd) failed: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("SnapshotJSON is not deterministic:\n%s\nvs\n%s", raw1, raw2)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw1, &decoded); err != nil {
		t.Fatalf("SnapshotJSON invalid JSON: %v", err)
	}
	if v, ok := decoded["record_version"].(float64); !ok || int(v) != 1 {
		t.Fatalf("record_version = %v, want 1", decoded["record_version"])
	}
	for _, key := range []string{"pack_graph", "loops", "escalation_handlers", "state_machine_checks"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("missing snapshot key %q in JSON: %s", key, raw1)
		}
	}

	// Verify validator hook error aborts compilation.
	sentinel := errors.New("custom hook rejected")
	_, err = Compile(dir, WithEscalationValidator(EscalationValidatorFunc(func(ctx EscalationValidationContext) error {
		return sentinel
	})))
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
}

func TestCompileIgnoresUnrelatedRootPackTomlWithoutPackTable(t *testing.T) {
	const yoloJailPack = `
name = "yolo-pack"
version = "0.1.0"

[build]
dockerfile = "Dockerfile"

[skills]
paths = ["skills"]

[briefing]
file = "BRIEFING.md"
`

	t.Run("yolo-jail pack.toml only resolves to embedded default", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "pack.toml"), yoloJailPack)

		pol, err := Compile(dir)
		if err != nil {
			t.Fatalf("Compile failed on yolo-jail pack.toml: %v", err)
		}
		snap := pol.Snapshot()
		if snap.PackGraph.Origin != "builtin" {
			t.Fatalf("PackGraph.Origin = %q, want %q", snap.PackGraph.Origin, "builtin")
		}
	})

	t.Run("yolo-jail pack.toml alongside loops uses implicit manifest", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "pack.toml"), yoloJailPack)
		writeFile(t, filepath.Join(dir, "loops", "review.toml"), "workflow = \"review\"\nversion = 1\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")

		pol, err := Compile(dir)
		if err != nil {
			t.Fatalf("Compile failed with yolo-jail pack.toml and loops/: %v", err)
		}
		snap := pol.Snapshot()
		if snap.PackGraph.Origin != "repository" {
			t.Fatalf("PackGraph.Origin = %q, want %q", snap.PackGraph.Origin, "repository")
		}
		if len(snap.Loops) != 1 || snap.Loops[0].Workflow != "review" {
			t.Fatalf("unexpected Loops: %+v", snap.Loops)
		}
	})

	t.Run("tillr pack.toml with [pack] table and unknown top-level table is still rejected", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n\n[build]\ndockerfile = \"Dockerfile\"\n")

		_, err := Compile(dir)
		if err == nil {
			t.Fatalf("expected strict TOML error for unknown table alongside [pack], got nil")
		}
		if !strings.Contains(err.Error(), "pack.toml:") {
			t.Fatalf("error %q does not mention pack.toml:", err.Error())
		}
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
