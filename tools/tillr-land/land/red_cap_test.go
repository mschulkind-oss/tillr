package land_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Fixture Author",
		"GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_COMMITTER_NAME=Fixture Committer",
		"GIT_COMMITTER_EMAIL=fixture@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLandRedCapScopedAndFault(t *testing.T) {
	dir := scratch(t)
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "init", "-b", "main")
	gitCmd(t, repo, "config", "user.name", "Fixture User")
	gitCmd(t, repo, "config", "user.email", "fixture@example.com")
	// Use a global-like gitconfig via GIT_CONFIG_GLOBAL? Actually Trunk.LandingIdentity rejects repo-local user.name/email!
	// Unset repo-local and set HOME gitconfig in dir.
	gitCmd(t, repo, "config", "--unset", "user.name")
	gitCmd(t, repo, "config", "--unset", "user.email")
	home := filepath.Join(dir, "home")
	writeTestFile(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = Fixture User\n\temail = fixture@example.com\n")
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))

	writeTestFile(t, filepath.Join(repo, "pkg/a/a.go"), "package a\n")
	writeTestFile(t, filepath.Join(repo, "docs/guide.md"), "# guide\n")
	writeTestFile(t, filepath.Join(repo, "config/tillr/gate-policy.json"), `{"landing_strategy":"after-merge","red_cap":{"enabled":true,"landings":1,"minutes":30}}`)
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-m", "initial")
	baseSHA := gitCmd(t, repo, "rev-parse", "HEAD")

	// Advance trunk by 1 overlapping commit in pkg/a/.
	writeTestFile(t, filepath.Join(repo, "pkg/a/a.go"), "package a\n// trunk 1\n")
	gitCmd(t, repo, "add", "pkg/a/a.go")
	gitCmd(t, repo, "commit", "-m", "trunk change in pkg/a")
	tipSHA := gitCmd(t, repo, "rev-parse", "HEAD")

	now := time.Now().UTC()
	wm := heavy.CheckWatermarks{
		Version:   heavy.CheckWatermarksVersion,
		UpdatedAt: now,
		Checks: map[string]heavy.CheckWatermark{
			"check-a": {
				CheckID:        "check-a",
				Status:         "red",
				GreenCommit:    baseSHA,
				RedSinceCommit: tipSHA,
				RedSinceAt:     now.Add(-45 * time.Minute),
				EffectiveReads: []string{"pkg/a/"},
				FixerItem:      "fixer-main-a",
			},
		},
	}
	wmBytes, err := json.Marshal(wm)
	if err != nil {
		t.Fatal(err)
	}
	wmPath := filepath.Join(repo, ".git", "tillr-gate", heavy.CheckWatermarksFile)
	writeTestFile(t, wmPath, string(wmBytes))

	s, err := store.Open(context.Background(), filepath.Join(dir, "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	trunk, err := land.OpenTrunk(repo)
	if err != nil {
		t.Fatal(err)
	}

	makeCand := func(branch, file, content string) (string, string) {
		gitCmd(t, repo, "checkout", "-b", branch, baseSHA)
		writeTestFile(t, filepath.Join(repo, file), content)
		gitCmd(t, repo, "add", file)
		gitCmd(t, repo, "commit", "-m", "cand "+branch)
		head := gitCmd(t, repo, "rev-parse", "HEAD")
		tree := gitCmd(t, repo, "rev-parse", "HEAD^{tree}")
		gitCmd(t, repo, "checkout", "main")
		return head, tree
	}

	// 1. Unrelated docs candidate lands despite check-a being red-capped.
	docsHead, docsTree := makeCand("cand-docs", "docs/guide.md", "# updated guide\n")
	resDocs, err := land.Land(context.Background(), s, trunk, land.LandingRequest{
		ItemID: "item-docs", RunID: "run-docs", BaseRef: "main", BaseSHA: baseSHA, HeadSHA: docsHead,
		Verdict: land.Verdict{VerdictID: "v-docs", PlanID: "p", RegistryDigest: "d", BaseSHA: baseSHA, TreeSHA: docsTree, Result: land.VerdictPass},
		At:      now,
		CapNow:  func() time.Time { return now },
	})
	if err != nil || resDocs.Result != land.ResultLanded {
		t.Fatalf("unrelated docs candidate should land: res=%+v err=%v", resDocs, err)
	}

	// 2. Overlapping pkg/a candidate without check-a pass in verdict is refused with ReasonRedCap.
	aHead, aTree := makeCand("cand-a-held", "pkg/a/other.go", "package a\n")
	resHeld, err := land.Land(context.Background(), s, trunk, land.LandingRequest{
		ItemID: "item-a-held", RunID: "run-a-held", BaseRef: "main", BaseSHA: baseSHA, HeadSHA: aHead,
		Verdict: land.Verdict{VerdictID: "v-a-held", PlanID: "p", RegistryDigest: "d", BaseSHA: baseSHA, TreeSHA: aTree, Result: land.VerdictPass},
		At:      now,
		CapNow:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("expected refusal, got err=%v", err)
	}
	if resHeld.Result != land.ResultRefused || resHeld.Reason != land.ReasonRedCap || resHeld.RedCap == nil {
		t.Fatalf("expected ReasonRedCap refusal, got %+v", resHeld)
	}
	if !slices.Equal(resHeld.RedCap.OverlappingChecks, []string{"check-a"}) ||
		!slices.Equal(resHeld.RedCap.OverlappingPaths, []string{"pkg/a/other.go"}) ||
		!slices.Equal(resHeld.RedCap.FixerItems, []string{"fixer-main-a"}) {
		t.Fatalf("RedCap fields = %+v", resHeld.RedCap)
	}

	// 3. Overlapping pkg/a candidate whose verdict already proved check-a green lands.
	aProvedHead, aProvedTree := makeCand("cand-a-proved", "pkg/a/proved.go", "package a\n")
	resProved, err := land.Land(context.Background(), s, trunk, land.LandingRequest{
		ItemID: "item-a-proved", RunID: "run-a-proved", BaseRef: "main", BaseSHA: baseSHA, HeadSHA: aProvedHead,
		Verdict: land.Verdict{
			VerdictID: "v-a-proved", PlanID: "p", RegistryDigest: "d", BaseSHA: baseSHA, TreeSHA: aProvedTree, Result: land.VerdictPass,
			Checks: []land.VerdictCheck{{CheckID: "check-a", Result: land.VerdictPass}},
		},
		At:     now,
		CapNow: func() time.Time { return now },
	})
	if err != nil || resProved.Result != land.ResultLanded {
		t.Fatalf("candidate proving overlapping red check green should land: res=%+v err=%v", resProved, err)
	}

	// 4. Corrupt check-watermarks.json surfaces a read fault (error) without landing.
	writeTestFile(t, wmPath, "{corrupt json")
	corruptHead, corruptTree := makeCand("cand-corrupt", "pkg/a/corrupt.go", "package a\n")
	_, err = land.Land(context.Background(), s, trunk, land.LandingRequest{
		ItemID: "item-corrupt", RunID: "run-corrupt", BaseRef: "main", BaseSHA: baseSHA, HeadSHA: corruptHead,
		Verdict: land.Verdict{VerdictID: "v-corrupt", PlanID: "p", RegistryDigest: "d", BaseSHA: baseSHA, TreeSHA: corruptTree, Result: land.VerdictPass},
		At:      now,
		CapNow:  func() time.Time { return now },
	})
	if err == nil || !strings.Contains(err.Error(), heavy.CheckWatermarksFile) {
		t.Fatalf("expected read fault on corrupt %s, got %v", heavy.CheckWatermarksFile, err)
	}
}
