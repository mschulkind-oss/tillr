package scenario

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProvisionDefaultScoutWritesReadOnlyScript covers a bundle that scripts no scout: the
// world gets a valid read-only scout script so the compaction side run has a model to answer.
func TestProvisionDefaultScoutWritesReadOnlyScript(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := provisionDefaultScout(stateDir, map[string]string{"build": "scripts/build.json"}); err != nil {
		t.Fatalf("provisionDefaultScout: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "scripts", "scout.json"))
	if err != nil {
		t.Fatalf("scout.json not written: %v", err)
	}
	if !strings.Contains(string(raw), `"seat": "scout"`) {
		t.Fatalf("scout.json seat: %s", raw)
	}
}

// TestProvisionDefaultScoutKeepsExplicitScript covers a bundle that declares its own scout script.
func TestProvisionDefaultScoutKeepsExplicitScript(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := provisionDefaultScout(stateDir, map[string]string{"scout": "scripts/scout.json"}); err != nil {
		t.Fatalf("provisionDefaultScout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "scripts", "scout.json")); !os.IsNotExist(err) {
		t.Fatalf("explicit scout bundle script was overridden (stat err %v)", err)
	}
}

// TestParseBriefMetaRoutesTopicOverviewToScout covers the bespoke compaction brief, which names
// no workflow node: it must route to the read-only scout seat, not the default build seat.
func TestParseBriefMetaRoutesTopicOverviewToScout(t *testing.T) {
	brief := "Generate a concise topic-overview digest. Read-only: do not modify files or run write commands. Use only the context below.\n\nQuestion:\nWhat changed?\n"
	m := parseBriefMeta(brief)
	if m.seat != "scout" || m.access != "read_only" {
		t.Fatalf("topic-overview brief routed to seat %q access %q, want scout read_only", m.seat, m.access)
	}
	// A node brief keeps its own seat.
	node := parseBriefMeta("Run only node work on the build seat; access: write.\n")
	if node.seat != "build" || node.access != "write" {
		t.Fatalf("node brief routed to seat %q access %q, want build write", node.seat, node.access)
	}
}
