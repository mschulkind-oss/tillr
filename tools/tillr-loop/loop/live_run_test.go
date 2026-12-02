package loop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerdictSkipsLiveRunCriteria(t *testing.T) {
	t.Run("mixed verification-only and live-run", func(t *testing.T) {
		f := newFixture(t, true)
		f.gateVerdict()

		var shown map[string]any
		b, err := os.ReadFile(f.itemShow)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &shown); err != nil {
			t.Fatal(err)
		}
		payload := shown["payload"].(map[string]any)
		crits := payload["criteria"].([]any)
		crits[0].(map[string]any)["claim_class"] = "live-run"
		nb, err := json.Marshal(shown)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.itemShow, nb, 0o644); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := f.runAdapter("verdict", "--verdict", "pass")
		if code != ExitPass {
			t.Fatalf("verdict pass failed: %d stdout=%s stderr=%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "left criterion c1: stored claim class live-run is proved after landing") {
			t.Fatalf("expected live-run skip message, got stdout=%q", stdout)
		}
		if _, err := os.Stat(filepath.Join(f.runDir, "item.verdict.c1.json")); err == nil {
			t.Fatalf("c1 verdict file should not exist for live-run criterion")
		}
		records, _ := filepath.Glob(filepath.Join(f.runDir, "item.verdict.*.json"))
		if len(records) != 1 {
			t.Fatalf("expected 1 verdict record (for c2), got %v", records)
		}
	})

	t.Run("all live-run criteria", func(t *testing.T) {
		f := newFixture(t, true)
		f.gateVerdict()

		var shown map[string]any
		b, err := os.ReadFile(f.itemShow)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &shown); err != nil {
			t.Fatal(err)
		}
		payload := shown["payload"].(map[string]any)
		crits := payload["criteria"].([]any)
		for _, raw := range crits {
			raw.(map[string]any)["claim_class"] = "live-run"
		}
		nb, err := json.Marshal(shown)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.itemShow, nb, 0o644); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := f.runAdapter("verdict", "--verdict", "pass")
		if code != ExitPass {
			t.Fatalf("verdict pass with all live-run failed: %d stdout=%s stderr=%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "left criterion c1: stored claim class live-run is proved after landing") ||
			!strings.Contains(stdout, "left criterion c2: stored claim class live-run is proved after landing") {
			t.Fatalf("expected live-run skip messages for c1 and c2, got stdout=%q", stdout)
		}
		records, _ := filepath.Glob(filepath.Join(f.runDir, "item.verdict.*.json"))
		if len(records) != 0 {
			t.Fatalf("expected 0 verdict records, got %v", records)
		}
	})
}
