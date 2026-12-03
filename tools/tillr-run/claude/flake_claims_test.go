package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestFlakeClaimsOnLand(t *testing.T) {
	dir := t.TempDir()
	gitOut(t, dir, "init", "-q", "-b", "main")
	gitOut(t, dir, "config", "user.name", "Tester")
	gitOut(t, dir, "config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "add", ".")
	gitOut(t, dir, "commit", "-qm", "base")
	base := gitOut(t, dir, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "add", ".")
	gitOut(t, dir, "commit", "-qm", "change")

	offer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:       "land",
		LandLabel:  "land",
		CallID:     "call-1",
		CWD:        dir,
		DurableDir: t.TempDir(),
		BaseSHA:    base,
		Input: map[string]any{
			"flake_claims": []any{
				map[string]any{
					"selector": "go-test:tools/m:example.com/m:TestFlaky",
					"evidence": "unrelated to a.txt",
					"output":   "flaky_test.go:10: timeout",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer: %v", err)
	}
	claims, ok := offer["flake_claims"].([]map[string]any)
	if !ok || len(claims) != 1 || claims[0]["selector"] != "go-test:tools/m:example.com/m:TestFlaky" {
		t.Fatalf("flake_claims = %#v", offer["flake_claims"])
	}

	// Exceeding the per-run cap of 3 flake claims must be refused.
	_, err = BuildEndingOffer(EndingOfferRequest{
		Tool:       "land",
		LandLabel:  "land",
		CallID:     "call-2",
		CWD:        dir,
		DurableDir: t.TempDir(),
		BaseSHA:    base,
		Input: map[string]any{
			"flake_claims": []any{
				map[string]any{"selector": "s1", "evidence": "e1"},
				map[string]any{"selector": "s2", "evidence": "e2"},
				map[string]any{"selector": "s3", "evidence": "e3"},
				map[string]any{"selector": "s4", "evidence": "e4"},
			},
		},
	})
	if err == nil {
		t.Fatal("expected > 3 flake_claims to be refused")
	}
}
