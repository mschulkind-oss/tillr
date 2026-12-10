package main_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSyncLocalTomlOverrides(t *testing.T) {
	writeLocal := func(t *testing.T, repo, content string) {
		t.Helper()
		path := filepath.Join(repo, ".tillr", "local.toml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("partial-overlays-and-cli-precedence", func(t *testing.T) {
		repo := syncRepo(t, map[string]string{
			".tillr.toml": "[sync]\nroadmaps = [\"docs/a/roadmap.md\"]\ndesign_dirs = [\"tools/alpha/docs/design\"]\n",
			"docs/a/roadmap.md": "# A Roadmap\n" +
				"- [Alpha](../../tools/alpha/docs/design/alpha.md)\n" +
				"- [Beta](../../tools/beta/docs/design/beta.md)\n",
			"docs/b/roadmap.md": "# B Roadmap\n" +
				"- [Alpha](../../tools/alpha/docs/design/alpha.md)\n",
			"tools/alpha/docs/design/alpha.md": "# Alpha Design\n\n" +
				"### Alpha block\n" +
				"<!-- tillr: item id=\"item-alpha-block\" paths=\"tools/alpha/\" -->\n\n" +
				"- **c1:** Alpha works.\n",
			"tools/beta/docs/design/beta.md": "# Beta Design\n",
		})

		// Absent .tillr/local.toml uses .tillr.toml: roadmaps=docs/a/roadmap.md, design_dirs=tools/alpha/docs/design.
		dbBase := filepath.Join(scratch(t, "local-absent"), "state.db")
		code, out := run(t, "sync", "--store", dbBase, "--root", repo, "--json")
		if code != 0 {
			t.Fatalf("absent local.toml exit %d: %s", code, out)
		}
		if got := scopeOrder(t, dbBase); got != "item-alpha-block" {
			t.Fatalf("absent local.toml imported %q, want item-alpha-block", got)
		}

		// Untracked .tillr/local.toml overrides design_dirs while inheriting roadmaps from .tillr.toml.
		writeLocal(t, repo, "[sync]\ndesign_dirs = [\"tools/beta/docs/design\"]\n")
		dbDesign := filepath.Join(scratch(t, "local-design-dirs"), "state.db")
		code, out = run(t, "sync", "--store", dbDesign, "--root", repo, "--json")
		if code != 0 {
			t.Fatalf("local design_dirs exit %d: %s", code, out)
		}
		rec := decodeSync(t, []byte(out))
		created := map[string]bool{}
		for _, id := range rec.Payload.Created {
			created[id] = true
		}
		if !created["item-design-tools-beta-docs-design-beta"] {
			t.Fatalf("expected beta design item from local design_dirs override, created=%v", rec.Payload.Created)
		}
		p := scopePayload(t, out)
		if !reflect.DeepEqual(p["scope"], []any{"docs/a/roadmap.md"}) {
			t.Fatalf("expected inherited roadmap scope docs/a/roadmap.md, got %v", p["scope"])
		}

		// Untracked .tillr/local.toml overrides roadmaps while inheriting design_dirs from .tillr.toml.
		writeLocal(t, repo, "[sync]\nroadmaps = [\"docs/b/roadmap.md\"]\n")
		dbRoadmaps := filepath.Join(scratch(t, "local-roadmaps"), "state.db")
		code, out = run(t, "sync", "--store", dbRoadmaps, "--root", repo, "--json")
		if code != 0 {
			t.Fatalf("local roadmaps exit %d: %s", code, out)
		}
		p = scopePayload(t, out)
		if !reflect.DeepEqual(p["scope"], []any{"docs/b/roadmap.md"}) {
			t.Fatalf("expected overridden roadmap scope docs/b/roadmap.md, got %v", p["scope"])
		}
		if got := scopeOrder(t, dbRoadmaps); got != "item-alpha-block" {
			t.Fatalf("local roadmaps imported %q, want item-alpha-block", got)
		}

		// Explicit --roadmap still takes precedence over .tillr/local.toml.
		dbCLI := filepath.Join(scratch(t, "local-cli-override"), "state.db")
		code, out = run(t, "sync", "--store", dbCLI, "--root", repo, "--roadmap", "docs/a/roadmap.md", "--json")
		if code != 0 {
			t.Fatalf("cli override exit %d: %s", code, out)
		}
		p = scopePayload(t, out)
		if !reflect.DeepEqual(p["scope"], []any{"docs/a/roadmap.md"}) {
			t.Fatalf("expected cli roadmap scope docs/a/roadmap.md, got %v", p["scope"])
		}
	})

	t.Run("invalid-local-toml-refuses-without-store-writes", func(t *testing.T) {
		repo := scopeRepo(t)
		for _, raw := range []string{
			"[sync\n",
			"[sync]\nroadmaps = \"docs/a/roadmap.md\"\n",
			"[sync]\ndesign_dirs = 123\n",
		} {
			writeLocal(t, repo, raw)
			db := filepath.Join(scratch(t, "local-invalid"), "state.db")
			code, out := runCombined(t, "sync", "--store", db, "--root", repo)
			if code != 2 {
				t.Fatalf("invalid local.toml %q exited %d, want 2: %s", raw, code, out)
			}
			if !strings.Contains(string(out), "local.toml") {
				t.Fatalf("invalid local.toml %q output should mention local.toml: %s", raw, out)
			}
			if _, err := os.Stat(db); !os.IsNotExist(err) {
				t.Fatalf("invalid local.toml %q created store", raw)
			}
		}
	})
}
