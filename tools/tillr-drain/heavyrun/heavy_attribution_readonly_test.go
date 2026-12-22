package heavyrun

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Existing heavy-attributions.json files are read-only compatibility state: no proof,
// red or green, may rewrite or delete them.
func TestHeavyProofLeavesExistingAttributionsFileUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result string
	}{
		{name: "red", result: "fail"},
		{name: "green", result: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base := heavyRepo(t)
			heavyGit(t, root, "update-ref", GreenRef, base)
			heavyCommit(t, root, "tip")
			dir, err := HeavyDirectory(context.Background(), root)
			if err != nil {
				t.Fatalf("HeavyDirectory: %v", err)
			}
			legacy := []byte(`{
  "unit": {
    "check_id": "unit",
    "failure": "legacy",
    "base": "` + base + `",
    "first_red": "` + base + `",
    "tip": "` + base + `"
  }
}
`)
			path := filepath.Join(dir, HeavyAttributionsFile)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, legacy, 0o644); err != nil {
				t.Fatal(err)
			}
			runner := heavyFixture(t, root, func(_ context.Context, _, _ string) ([]HeavyCheck, error) {
				return []HeavyCheck{{CheckID: "unit", Result: tc.result, Detail: "TestBroken"}}, nil
			})
			if _, err := runner.Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read attributions: %v", err)
			}
			if !bytes.Equal(got, legacy) {
				t.Fatalf("attributions changed:\n%s\nwant:\n%s", got, legacy)
			}
			if records := ReadHeavyAttributions(dir); records["unit"].FirstRed != base {
				t.Fatalf("legacy reader lost record: %+v", records)
			}
		})
	}
}
