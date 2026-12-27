package heavyrun

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestDeriveGlobalGreenFromCheckWatermarks(t *testing.T) {
	ctx := context.Background()
	root, tip1 := heavyRepo(t)
	dir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeDecl := func(id string, reads []string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"id":         id,
			"label":      id,
			"command":    []string{"true"},
			"scope":      "tree",
			"tier":       "heavy",
			"budget_ms":  100,
			"timeout_ms": 1000,
			"reads":      reads,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checksDir, id+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeDecl("chk-a", []string{"a/"})
	writeDecl("chk-b", []string{"b/"})
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "checks")
	tip1 = heavyGit(t, root, "rev-parse", "HEAD")

	now := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	runner := heavyFixture(t, root, func(jctx context.Context, _ string, _ string) ([]HeavyCheck, error) {
		c1 := HeavyCheck{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}}
		if err := SaveHeavyCheck(jctx, c1); err != nil {
			return nil, err
		}
		c2 := HeavyCheck{CheckID: "chk-b", Result: "fail", Reads: []string{"b/"}}
		if err := SaveHeavyCheck(jctx, c2); err != nil {
			return nil, err
		}
		return []HeavyCheck{c1, c2}, nil
	})
	runner.Now = func() time.Time { return now }

	// 1. chk-b has empty green_commit: refs/tillr/green and green.json must not advance.
	if _, err := runner.RunAttempt(ctx, ""); err != nil {
		t.Fatalf("RunAttempt tip1: %v", err)
	}
	if got, err := heavy.Green(ctx, root); err != nil || got != "" {
		t.Fatalf("Green with empty chk-b = %q, %v; want empty", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "green.json")); !os.IsNotExist(err) {
		t.Fatalf("green.json must not exist when chk-b has empty green_commit")
	}

	// 2. Proving chk-b at tip1 advances refs/tillr/green and green.json to tip1.
	if err := runner.RecordCheckProof(ctx, tip1, []HeavyCheck{{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}}); err != nil {
		t.Fatalf("RecordCheckProof tip1: %v", err)
	}
	if got, err := heavy.Green(ctx, root); err != nil || got != tip1 {
		t.Fatalf("Green after both pass at tip1 = %q, %v; want %s", got, err, tip1)
	}
	rawGreen, err := os.ReadFile(filepath.Join(dir, "green.json"))
	if err != nil {
		t.Fatalf("reading green.json: %v", err)
	}
	var gp heavy.GreenProof
	if err := json.Unmarshal(rawGreen, &gp); err != nil || gp.Commit != tip1 {
		t.Fatalf("green.json = %+v, err=%v; want commit %s", gp, err, tip1)
	}

	// 3. Advance trunk to tip2 then tip3 touching b/ so chk-b does not carry forward.
	// chk-a proves at tip3, chk-b proves at tip2 -> oldest is tip2.
	if err := os.MkdirAll(filepath.Join(root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b", "f.txt"), []byte("c2"), 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "c2")
	tip2 := heavyGit(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "b", "f.txt"), []byte("c3"), 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "c3")
	tip3 := heavyGit(t, root, "rev-parse", "HEAD")
	if err := runner.RecordCheckProof(ctx, tip3, []HeavyCheck{{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}}}); err != nil {
		t.Fatalf("RecordCheckProof chk-a tip3: %v", err)
	}
	// chk-b is still at tip1, so global green stays at tip1.
	if got, err := heavy.Green(ctx, root); err != nil || got != tip1 {
		t.Fatalf("Green while chk-b at tip1 = %q, %v; want %s", got, err, tip1)
	}
	if err := runner.RecordCheckProof(ctx, tip2, []HeavyCheck{{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}}); err != nil {
		t.Fatalf("RecordCheckProof chk-b tip2: %v", err)
	}
	if got, err := heavy.Green(ctx, root); err != nil || got != tip2 {
		t.Fatalf("Green when oldest is tip2 = %q, %v; want %s", got, err, tip2)
	}
	rawGreen, err = os.ReadFile(filepath.Join(dir, "green.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawGreen, &gp); err != nil || gp.Commit != tip2 {
		t.Fatalf("green.json at tip2 = %+v, err=%v; want commit %s", gp, err, tip2)
	}

	// 4. Not strictly newer (older tip1) must not regress refs/tillr/green.
	if err := runner.RecordCheckProof(ctx, tip1, []HeavyCheck{{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}}); err != nil {
		t.Fatalf("RecordCheckProof older tip1: %v", err)
	}
	if got, err := heavy.Green(ctx, root); err != nil || got != tip2 {
		t.Fatalf("Green regressed to %q, want %s", got, tip2)
	}

	// 5. Proving chk-b at tip3 advances global green to tip3.
	if err := runner.RecordCheckProof(ctx, tip3, []HeavyCheck{{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}}); err != nil {
		t.Fatalf("RecordCheckProof chk-b tip3: %v", err)
	}
	if got, err := heavy.Green(ctx, root); err != nil || got != tip3 {
		t.Fatalf("Green at tip3 = %q, %v; want %s", got, err, tip3)
	}
}

