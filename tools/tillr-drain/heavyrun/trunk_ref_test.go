package heavyrun

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTrunkSettings(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestConfiguredTrunkRefFollowsSettingsNotMain(t *testing.T) {
	root := writeTrunkSettings(t, "[trunk]\nbranch = \"dev\"\n")
	got, err := ConfiguredTrunkRef(root)
	if err != nil {
		t.Fatalf("ConfiguredTrunkRef: %v", err)
	}
	if got != "refs/heads/dev" {
		t.Fatalf("ConfiguredTrunkRef = %q, want refs/heads/dev", got)
	}
}

func TestConfiguredTrunkRefFallsBackToMainWhenUnset(t *testing.T) {
	root := writeTrunkSettings(t, "")
	got, err := ConfiguredTrunkRef(root)
	if err != nil {
		t.Fatalf("ConfiguredTrunkRef: %v", err)
	}
	if got != "refs/heads/main" {
		t.Fatalf("ConfiguredTrunkRef = %q, want refs/heads/main", got)
	}
}

func TestConfiguredTrunkRefReportsUnreadableSettings(t *testing.T) {
	root := writeTrunkSettings(t, "[trunk\nbranch = \n")
	if got, err := ConfiguredTrunkRef(root); err == nil {
		t.Fatalf("ConfiguredTrunkRef = %q with broken settings; want an error, not a main fallback", got)
	}
}
