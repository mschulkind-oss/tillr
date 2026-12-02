package redcap

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func TestCheckScopedPerCheckOverlapAndExemptions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	policy := RedCapPolicy{Enabled: true, Landings: 2, Minutes: 30}

	wm := heavy.CheckWatermarks{
		Version: 1,
		Checks: map[string]heavy.CheckWatermark{
			"go-test-drain": {
				CheckID:        "go-test-drain",
				Status:         "red",
				GreenCommit:    "c0",
				RedSinceCommit: "c1",
				RedSinceAt:     now.Add(-45 * time.Minute),
				EffectiveReads: []string{"tools/tillr-drain/"},
				FixerItem:      "fixer-main-c1",
			},
			"go-test-view": {
				CheckID:        "go-test-view",
				Status:         "red",
				GreenCommit:    "c0",
				RedSinceCommit: "c1",
				RedSinceAt:     now.Add(-5 * time.Minute),
				EffectiveReads: []string{"tools/tillr-view/"},
				FixerItem:      "fixer-main-view",
			},
			"whole-tree-unknown": {
				CheckID:        "whole-tree-unknown",
				Status:         "unknown",
				GreenCommit:    "c0",
				RedSinceAt:     now.Add(-60 * time.Minute),
				EffectiveReads: []string{"."},
			},
		},
	}

	// Landed commits: 3 docs commits (unrelated to go-test-drain or go-test-view),
	// 2 drain commits (overlaps go-test-drain -> past cap of 2),
	// 1 view commit (overlaps go-test-view -> below cap of 2, and only 5m red < 30m).
	landed := []LandedCommit{
		{SHA: "c1", ChangedPaths: []string{"docs/a.md"}},
		{SHA: "c2", ChangedPaths: []string{"tools/tillr-drain/drain/loop.go"}},
		{SHA: "c3", ChangedPaths: []string{"docs/b.md"}},
		{SHA: "c4", ChangedPaths: []string{"tools/tillr-view/waiting.go"}},
		{SHA: "c5", ChangedPaths: []string{"docs/c.md"}},
		{SHA: "c6", ChangedPaths: []string{"tools/tillr-drain/redcap/cap.go"}},
	}

	// 1. Unrelated candidate (docs) is allowed even though go-test-drain is past cap
	//    and whole-tree-unknown has status="unknown" with reads=["."].
	if hold := CheckScoped(policy, wm, []string{"docs/guide.md"}, nil, landed, "item-docs", "main", now); hold != nil {
		t.Fatalf("unrelated docs candidate should not be held: %+v", hold)
	}

	// 2. Candidate overlapping go-test-view (1 overlapping landing < 2, 5m < 30m) is allowed.
	if hold := CheckScoped(policy, wm, []string{"tools/tillr-view/status.go"}, nil, landed, "item-view", "main", now); hold != nil {
		t.Fatalf("below-cap view candidate should not be held: %+v", hold)
	}

	// 3. Candidate overlapping go-test-drain (2 overlapping landings >= 2, 45m >= 30m) is held
	//    with OverlappingChecks, OverlappingPaths, FixerItems populated.
	hold := CheckScoped(policy, wm, []string{"tools/tillr-drain/drain/stage.go", "docs/readme.md"}, nil, landed, "item-drain", "main", now)
	if hold == nil {
		t.Fatal("overlapping drain candidate should be held")
	}
	if !slices.Equal(hold.OverlappingChecks, []string{"go-test-drain"}) {
		t.Fatalf("OverlappingChecks = %v, want [go-test-drain]", hold.OverlappingChecks)
	}
	if !slices.Equal(hold.OverlappingPaths, []string{"tools/tillr-drain/drain/stage.go"}) {
		t.Fatalf("OverlappingPaths = %v, want [tools/tillr-drain/drain/stage.go]", hold.OverlappingPaths)
	}
	if !slices.Equal(hold.FixerItems, []string{"fixer-main-c1"}) || hold.FixerItem != "fixer-main-c1" {
		t.Fatalf("FixerItems = %v / FixerItem = %q, want [fixer-main-c1]", hold.FixerItems, hold.FixerItem)
	}
	if hold.LandingsSince != 2 {
		t.Fatalf("LandingsSince = %d, want 2 (unrelated docs/view landings must not count)", hold.LandingsSince)
	}
	if hold.MinutesSince != 45 {
		t.Fatalf("MinutesSince = %d, want 45", hold.MinutesSince)
	}

	// 4. Candidate whose verdict already proved go-test-drain green is allowed.
	if hold := CheckScoped(policy, wm, []string{"tools/tillr-drain/drain/stage.go"}, map[string]bool{"go-test-drain": true}, landed, "item-drain", "main", now); hold != nil {
		t.Fatalf("candidate that proved overlapping red check green should not be held: %+v", hold)
	}

	// 5. Exemptions: fixer-main-*, revert-main-*, disable-main-*, patch/*.
	for _, tc := range []struct {
		item string
		ref  string
	}{
		{"fixer-main-c1", "main"},
		{"revert-main-c1", "main"},
		{"disable-main-c1", "main"},
		{"item-fork", "patch/my-fork"},
		{"item-fork", "refs/heads/patch/my-fork"},
	} {
		if hold := CheckScoped(policy, wm, []string{"tools/tillr-drain/drain/stage.go"}, nil, landed, tc.item, tc.ref, now); hold != nil {
			t.Fatalf("exempt (%q, %q) should not be held: %+v", tc.item, tc.ref, hold)
		}
	}

	// 6. Whole-tree "." check overlaps all non-empty candidates ONLY when status == "red" (OQ-TG1).
	wmWholeRed := heavy.CheckWatermarks{
		Version: 1,
		Checks: map[string]heavy.CheckWatermark{
			"whole-tree-red": {
				CheckID:        "whole-tree-red",
				Status:         "red",
				GreenCommit:    "c0",
				RedSinceCommit: "c1",
				RedSinceAt:     now.Add(-45 * time.Minute),
				EffectiveReads: []string{"."},
				FixerItem:      "fixer-main-whole",
			},
		},
	}
	if hold := CheckScoped(policy, wmWholeRed, []string{"docs/guide.md"}, nil, landed, "item-docs", "main", now); hold == nil {
		t.Fatal("whole-tree '.' check with status=red should hold overlapping candidate")
	}

	// 7. Disabled policy never holds.
	if hold := CheckScoped(RedCapPolicy{Enabled: false, Landings: 1, Minutes: 1}, wmWholeRed, []string{"docs/guide.md"}, nil, landed, "item-docs", "main", now); hold != nil {
		t.Fatalf("disabled policy should not hold: %+v", hold)
	}

	// 8. CheckRepo surfaces a read fault on unreadable/corrupt check-watermarks.json.
	repo := t.TempDir()
	cmd := exec.Command("git", "init", repo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	writePolicyFile(t, repo, `{"red_cap":{"enabled":true,"landings":1}}`)
	gateDir := filepath.Join(repo, ".git", "tillr-gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gateDir, heavy.CheckWatermarksFile), []byte("{corrupt json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckRepo(context.Background(), repo, "", "main", "HEAD", []string{"docs/a.md"}, nil, "item-docs", now); err == nil || !strings.Contains(err.Error(), heavy.CheckWatermarksFile) {
		t.Fatalf("expected read fault on corrupt %s, got %v", heavy.CheckWatermarksFile, err)
	}
}
