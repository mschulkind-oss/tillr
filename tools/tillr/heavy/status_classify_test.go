package heavy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
)

func TestReadStatusUsesClassifier(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	dir, err := Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runPayload, err := json.Marshal(HeavyRun{
		Result: "red",
		Checks: []HeavyCheck{
			{CheckID: "chk-fail-override", Result: "pass"},
			{CheckID: "chk-unavail-override", Result: "pass"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), runPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	prev := classifyCheck
	t.Cleanup(func() { classifyCheck = prev })
	var seen []checkresult.Observation
	classifyCheck = func(o checkresult.Observation) checkresult.Result {
		seen = append(seen, o)
		switch o.Check {
		case "chk-fail-override":
			return checkresult.Result{Outcome: checkresult.Fail, Detail: checkresult.DetailFailed}
		case "chk-unavail-override":
			return checkresult.Result{Outcome: checkresult.Unavailable, Detail: checkresult.DetailUnavailable}
		}
		return checkresult.Classify(o)
	}

	status, err := ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(status.FailingChecks) != 1 || status.FailingChecks[0].CheckID != "chk-fail-override" {
		t.Fatalf("FailingChecks = %+v, want [chk-fail-override]", status.FailingChecks)
	}
	if len(status.UnavailableChecks) != 1 || status.UnavailableChecks[0].CheckID != "chk-unavail-override" {
		t.Fatalf("UnavailableChecks = %+v, want [chk-unavail-override]", status.UnavailableChecks)
	}
	if len(seen) != 2 || seen[0].Source != checkresult.HeavyCheckWord || seen[1].Source != checkresult.HeavyCheckWord {
		t.Fatalf("observations = %+v, want HeavyCheckWord for both checks", seen)
	}
}

func TestReadStatusReportsLiveRunningProofOnlyWhileLocked(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	tip, err := GitOutput(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	faultPayload, _ := json.Marshal(HeavyRun{
		Result: "unknown",
		Detail: "cleanup not acknowledged; checkout retained",
		Checks: []HeavyCheck{},
	})
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), faultPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	runningPayload, _ := json.Marshal(HeavyRunning{
		TipSHA:    tip,
		StartedAt: time.Date(2026, 11, 22, 20, 32, 0, 0, time.UTC),
	})
	if err := os.WriteFile(filepath.Join(dir, RunningFile), runningPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, RunningLockFile), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	// Without an exclusive lock holder, leftover running files do not claim a live proof.
	status, err := ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.Result != "unjudged" || status.Detail != "cleanup not acknowledged; checkout retained" {
		t.Fatalf("unlocked status = %+v, want prior unknown fault", status)
	}

	// Once the exclusive lock is held, ReadStatus reports the running proof instead.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	status, err = ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.Result != "unjudged" || status.Detail != "proving "+tip[:12] {
		t.Fatalf("locked status = %+v, want unproved trunk with running diagnostic %s", status, tip[:12])
	}
}

func TestReadStatusClearsRunFailureSupersededByGreenWatermark(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	red := gitTestOutput(t, ctx, root, "rev-parse", "HEAD")
	for _, args := range [][]string{
		{"commit", "--allow-empty", "-m", "fix failed check"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	green := gitTestOutput(t, ctx, root, "rev-parse", "HEAD")
	cmd := exec.CommandContext(ctx, "git", "-C", root, "update-ref", "refs/tillr/green", green)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update green ref: %v: %s", err, out)
	}

	dir, err := Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runRaw, err := json.Marshal(HeavyRun{
		Result: "red",
		TipSHA: red,
		Checks: []HeavyCheck{{CheckID: "go-heavy", Result: "fail", FirstRedLanding: red}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), runRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	wmRaw, err := json.Marshal(CheckWatermarks{
		Version: CheckWatermarksVersion,
		Trunk:   Trunk{TipSHA: green, GreenSHA: green, Green: true},
		Checks: map[string]CheckWatermark{
			"go-heavy": {CheckID: "go-heavy", Status: "green", GreenCommit: green, LastJudgedCommit: green},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, CheckWatermarksFile), wmRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	status, err := ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.Result != "green" || len(status.FailingChecks) != 0 {
		t.Fatalf("status = %+v, want green with no failing checks", status)
	}
	if len(status.Watermarks) != 1 || status.Watermarks[0].Status != "green" || status.Watermarks[0].GreenCommit != green {
		t.Fatalf("watermarks = %+v, want green at %s", status.Watermarks, green)
	}
}

func gitTestOutput(t *testing.T, ctx context.Context, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestReadStatusPopulatesDisabledCount(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	status, err := ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.DisabledCount != 0 {
		t.Fatalf("DisabledCount without file = %d, want 0", status.DisabledCount)
	}

	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "gate", "disabled-tests.json"), []byte(`{"version":1,"disabled":[{"selector":"fast-sample","source":"hand"},{"selector":"go-test:tools/m:example.com/m:TestA","source":"trunk-proof"}]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "."},
		{"commit", "-m", "add disabled tests"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	status, err = ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.DisabledCount != 2 {
		t.Fatalf("DisabledCount = %d, want 2", status.DisabledCount)
	}
}

func TestReadStatusRecordsGateTierOnFirstRedLanding(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	tip, err := GitOutput(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "fast-doc.json"), []byte(`{"id":"fast-doc","scope":"tree","tier":"fast"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "heavy-suite.json"), []byte(`{"id":"heavy-suite","scope":"tree","tier":"heavy"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	dir, err := Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runPayload, err := json.Marshal(HeavyRun{
		Result: "red",
		TipSHA: tip,
		Checks: []HeavyCheck{
			{CheckID: "fast-doc", Result: "fail", FirstRedLanding: tip},
			{CheckID: "heavy-suite", Result: "fail", FirstRedLanding: tip},
			{CheckID: "undeclared-check", Result: "fail", FirstRedLanding: tip},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), runPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	status, err := ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(status.FailingChecks) != 2 {
		t.Fatalf("FailingChecks = %+v, want 2 live failures", status.FailingChecks)
	}
	gotTiers := map[string]string{}
	for _, c := range status.FailingChecks {
		gotTiers[c.CheckID] = c.Tier
	}
	if gotTiers["fast-doc"] != "fast" || gotTiers["heavy-suite"] != "heavy" {
		t.Fatalf("tiers = %+v, want fast-doc=fast, heavy-suite=heavy", gotTiers)
	}

	if got := status.RedEvidence; len(got) != 3 || got[2] != (RedCheckEvidence{CheckID: "undeclared-check", State: "out-of-catalog"}) {
		t.Fatalf("red evidence = %+v, want undeclared-check out-of-catalog", got)
	}

	// Also verify watermark fallback populates Tier and FirstRedLanding.
	if err := os.Remove(filepath.Join(dir, "heavy.json")); err != nil {
		t.Fatal(err)
	}
	wmPayload, err := json.Marshal(CheckWatermarks{
		Version:   CheckWatermarksVersion,
		UpdatedAt: time.Now().UTC(),
		Checks: map[string]CheckWatermark{
			"heavy-suite": {
				CheckID:        "heavy-suite",
				Status:         "red",
				RedSinceCommit: tip,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, CheckWatermarksFile), wmPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	status, err = ReadStatus(ctx, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Watermarks) != 1 || status.Watermarks[0].Tier != "heavy" {
		t.Fatalf("Watermarks = %+v, want tier=heavy", status.Watermarks)
	}
	if len(status.FailingChecks) != 1 || status.FailingChecks[0].Tier != "heavy" || status.FailingChecks[0].FirstRedLanding != tip {
		t.Fatalf("FailingChecks from watermark = %+v, want tier=heavy and first_red_landing=%s", status.FailingChecks, tip)
	}
}
