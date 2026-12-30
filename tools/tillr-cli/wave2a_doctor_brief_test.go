package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorCoarseHeavyReadsWarning(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "browser-authoring.json"), []byte(`{"id":"browser-authoring","tier":"heavy","scope":"tree","timeout_ms":300000,"reads":["frontend/","backend/"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "narrow-heavy.json"), []byte(`{"id":"narrow-heavy","tier":"heavy","scope":"tree","timeout_ms":60000,"reads":["frontend/src/audio/"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	got := doctorCoarseHeavyReadsWarning(root)
	if !strings.Contains(got, "browser-authoring") || !strings.Contains(got, "frontend/") || strings.Contains(got, "narrow-heavy") {
		t.Fatalf("doctorCoarseHeavyReadsWarning = %q", got)
	}
}

func TestAddTrunkRedStallWhaleAction(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "browser-authoring.json"), []byte(`{"id":"browser-authoring","tier":"heavy","scope":"tree","timeout_ms":300000,"reads":["frontend/","tests/"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	brief := &operatorBrief{
		Queue: briefQueue{
			Bottlenecks: []briefBottleneck{
				{ItemID: "item-1", State: "blocked", Reason: "trunk-already-red: browser-authoring (deferred_by: fixer-main-1234)"},
				{ItemID: "item-2", State: "blocked", Reason: "trunk-already-red: browser-authoring (deferred_by: fixer-main-1234)"},
			},
		},
	}
	addTrunkRedStallWhaleAction(root, brief)
	if len(brief.AuthorityQueue.WhaleActions) != 1 {
		t.Fatalf("whale_actions = %+v, want 1", brief.AuthorityQueue.WhaleActions)
	}
	wa := brief.AuthorityQueue.WhaleActions[0]
	if wa.Kind != "trunk-red-stall" {
		t.Fatalf("kind = %q, want trunk-red-stall", wa.Kind)
	}
	for _, want := range []string{"2 item(s) parked", "browser-authoring", "frontend/", "tests/", "decouple_trunk"} {
		if !strings.Contains(wa.Summary, want) {
			t.Fatalf("summary %q missing %q", wa.Summary, want)
		}
	}
}
