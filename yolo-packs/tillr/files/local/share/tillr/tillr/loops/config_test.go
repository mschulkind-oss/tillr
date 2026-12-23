package loops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
)

func TestLoadRepoBugClassAuditConfig(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "config", "tillr", "loops", "bug-class-audit.json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig(%s): %v", path, err)
	}
	if cfg.ID != "bug-class-audit" {
		t.Fatalf("id = %q, want bug-class-audit", cfg.ID)
	}
	if !cfg.MatchesCharter(definition.GitLeanName) || !cfg.MatchesCharter("compliance") {
		t.Fatalf("expected charters [\"*\"] to match any charter, got %v", cfg.Charters)
	}
	if cfg.BugClassAudit == nil || len(cfg.BugClassAudit.FailureShapes) != 5 {
		t.Fatalf("expected 5 configured failure shapes, got %+v", cfg.BugClassAudit)
	}
}

func TestConfigValidation(t *testing.T) {
	t.Parallel()
	valid := `{
		"version": 1,
		"id": "periodic-checkin",
		"kind": "meta-loop",
		"charters": ["` + definition.GitLeanName + `"],
		"trigger": {"type": "schedule", "interval": "30m"},
		"prose": {"playbook_file": "yolo-packs/tillr/skills/whale/checkin-playbook.md"},
		"mechanical": {
			"preconditions": [{"id": "store", "check": "store.accessible"}],
			"evidence_required": [{"kind": "subagent_run", "fields": ["run_id"]}],
			"postconditions": [{"id": "fresh", "predicate": "evidence.subagent_run.present"}],
			"on_violation": "refuse-close"
		}
	}`
	cfg, err := LoadConfigBytes([]byte(valid))
	if err != nil {
		t.Fatalf("LoadConfigBytes(valid): %v", err)
	}
	if !cfg.MatchesCharter(definition.GitLeanName) {
		t.Fatalf("expected %s charter match", definition.GitLeanName)
	}
	if cfg.MatchesCharter("triage") {
		t.Fatal("did not expect triage charter match")
	}

	cases := []struct {
		name    string
		json    string
		wantErr string
	}{
		{
			name:    "unknown field rejected",
			json:    strings.Replace(valid, `"version": 1,`, `"version": 1, "unknown_key": true,`, 1),
			wantErr: "unknown field",
		},
		{
			name:    "wrong version",
			json:    strings.Replace(valid, `"version": 1`, `"version": 2`, 1),
			wantErr: "version must be 1",
		},
		{
			name:    "wrong kind",
			json:    strings.Replace(valid, `"meta-loop"`, `"workflow"`, 1),
			wantErr: "kind must be",
		},
		{
			name:    "empty charters",
			json:    strings.Replace(valid, `["`+definition.GitLeanName+`"]`, `[]`, 1),
			wantErr: "charters must be non-empty",
		},
		{
			name:    "missing prose",
			json:    strings.Replace(valid, `"playbook_file": "yolo-packs/tillr/skills/whale/checkin-playbook.md"`, `"summary": "only summary"`, 1),
			wantErr: "prose must specify",
		},
		{
			name:    "invalid on_violation",
			json:    strings.Replace(valid, `"refuse-close"`, `"ignore"`, 1),
			wantErr: "on_violation",
		},
		{
			name:    "missing mechanical preconditions",
			json:    strings.Replace(valid, `"preconditions": [{"id": "store", "check": "store.accessible"}],`, ``, 1),
			wantErr: "mechanical.preconditions is required",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadConfigBytes([]byte(tc.json))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestLoadConfigFilenameMismatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "wrong-name.json")
	raw := `{
		"version": 1,
		"id": "real-name",
		"kind": "meta-loop",
		"charters": ["*"],
		"trigger": {"type": "manual"},
		"prose": {"instructions": "check things"},
		"mechanical": {
			"preconditions": [],
			"evidence_required": [],
			"postconditions": [],
			"on_violation": "refuse-close"
		}
	}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "does not match id") {
		t.Fatalf("expected filename mismatch error, got %v", err)
	}
}

func TestLoadDirAndCharterFilter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeLoop := func(id, charter string) {
		raw := `{
			"version": 1,
			"id": "` + id + `",
			"kind": "meta-loop",
			"charters": ["` + charter + `"],
			"trigger": {"type": "manual"},
			"prose": {"instructions": "run"},
			"mechanical": {
				"preconditions": [],
				"evidence_required": [],
				"postconditions": [],
				"on_violation": "refuse-close"
			}
		}`
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeLoop("alpha", "*")
	writeLoop("beta", definition.GitLeanName)
	writeLoop("gamma", "compliance")

	matched, err := LoadForCharter(dir, definition.GitLeanName)
	if err != nil {
		t.Fatalf("LoadForCharter: %v", err)
	}
	if len(matched) != 2 || matched[0].ID != "alpha" || matched[1].ID != "beta" {
		t.Fatalf("matched = %+v, want [alpha, beta]", matched)
	}
}

func TestLoadDirMissingReturnsEmpty(t *testing.T) {
	t.Parallel()
	configs, err := LoadDir(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("LoadDir(missing): unexpected error: %v", err)
	}
	if len(configs) != 0 {
		t.Fatalf("LoadDir(missing): got %d configs, want 0", len(configs))
	}
}