func writeHeavyWatermarkTestDeclaration(t *testing.T, root, dir, id string) {
	t.Helper()
	dir = filepath.Join(root, dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(`{"scope":"tree","tier":"heavy","id":"`+id+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDeriveGlobalGreenUsesTrunkDeclarations(t *testing.T) {
	ctx := context.Background()
	const checksDir = "tools/gate/checks"
	t.Run("required check only on trunk blocks advancement", func(t *testing.T) {
		root, _ := heavyRepo(t)
		writeHeavyWatermarkTestDeclaration(t, root, checksDir, "old")
		base := heavyCommit(t, root, "old check")
		heavyGit(t, root, "update-ref", GreenRef, base)
		writeHeavyWatermarkTestDeclaration(t, root, checksDir, "new")
		tip := heavyCommit(t, root, "new check on trunk")
		heavyGit(t, root, "checkout", "--detach", base)
		runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "old", Result: "pass"}}, nil
		})
		if _, err := runner.RunAttempt(ctx, ""); err != nil {
			t.Fatal(err)
		}
		if got := heavyGit(t, root, "rev-parse", GreenRef); got != base {
			t.Fatalf("green ref with unproved new check = %s, want %s", got, base)
		}
		if err := runner.RecordCheckProof(ctx, tip, []HeavyCheck{{CheckID: "new", Result: "pass"}}); err != nil {
			t.Fatal(err)
		}
		if got := heavyGit(t, root, "rev-parse", GreenRef); got != tip {
			t.Fatalf("green ref after both checks pass = %s, want %s", got, tip)
		}
	})
	t.Run("extra check only in caller checkout does not block", func(t *testing.T) {
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		// Trunk's configured checks directory differs from the caller's.
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[gate]\nchecks_dir = \"trunk-checks\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeHeavyWatermarkTestDeclaration(t, root, "trunk-checks", "old")
		tip := heavyCommit(t, root, "configure trunk checks")
		heavyGit(t, root, "checkout", "--detach", base)
		writeHeavyWatermarkTestDeclaration(t, root, checksDir, "old")
		writeHeavyWatermarkTestDeclaration(t, root, checksDir, "off-trunk")
		heavyCommit(t, root, "off-trunk check")
		dir, err := HeavyDirectory(ctx, root)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		wm := heavy.CheckWatermarks{Checks: map[string]heavy.CheckWatermark{
			"old": {CheckID: "old", Status: "green", GreenCommit: tip},
		}}
		if got, err := DeriveGlobalGreen(ctx, root, dir, "main", wm, time.Now()); err != nil || got != tip {
			t.Fatalf("derived green = %q, %v; want %s", got, err, tip)
		}
		if got := heavyGit(t, root, "rev-parse", GreenRef); got != tip {
			t.Fatalf("green ref = %s, want %s", got, tip)
		}
	})
}

