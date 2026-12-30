package setupcheck

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestResolveCharterBriefTemplateNonLandingDefault(t *testing.T) {
	root := t.TempDir()
	charterDir := filepath.Join(root, "charters", "custom-hook")
	if err := os.MkdirAll(charterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	def := testCharterDefJSON("custom-hook", "", "true")
	if err := os.WriteFile(filepath.Join(charterDir, "definition.json"), []byte(def), 0o644); err != nil {
		t.Fatal(err)
	}

	// Point TILLR_INSTALL_ROOT to a temp install root containing brief-template-non-landing.md.
	installRoot := t.TempDir()
	backendsDir := filepath.Join(installRoot, "tillr-run", "backends")
	if err := os.MkdirAll(backendsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantTpl := filepath.Join(backendsDir, "brief-template-non-landing.md")
	if err := os.WriteFile(wantTpl, []byte("# non-landing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_INSTALL_ROOT", installRoot)

	t.Setenv("TILLR_CHARTER_PATH", filepath.Join(root, "charters"))
	restore := RegisterCharterOverride(root, CharterOverride{CharterRef: "custom-hook"})
	defer restore()
	got, ok, err := ResolveCharterBriefTemplate(root, settings.Settings{})
	if err != nil || !ok || got != wantTpl {
		t.Fatalf("ResolveCharterBriefTemplate = (%q, %v, %v), want (%q, true, nil)", got, ok, err, wantTpl)
	}
}
