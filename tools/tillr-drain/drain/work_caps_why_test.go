package drain_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
)

// `tillr drain why` names a work-capped hold with the cap, its count and the holding runs.
func TestWhyNamesWorkCapHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := fixture(t, itemRecordSeated("fixer-why", "in-queue", "build"))
	ref := policyDoc(t, map[string]any{
		"default_backend": "fixture",
		"preference":      []string{"fixture"},
		"max_failovers":   1,
		"seats":           map[string]any{"build": "fixture"},
		"backends": map[string]any{
			"fixture": map[string]any{
				"adapter":         "true",
				"model":           "fixture-model",
				"effort":          "low",
				"timeout_seconds": 60,
			},
		},
	})
	if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.WorkCaps, map[string]any{"fixer": 0}, "owner", time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why text (work cap): %d %s", code, out)
	}
	if !strings.Contains(string(out), "work cap fixer (0/0)") {
		t.Fatalf("why text output missing the work cap:\n%s", out)
	}
}