func TestHeavyRunnerReportsAndRepairsCorruptWatermarks(t *testing.T) {
	var log bytes.Buffer
	ctx := withHeavyDiagWriter(context.Background(), &log)
	root, base := heavyRepo(t)
	writeHeavyWatermarkTestDeclaration(t, root, "tools/gate/checks", "passes")
	writeHeavyWatermarkTestDeclaration(t, root, "tools/gate/checks", "fails")
	tip := heavyCommit(t, root, "declare checks")
	dir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, heavy.CheckWatermarksFile)
	corrupt := `{"version":1,"checks":{"fails":{"status":"green","green_commit":"` + base + `"}},`
	if err := os.WriteFile(path, []byte(corrupt), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		if !strings.Contains(log.String(), "check-watermarks.json read fault: corrupt check-watermarks.json") {
			t.Fatalf("read fault not reported before proof: %q", log.String())
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != corrupt {
			t.Fatalf("corrupt file was replaced before judging: %s, %v", raw, err)
		}
		return []HeavyCheck{{CheckID: "passes", Result: "pass"}, {CheckID: "fails", Result: "fail"}}, nil
	})
	if _, err := runner.RunAttempt(ctx, ""); err != nil {
		t.Fatal(err)
	}
	wm, err := heavy.ReadCheckWatermarks(ctx, root, dir, "", nil)
	if err != nil {
		t.Fatalf("rebuilt watermark ledger is invalid: %v", err)
	}
	if got := wm.Checks["passes"]; got.Status != "green" || got.GreenCommit != tip || got.CarriedFrom != "" {
		t.Fatalf("passing check watermark = %+v, want fresh green at %s", got, tip)
	}
	if got := wm.Checks["fails"]; got.Status != "red" || got.GreenCommit != "" || got.LastJudgedCommit != tip {
		t.Fatalf("failing check watermark = %+v, want red measured at %s without prior green", got, tip)
	}
	if got, err := heavy.Green(ctx, root); err != nil || got != "" {
		t.Fatalf("green ref from corrupt evidence = %q, %v; want empty", got, err)
	}
}

func TestRecordCheckProofClosesNamedSelectorParentWatermark(t *testing.T) {
	const parent = "go-test-suite"
	const first = "go-test:tools/suite:./pkg:TestFirst"
	const second = "go-test:tools/suite:./pkg:TestSecond"
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		proofs     int
		stale      bool
		aggregate  bool
		incomplete bool
		wantGreen  bool
	}{
		{name: "all on current tree", proofs: 2, wantGreen: true},
		{name: "partial", proofs: 1},
		{name: "one pass on earlier tree", proofs: 2, stale: true},
		{name: "separate aggregate failure", proofs: 2, aggregate: true},
		{name: "incomplete named inventory", proofs: 2, incomplete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := heavyRepo(t)
			writeHeavyWatermarkTestDeclaration(t, root, "tools/gate/checks", parent)
			base := heavyCommit(t, root, "base")
			runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
				t.Fatal("targeted proof must not invoke the heavy judge")
				return nil, nil
			})
			if _, err := runner.RecordCheckProofAndDerive(ctx, base, []HeavyCheck{{CheckID: parent, Result: "pass"}}); err != nil {
				t.Fatal(err)
			}
			red := heavyCommit(t, root, "red")
			checks := []HeavyCheck{{CheckID: first, ParentCheckID: parent, Result: "fail"}, {CheckID: second, ParentCheckID: parent, Result: "fail"}}
			if err := runner.RecordCheckWatermarks(ctx, red, append([]HeavyCheck{{CheckID: parent, Result: "fail"}}, checks...)); err != nil {
				t.Fatal(err)
			}
			if tc.incomplete {
				checks[0].Detail = "Go test inventory incomplete: unexecuted shard"
			}
			if tc.aggregate {
				checks = append(checks, HeavyCheck{CheckID: parent, Result: "fail"})
			}
			dir, err := HeavyDirectory(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			if err := PublishHeavyJSON(dir, "heavy.json", HeavyRun{TipSHA: red, Result: "red", Checks: checks}); err != nil {
				t.Fatal(err)
			}
			intermediate := heavyCommit(t, root, "intermediate")
			tip := heavyCommit(t, root, "repaired")
			for i, id := range []string{first, second}[:tc.proofs] {
				commit := tip
				if i == 0 && tc.stale {
					commit = intermediate
				}
				if _, err := runner.RecordCheckProofAndDerive(ctx, commit, []HeavyCheck{{CheckID: id, Result: "pass"}}); err != nil {
					t.Fatal(err)
				}
			}
			wm, err := heavy.ReadCheckWatermarks(ctx, root, dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus, wantRef := "red", base
			if tc.wantGreen {
				wantStatus, wantRef = "green", tip
			}
			if got := wm.Checks[parent]; got.Status != wantStatus || got.GreenCommit != wantRef || got.Presumptive != tc.wantGreen {
				t.Fatalf("parent = %+v, want %s with green commit %s", got, wantStatus, wantRef)
			}
			if got := heavyGit(t, root, "rev-parse", heavy.GreenRef); got != wantRef {
				t.Fatalf("green ref = %s, want %s", got, wantRef)
			}
		})
	}
}
