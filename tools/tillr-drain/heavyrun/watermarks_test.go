package heavyrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func TestHeavyRunnerWritesWatermarksPerCheckAndRejectsUnauthorized(t *testing.T) {
	ctx := context.Background()
	root, tip1 := heavyRepo(t)
	dir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	wmPath := filepath.Join(dir, heavy.CheckWatermarksFile)

	// 1. Unauthorized HeavyRunner (no LoopLock) must refuse to write check-watermarks.json.
	unauthorized := HeavyRunner{
		Root:  root,
		Work:  filepath.Join(scratchUnderDurable(t), "unauth-wt"),
		Trunk: "refs/heads/main",
		Judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "chk-a", Result: "pass"}}, nil
		},
	}
	if _, err := unauthorized.RunAttempt(ctx, ""); err == nil {
		t.Fatalf("expected unauthorized RunAttempt to fail")
	}
	if err := unauthorized.RecordCheckProof(ctx, tip1, []HeavyCheck{{CheckID: "chk-a", Result: "pass"}}); err == nil {
		t.Fatalf("expected unauthorized RecordCheckProof to fail")
	}
	if _, err := os.Stat(wmPath); !os.IsNotExist(err) {
		t.Fatalf("unauthorized runner must not create %s", wmPath)
	}

	// 2. Authorized HeavyRunner writes check-watermarks.json on each individual check completion.
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	runner := heavyFixture(t, root, func(jctx context.Context, _ string, _ string) ([]HeavyCheck, error) {
		c1 := HeavyCheck{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}}
		if err := SaveHeavyCheck(jctx, c1); err != nil {
			return nil, err
		}
		// Verify check-watermarks.json is already written after the first check completes.
		raw, err := os.ReadFile(wmPath)
		if err != nil {
			t.Fatalf("reading %s after first check: %v", wmPath, err)
		}
		var mid heavy.CheckWatermarks
		if err := json.Unmarshal(raw, &mid); err != nil {
			t.Fatalf("unmarshaling mid %s: %v", wmPath, err)
		}
		if got := mid.Checks["chk-a"]; got.Status != "green" || got.GreenCommit != tip1 {
			t.Fatalf("mid chk-a = %+v, want green at %s", got, tip1)
		}

		c2 := HeavyCheck{
			CheckID:       "chk-b",
			Result:        "fail",
			Reads:         []string{"b/"},
			ObservedReads: []string{"b/sub/"},
			FailingUnits:  []string{"b/sub:TestFail"},
		}
		if err := SaveHeavyCheck(jctx, c2); err != nil {
			return nil, err
		}
		c3 := HeavyCheck{CheckID: "chk-c", Result: "error", Reads: []string{"c/"}}
		if err := SaveHeavyCheck(jctx, c3); err != nil {
			return nil, err
		}
		return []HeavyCheck{c1, c2, c3}, nil
	})
	runner.Now = func() time.Time { return now }

	if _, err := runner.RunAttempt(ctx, ""); err != nil {
		t.Fatalf("authorized RunAttempt: %v", err)
	}

	raw, err := os.ReadFile(wmPath)
	if err != nil {
		t.Fatalf("reading %s: %v", wmPath, err)
	}
	var wm heavy.CheckWatermarks
	if err := json.Unmarshal(raw, &wm); err != nil {
		t.Fatal(err)
	}
	if wm.Checks["chk-a"].Status != "green" || wm.Checks["chk-a"].GreenCommit != tip1 {
		t.Fatalf("chk-a = %+v", wm.Checks["chk-a"])
	}
	if wm.Checks["chk-b"].Status != "red" || wm.Checks["chk-b"].RedSinceCommit != tip1 || len(wm.Checks["chk-b"].ObservedReads) != 1 || len(wm.Checks["chk-b"].FailingUnits) != 1 {
		t.Fatalf("chk-b = %+v", wm.Checks["chk-b"])
	}
	if wm.Checks["chk-c"].Status != "unknown" || wm.Checks["chk-c"].GreenCommit != "" {
		t.Fatalf("chk-c = %+v", wm.Checks["chk-c"])
	}

	// 3. Authorized RecordCheckProof advances chk-b on fixer/revert landing without running chk-c.
	tip2 := heavyCommit(t, root, "fix-b")
	if err := runner.RecordCheckProof(ctx, tip2, []HeavyCheck{{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}}); err != nil {
		t.Fatalf("RecordCheckProof: %v", err)
	}
	raw, err = os.ReadFile(wmPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &wm); err != nil {
		t.Fatal(err)
	}
	if wm.Checks["chk-b"].Status != "green" || wm.Checks["chk-b"].GreenCommit != tip2 || wm.Checks["chk-b"].RedSinceCommit != "" {
		t.Fatalf("chk-b after RecordCheckProof = %+v", wm.Checks["chk-b"])
	}
}

func TestWatermarkCarryForwardInHeavyRunner(t *testing.T) {
	ctx := context.Background()
	root, tip1 := heavyRepo(t)
	dir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)

	// Run at tip1: chk-a (reads a/) passes, chk-b (reads value) fails.
	runner := heavyFixture(t, root, func(_ context.Context, _ string, _ string) ([]HeavyCheck, error) {
		return []HeavyCheck{
			{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}},
			{CheckID: "chk-b", Result: "fail", Reads: []string{"value"}},
		}, nil
	})
	runner.Now = func() time.Time { return now }
	if _, err := runner.RunAttempt(ctx, ""); err != nil {
		t.Fatalf("RunAttempt tip1: %v", err)
	}

	// Commit disjoint change to docs/ only -> tip2.
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "note.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "docs")
	tip2 := heavyGit(t, root, "rev-parse", "HEAD")

	// LoadWatermarkState at tip2 carries chk-a forward to tip2 while leaving chk-b red.
	ws, err := LoadWatermarkState(ctx, root, dir, "", tip2, runner.Now)
	if err != nil {
		t.Fatalf("LoadWatermarkState: %v", err)
	}
	if got := ws.Watermarks.Checks["chk-a"]; got.Status != "green" || got.GreenCommit != tip2 || got.CarriedFrom != tip1 {
		t.Fatalf("chk-a after carry-forward = %+v, want green at %s carried from %s", got, tip2, tip1)
	}
	if got := ws.Watermarks.Checks["chk-b"]; got.Status != "red" || got.RedSinceCommit != tip1 {
		t.Fatalf("chk-b should remain red from %s: got %+v", tip1, got)
	}
}
