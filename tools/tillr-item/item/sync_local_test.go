package item

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestReadSyncSettingsLocalOverlay(t *testing.T) {
	writeFile := func(t *testing.T, root, rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("absent-local-toml-inherits-base", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".tillr.toml", "[sync]\nroadmaps = [\"docs/a/roadmap.md\"]\ndesign_dirs = [\"docs/design\", \"tools/a/docs/design\"]\n")

		got, err := ReadSyncSettings(root)
		if err != nil {
			t.Fatalf("ReadSyncSettings: %v", err)
		}
		if !reflect.DeepEqual(got.Roadmaps, []string{"docs/a/roadmap.md"}) {
			t.Fatalf("Roadmaps = %v, want [docs/a/roadmap.md]", got.Roadmaps)
		}
		if !reflect.DeepEqual(got.EffectiveDesignDirs(), []string{"docs/design/", "tools/a/docs/design/"}) {
			t.Fatalf("EffectiveDesignDirs = %v, want [docs/design/ tools/a/docs/design/]", got.EffectiveDesignDirs())
		}
	})

	t.Run("absent-both-files-uses-defaults", func(t *testing.T) {
		root := t.TempDir()

		got, err := ReadSyncSettings(root)
		if err != nil {
			t.Fatalf("ReadSyncSettings: %v", err)
		}
		if len(got.Roadmaps) != 0 {
			t.Fatalf("Roadmaps = %v, want empty", got.Roadmaps)
		}
		if !reflect.DeepEqual(got.EffectiveDesignDirs(), settings.DefaultDesignDirs) {
			t.Fatalf("EffectiveDesignDirs = %v, want %v", got.EffectiveDesignDirs(), settings.DefaultDesignDirs)
		}
	})

	t.Run("partial-overlay-design-dirs-inherits-roadmaps", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".tillr.toml", "[sync]\nroadmaps = [\"docs/a/roadmap.md\"]\ndesign_dirs = [\"docs/design\", \"tools/a/docs/design\"]\n")
		writeFile(t, root, ".tillr/local.toml", "[sync]\ndesign_dirs = [\"tools/b/docs/design\"]\n")

		got, err := ReadSyncSettings(root)
		if err != nil {
			t.Fatalf("ReadSyncSettings: %v", err)
		}
		if !reflect.DeepEqual(got.Roadmaps, []string{"docs/a/roadmap.md"}) {
			t.Fatalf("Roadmaps = %v, want inherited [docs/a/roadmap.md]", got.Roadmaps)
		}
		if !got.DesignDirsSet || !reflect.DeepEqual(got.EffectiveDesignDirs(), []string{"tools/b/docs/design/"}) {
			t.Fatalf("EffectiveDesignDirs = %v (set=%v), want [tools/b/docs/design/]", got.EffectiveDesignDirs(), got.DesignDirsSet)
		}
	})

	t.Run("partial-overlay-roadmaps-inherits-design-dirs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".tillr.toml", "[sync]\nroadmaps = [\"docs/a/roadmap.md\"]\ndesign_dirs = [\"docs/design\", \"tools/a/docs/design\"]\n")
		writeFile(t, root, ".tillr/local.toml", "[sync]\nroadmaps = [\"docs/b/roadmap.md\"]\n")

		got, err := ReadSyncSettings(root)
		if err != nil {
			t.Fatalf("ReadSyncSettings: %v", err)
		}
		if !reflect.DeepEqual(got.Roadmaps, []string{"docs/b/roadmap.md"}) {
			t.Fatalf("Roadmaps = %v, want [docs/b/roadmap.md]", got.Roadmaps)
		}
		if !reflect.DeepEqual(got.EffectiveDesignDirs(), []string{"docs/design/", "tools/a/docs/design/"}) {
			t.Fatalf("EffectiveDesignDirs = %v, want inherited [docs/design/ tools/a/docs/design/]", got.EffectiveDesignDirs())
		}
	})

	t.Run("empty-override-fields-inherit-base", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".tillr.toml", "[sync]\nroadmaps = [\"docs/a/roadmap.md\"]\ndesign_dirs = [\"tools/a/docs/design\"]\n")
		writeFile(t, root, ".tillr/local.toml", "[sync]\nroadmaps = []\ndesign_dirs = []\n")

		got, err := ReadSyncSettings(root)
		if err != nil {
			t.Fatalf("ReadSyncSettings: %v", err)
		}
		if !reflect.DeepEqual(got.Roadmaps, []string{"docs/a/roadmap.md"}) {
			t.Fatalf("Roadmaps = %v, want inherited [docs/a/roadmap.md]", got.Roadmaps)
		}
		if !reflect.DeepEqual(got.EffectiveDesignDirs(), []string{"tools/a/docs/design/"}) {
			t.Fatalf("EffectiveDesignDirs = %v, want inherited [tools/a/docs/design/]", got.EffectiveDesignDirs())
		}
	})

	t.Run("invalid-toml-returns-error", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{name: "syntax-error", raw: "[sync\nroadmaps = [\"docs/a/roadmap.md\"]\n"},
			{name: "roadmaps-wrong-type", raw: "[sync]\nroadmaps = \"docs/a/roadmap.md\"\n"},
			{name: "design-dirs-wrong-type", raw: "[sync]\ndesign_dirs = 42\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				writeFile(t, root, ".tillr.toml", "[sync]\nroadmaps = [\"docs/a/roadmap.md\"]\n")
				writeFile(t, root, ".tillr/local.toml", tc.raw)

				_, err := ReadSyncSettings(root)
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				if !strings.Contains(err.Error(), "local.toml") {
					t.Fatalf("error %q should mention local.toml", err.Error())
				}
			})
		}
	})
}
