package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func writeLoopPolicyFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func setupMinimalLoopCheckRoot(t *testing.T) (root, storePath, itemStub string) {
	t.Helper()
	root = t.TempDir()
	storePath = filepath.Join(t.TempDir(), "state.db")
	itemStub = filepath.Join(t.TempDir(), "tillr-item")
	hookProg := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(itemStub, []byte("#!/bin/sh\nif [ \"$*\" = 'state --help' ]; then\n  echo '--store --item --state --now --reason --by --resolves-via --require-verdicts'\n  exit 0\nfi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hookProg, []byte("#!/bin/sh\nif [ \"${1:-}\" = describe ]; then\n  printf '{\"hooks\":{\"complete-item\":[\"--item\",\"--run\",\"--store\",\"--root\",\"--artifact-dir\"]}}\\n'\n  exit 0\nfi\nprintf '{\"complete\":true,\"state\":\"confirmed\",\"reason\":\"ok\"}\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeLoopPolicyFile(t, filepath.Join(root, "config", "tillr", "commands.json"), `{"step":{"argv":["`+hookProg+`"],"flags":{}}}`)
	writeLoopPolicyFile(t, filepath.Join(root, "config", "tillr", "workflows", "cmd@v1.json"), `{"name":"cmd","version":1,"stages":[{"id":"run","kind":"command","command_ref":"step","access":"read_only"}],"edges":[]}`)
	if err := os.WriteFile(filepath.Join(root, "brief.md"), []byte("{{.ItemID}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defJSON := `{"definition":"cmd-only","version":1,"states":["in-queue","blocked","closed","confirmed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["confirmed","closed"],"transitions":[{"from":"in-queue","to":"confirmed"}],"prerequisites":[],"completes":"hook","brief_template":"brief.md","hooks":{"argv":["` + hookProg + `"],"names":["complete-item"]}}`
	if _, err := definition.Set(context.Background(), s, []byte(defJSON)); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	return root, storePath, itemStub
}

func TestLoopCheckValidDomainPolicy(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)

	// Zero-config repository uses embedded default pack and exits 0.
	code, out := invoke(t, "loop", "--check", "--root", root, "--store", storePath, "--item-bin", itemStub, "--brief-template", filepath.Join(root, "brief.md"))
	if code != 0 {
		t.Fatalf("loop --check zero-config exited %d, want 0: %s", code, out)
	}

	// Valid custom pack also exits 0.
	writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
	writeLoopPolicyFile(t, filepath.Join(root, "loops", "review.toml"), "workflow = \"review\"\nversion = 1\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
	writeLoopPolicyFile(t, filepath.Join(root, "escalation", "default.toml"), "schema = 1\ndomain = \"chart\"\n[ladder.default]\nrungs = [\"worker\", \"owner\"]\ndirect_to_owner = [\"access\", \"owner\"]\n[[holds]]\nid = \"h1\"\nclass = \"alarm\"\nwhere = \"external\"\nmover = \"recover trunk\"\nhandler_kind = \"drain\"\nhandler_id = \"drain:proveTrunkOrFileFixer\"\nsm_state = \"held\"\n")

	code, out = invoke(t, "loop", "--check", "--root", root, "--store", storePath, "--item-bin", itemStub, "--brief-template", filepath.Join(root, "brief.md"))
	if code != 0 {
		t.Fatalf("loop --check custom pack exited %d, want 0: %s", code, out)
	}
}

func TestLoopCheckIgnoresYoloJailRootPackToml(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)

	writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), `
name = "yolo-pack"
version = "0.1.0"

[build]
dockerfile = "Dockerfile"

[skills]
paths = ["skills"]

[briefing]
file = "BRIEFING.md"
`)

	code, out := invoke(t, "loop", "--check", "--root", root, "--store", storePath, "--item-bin", itemStub, "--brief-template", filepath.Join(root, "brief.md"))
	if code != 0 {
		t.Fatalf("loop --check with yolo-jail root pack.toml exited %d, want 0: %s", code, out)
	}
}

func TestLoopCheckFailsFastBeforeSQLiteOnPolicyErrors(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T, root string)
		wantErr string
	}{
		{
			name: "unknown key in pack.toml",
			setup: func(t *testing.T, root string) {
				writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\nbogus = 1\n")
			},
			wantErr: "pack.toml",
		},
		{
			name: "duplicate key in loops",
			setup: func(t *testing.T, root string) {
				writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeLoopPolicyFile(t, filepath.Join(root, "loops", "a.toml"), "workflow = \"a\"\nworkflow = \"b\"\nversion = 1\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
			},
			wantErr: "loops/a.toml",
		},
		{
			name: "cyclic extends",
			setup: func(t *testing.T, root string) {
				writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeLoopPolicyFile(t, filepath.Join(root, "loops", "a.toml"), "workflow = \"a\"\nversion = 1\nextends = \"b\"\n[[steps]]\nid = \"s1\"\nkind = \"agent\"\n")
				writeLoopPolicyFile(t, filepath.Join(root, "loops", "b.toml"), "workflow = \"b\"\nversion = 1\nextends = \"a\"\n[[steps]]\nid = \"s2\"\nkind = \"agent\"\n")
			},
			wantErr: "cyclic extends",
		},
		{
			name: "dangling handler ID",
			setup: func(t *testing.T, root string) {
				writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
				writeLoopPolicyFile(t, filepath.Join(root, "escalation", "default.toml"), "schema = 1\ndomain = \"chart\"\n[ladder.default]\nrungs = [\"worker\", \"owner\"]\ndirect_to_owner = [\"access\", \"owner\"]\n[[holds]]\nid = \"h1\"\nclass = \"alarm\"\nwhere = \"queue\"\nmover = \"whale\"\nhandler_kind = \"rung\"\nhandler_id = \"rung:missing\"\nsm_state = \"held\"\n")
			},
			wantErr: "closed 7-value HandlerKinds",
		},
		{
			name: "missing lockfile SHA",
			setup: func(t *testing.T, root string) {
				writeLoopPolicyFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n[imports.org]\nsource = \"https://example.com/pack.git\"\nversion = \"sha:9f2c8b4e1a7d3c6e5b0a8f1d2e3c4b5a6d7e8f9a\"\n")
				writeLoopPolicyFile(t, filepath.Join(root, "packs.lock"), "schema = 1\n[[entries]]\nbinding = \"org\"\nsource = \"https://example.com/pack.git\"\nresolved_sha = \"\"\n")
			},
			wantErr: "invalid resolved_sha",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			// Point --store at a corrupt non-SQLite file to prove policy compilation
			// fails fast with exit 2 before opening any SQLite transaction.
			corruptStore := filepath.Join(t.TempDir(), "corrupt.db")
			if err := os.WriteFile(corruptStore, []byte("not-a-db"), 0o644); err != nil {
				t.Fatal(err)
			}

			code, out := invoke(t, "loop", "--check", "--root", root, "--store", corruptStore)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2; out = %s", code, out)
			}
			if !strings.Contains(string(out), tc.wantErr) {
				t.Fatalf("output = %q, want substring %q", string(out), tc.wantErr)
			}
			if strings.Contains(strings.ToLower(string(out)), "file is not a database") {
				t.Fatalf("SQLite should not be opened on domain policy error; got output %q", string(out))
			}
		})
	}
}
