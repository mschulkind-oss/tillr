package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type predispatchTestSteps struct {
	Steps
	fn func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error)
}

func (s *predispatchTestSteps) JudgeRequired(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
	return s.fn(ctx, dir, checkID, selector)
}

type predispatchSpyStager struct {
	next   Stager
	staged []StageSpec
}

func (s *predispatchSpyStager) Stage(ctx context.Context, spec StageSpec) error {
	s.staged = append(s.staged, spec)
	if s.next != nil {
		return s.next.Stage(ctx, spec)
	}
	return nil
}

func seedPredispatchFixer(t *testing.T, f refusalLoopFixture, fixerID, redSHA, criteriaText string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		env, err := buildFixtureItemEnvelope(fixerID, "fix trunk", StateInQueue, criteriaText, []string{"tools/tillr-drain/drain/"})
		if err != nil {
			return err
		}
		if _, err := item.ApplyFiledWithSource(context.Background(), tx, env, Utility, item.IntakeSourceGenerated); err != nil {
			return err
		}
		return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{
			"fixer_item": fixerID,
			"red_sha":    redSHA,
		}, time.Now().UTC())
	})
}

func buildFixtureItemEnvelope(id, title, state, criteriaText string, allowed []string) (record.Envelope, error) {
	payload, err := json.Marshal(map[string]any{
		"item_id":       id,
		"title":         title,
		"state":         state,
		"blocked_by":    []string{},
		"rank":          TrunkFixerRank,
		"allowed_paths": allowed,
		"seat":          TrunkFixerSeat,
		"criteria": []map[string]string{{
			"criterion_id": "trunk-green",
			"text":         criteriaText,
			"state":        "not-done",
		}},
	})
	if err != nil {
		return record.Envelope{}, err
	}
	return record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "item-" + id,
		Producer:      record.Producer{System: record.System, Utility: Utility, Version: Version},
		CreatedAt:     time.Now().UTC(),
		Payload:       payload,
	}, nil
}

func TestPreDispatchTipVerification_UnchangedTipSkipsReplay(t *testing.T) {
	f, l, _, red := fixerRoutingFixture(t)
	ctx := context.Background()
	var calls int
	l.cfg.Steps = &predispatchTestSteps{
		Steps: l.cfg.Steps,
		fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
			calls++
			return HeavyCheck{CheckID: checkID, Result: "fail"}, nil
		},
	}
	spy := &predispatchSpyStager{next: l.cfg.Stage}
	l.cfg.Stage = spy

	sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestAlpha"
	fixerID := TrunkFixerID(red)
	// Ensure red is the current trunk tip.
	if tip := runGit(t, f.root, "rev-parse", TrunkRef); tip != red {
		t.Fatalf("unexpected tip %s != %s", tip, red)
	}
	d := Decision{
		Action:     ActionDispatch,
		ItemID:     fixerID,
		LaneID:     "lane-1",
		RunRequest: &run.Request{RunID: "run-unchanged-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"},
	}
	// Override criteria to name a go-test selector.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+sel+")", fixerID); err != nil {
			return err
		}
		return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
	})

	staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if calls != 0 {
		t.Fatalf("expected 0 replay subprocesses on unchanged tip, got %d", calls)
	}
	if len(staged) != 1 || len(spy.staged) != 1 {
		t.Fatalf("expected 1 staged dispatch, got staged=%d spy=%d", len(staged), len(spy.staged))
	}
}

func TestPreDispatchTipVerification_FullPassNonDisabledClosesAndReleasesWaiter(t *testing.T) {
	f, l, _, red := fixerRoutingFixture(t)
	ctx := context.Background()
	sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestBeta"
	fixerID := TrunkFixerID(red)

	// Add a held waiter waiting on fixerID.
	const waiterID = "item-waiter-1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+sel+")", fixerID); err != nil {
			return err
		}
		if err := appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now()); err != nil {
			return err
		}
		env, err := buildFixtureItemEnvelope(waiterID, "ordinary item", StateBlocked, "passes gate", []string{"base.txt"})
		if err != nil {
			return err
		}
		if _, err := item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated); err != nil {
			return err
		}
		_, err = item.SetState(ctx, tx, waiterID, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "item:" + fixerID, Reason: RefusalTrunkAlreadyRed + ": " + sel})
		return err
	})

	// Advance main past red.
	writeForkFile(t, filepath.Join(f.root, "base.txt"), "repaired on trunk\n")
	runGit(t, f.root, "commit", "-qam", "fix: repair beta")
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)

	var checkedDir string
	var gotRepairKey bool
	l.cfg.Steps = &predispatchTestSteps{
		Steps: l.cfg.Steps,
		fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
			checkedDir = dir
			gotRepairKey, _ = ctx.Value(heavyRepairKey{}).(bool)
			if checkID != sel {
				t.Fatalf("unexpected checkID %q, want %q", checkID, sel)
			}
			// Verify isolated detached worktree at newTip (not lane-1!).
			if gotTip := runGit(t, dir, "rev-parse", "HEAD"); gotTip != newTip {
				t.Fatalf("verification worktree HEAD = %s, want %s", gotTip, newTip)
			}
			if dir == l.laneTarget("lane-1") {
				t.Fatal("verification mutated worker lane instead of isolated detached worktree")
			}
			return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
		},
	}
	spy := &predispatchSpyStager{next: l.cfg.Stage}
	l.cfg.Stage = spy

	d := Decision{
		Action:     ActionDispatch,
		ItemID:     fixerID,
		LaneID:     "lane-1",
		RunRequest: &run.Request{RunID: "run-fullpass-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"},
	}
	staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 0 || len(spy.staged) != 0 {
		t.Fatalf("expected 0 worker runs on full pass, got staged=%d spy=%d", len(staged), len(spy.staged))
	}
	if checkedDir == "" || !gotRepairKey {
		t.Fatalf("expected JudgeRequired with heavyRepairKey, checkedDir=%q gotRepairKey=%v", checkedDir, gotRepairKey)
	}

	// Verify fixer state is resolved-elsewhere, drain.fixer-proved recorded, trunk-repair.json written, and waiter releases.
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&state); err != nil {
			return err
		}
		if state != StateResolvedElsewhere {
			t.Fatalf("fixer state = %q, want %q", state, StateResolvedElsewhere)
		}
		proof, err := fixerProvedProof(r, fixerID)
		if err != nil || proof == nil || proof.Green != newTip {
			t.Fatalf("fixerProvedProof = %+v, %v; want Green=%s", proof, err, newTip)
		}
		released, err := l.repairedTrunkWaiter(ctx, r, waiterID, fixerID, StateInQueue, false)
		if err != nil || released != StateInQueue {
			t.Fatalf("repairedTrunkWaiter = %q, %v; want %q", released, err, StateInQueue)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recordedRepair, err := fixer.RecordedTrunkRepair(ctx, f.root, newTip)
	if err != nil || recordedRepair != newTip {
		t.Fatalf("RecordedTrunkRepair = %q, %v; want %s", recordedRepair, err, newTip)
	}
}

func TestPreDispatchTipVerification_FullPassDisabledDispatchesWithTipPassNoteAndCommits(t *testing.T) {
	f, l, _, red := fixerRoutingFixture(t)
	var report strings.Builder
	l.cfg.Report = &report
	ctx := context.Background()
	sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestDisabledPass"
	fixerID := "repair-disabled-" + shortSHA(red)

	if err := os.MkdirAll(filepath.Join(f.root, "tools", "tillr-drain", "drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools", "tillr-drain", "go.mod"), "module github.com/mschulkind-oss/tillr-drain\n\ngo 1.24\n")
	writeForkFile(t, filepath.Join(f.root, "tools", "tillr-drain", "drain", "a.go"), "package drain\n")
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n")
	writeForkFile(t, filepath.Join(f.root, "tools", "gate", "disabled-tests.json"), `{"version":1,"disabled":[{"selector":"`+sel+`","source":"trunk-proof"}]}`+"\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-m", "chore: seed disabled list and drain")
	redTip := runGit(t, f.root, "rev-parse", TrunkRef)

	seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: "+sel+")")

	// Land a commit touching tools/tillr-drain/drain/a.go while leaving disabled-tests.json intact.
	writeForkFile(t, filepath.Join(f.root, "tools", "tillr-drain", "drain", "a.go"), "package drain\n// fixed\n")
	runGit(t, f.root, "commit", "-qam", "fix(drain): repair underlying cause")
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)

	l.cfg.Steps = &predispatchTestSteps{
		Steps: l.cfg.Steps,
		fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
			return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
		},
	}

	d := Decision{
		Action:     ActionDispatch,
		ItemID:     fixerID,
		LaneID:     "lane-1",
		RunRequest: &run.Request{RunID: "run-disabled-pass-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"},
	}
	staged, err := l.stageDispatches(ctx, []Decision{d}, redTip, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("expected disabled fixer to still dispatch, got %d staged (report: %s)", len(staged), report.String())
	}

	// Verify fixer is still open (not closed silently) and brief facts include tip-pass note + touching commit.
	stager := &LaneStager{Root: f.root, Store: f.storePath}
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var state string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id=?`, fixerID).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state == StateResolvedElsewhere {
		t.Fatal("still-disabled fixer must not be closed as resolved-elsewhere")
	}
	facts, _, err := stager.prepareTrunkFixerFacts(ctx, stagedItem{ItemID: fixerID}, StageSpec{ItemID: fixerID, RunID: "run-disabled-pass-1"})
	if err != nil {
		t.Fatalf("prepareTrunkFixerFacts: %v", err)
	}
	if !strings.Contains(facts, "PASSED at tip, but remain listed in tools/gate/disabled-tests.json") {
		t.Fatalf("facts missing tip-pass note: %q", facts)
	}
	if !strings.Contains(facts, "fix(drain): repair underlying cause") {
		t.Fatalf("facts missing touching commit: %q", facts)
	}
	_ = newTip
}

func TestPreDispatchTipVerification_PartialPassStillFailAbsentAndErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("partial pass narrows non-disabled and updates last_confirmed_red_tip", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		selA := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestPassA"
		selB := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestFailB"
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+selA+", "+selB+")", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
		})
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "partial fix\n")
		runGit(t, f.root, "commit", "-qam", "fix: partial")
		newTip := runGit(t, f.root, "rev-parse", TrunkRef)

		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				if checkID == selA {
					return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
				}
				return HeavyCheck{CheckID: checkID, Result: "fail", Detail: "--- FAIL: TestFailB (0.01s)\n    b_test.go:12: boom\n"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-partial-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1, nil", len(staged), err)
		}
		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var text, lastRed string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&text); err != nil {
				return err
			}
			var raw string
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, FixerLogsKind, fixerID).Scan(&raw); err != nil {
				return err
			}
			var p struct {
				RedSHA string `json:"red_sha"`
			}
			_ = json.Unmarshal([]byte(raw), &p)
			lastRed = p.RedSHA
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, selA) || !strings.Contains(text, selB) {
			t.Fatalf("expected narrowed criteria to drop %s and keep %s, got %q", selA, selB, text)
		}
		if lastRed != newTip {
			t.Fatalf("last_confirmed_red_tip = %q, want %q", lastRed, newTip)
		}
	})

	t.Run("partial pass disabled keeps disabled test in scope and annotates brief", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		selA := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestDisPassA"
		selB := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestDisFailB"
		fixerID := "repair-disabled-" + shortSHA(red)
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n")
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "disabled-tests.json"), `{"version":1,"disabled":[{"selector":"`+selA+`","source":"trunk-proof"},{"selector":"`+selB+`","source":"trunk-proof"}]}`+"\n")
		runGit(t, f.root, "add", ".tillr.toml", "tools/gate/disabled-tests.json")
		runGit(t, f.root, "commit", "-m", "chore: disable two")
		redTip := runGit(t, f.root, "rev-parse", TrunkRef)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: "+selA+", "+selB+")")

		writeForkFile(t, filepath.Join(f.root, "base.txt"), "partial disabled\n")
		runGit(t, f.root, "commit", "-qam", "fix: partial disabled")
		newTip := runGit(t, f.root, "rev-parse", TrunkRef)

		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				if checkID == selA {
					return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
				}
				return HeavyCheck{CheckID: checkID, Result: "fail", Detail: "--- FAIL: TestDisFailB\n"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-partial-dis-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, redTip, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1, nil", len(staged), err)
		}
		stager := &LaneStager{Root: f.root, Store: f.storePath}
		facts, _, err := stager.prepareTrunkFixerFacts(ctx, stagedItem{ItemID: fixerID}, StageSpec{ItemID: fixerID, RunID: "run-partial-dis-1"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(facts, selA) || !strings.Contains(facts, "confirmed failing on tip: "+selB) {
			t.Fatalf("unexpected disabled partial-pass facts: %q", facts)
		}
		_ = newTip
	})

	t.Run("still failing refreshes failure logs and updates last_confirmed_red_tip", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestStillRed"
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+sel+")", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
		})
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "still red\n")
		runGit(t, f.root, "commit", "-qam", "unrelated change")
		newTip := runGit(t, f.root, "rev-parse", TrunkRef)

		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				return HeavyCheck{CheckID: checkID, Result: "fail", Detail: "--- FAIL: TestStillRed (0.02s)\n    red_test.go:42: fresh failure\n"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-stillred-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1, nil", len(staged), err)
		}
		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var lastRed string
		var logPath string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var raw string
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, FixerLogsKind, fixerID).Scan(&raw); err != nil {
				return err
			}
			var p struct {
				RedSHA    string            `json:"red_sha"`
				CheckLogs map[string]string `json:"check_logs"`
			}
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			lastRed = p.RedSHA
			logPath = p.CheckLogs[sel]
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if lastRed != newTip {
			t.Fatalf("last_confirmed_red_tip = %q, want %q", lastRed, newTip)
		}
		if logPath == "" {
			t.Fatal("expected refreshed check_logs entry on still-failing outcome")
		}
	})

	t.Run("absent test closes non-disabled and dispatches disabled", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		selNonDis := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestGone"
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+selNonDis+")", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
		})
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "deleted test\n")
		runGit(t, f.root, "commit", "-qam", "refactor: delete TestGone")
		newTip := runGit(t, f.root, "rev-parse", TrunkRef)

		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				return HeavyCheck{CheckID: checkID, Result: "pass", Detail: checkresult.DetailFocusedTestAbsent}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-absent-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged) != 0 {
			t.Fatalf("expected non-disabled absent test to close at 0 worker runs, got staged=%d err=%v", len(staged), err)
		}

		// Now test disabled absent selector -> dispatches for stale-entry cleanup.
		selDis := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestDisabledGone"
		disFixer := "repair-disabled-" + shortSHA(newTip)
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n")
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "disabled-tests.json"), `{"version":1,"disabled":[{"selector":"`+selDis+`","source":"trunk-proof"}]}`+"\n")
		runGit(t, f.root, "add", ".tillr.toml", "tools/gate/disabled-tests.json")
		runGit(t, f.root, "commit", "-m", "chore: stale entry")
		seedPredispatchFixer(t, f, disFixer, red, "the full gate is green at "+shortSHA(red)+" (red: "+selDis+")")

		d2 := Decision{Action: ActionDispatch, ItemID: disFixer, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-absent-dis-1", ItemID: disFixer, LaneID: "lane-1", Backend: "fixture"}}
		staged2, err := l.stageDispatches(ctx, []Decision{d2}, red, &LoopResult{})
		if err != nil || len(staged2) != 1 {
			t.Fatalf("expected disabled absent test to dispatch for cleanup, got staged=%d err=%v", len(staged2), err)
		}
	})

	t.Run("compile error dispatches with compiler output; machinery error alarms and keeps queued", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestCompile"
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+sel+")", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
		})
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "broken build\n")
		runGit(t, f.root, "commit", "-qam", "break build")

		// First: machinery error -> must NOT close, must hold with stage-failed (0 staged), must record TrunkReplayUnknown alarm.
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				return HeavyCheck{}, errors.New("watchdog: command stalled")
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-err-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged) != 0 {
			t.Fatalf("machinery error stageDispatches = (%d, %v), want 0, nil", len(staged), err)
		}
		gotAlarms := activeAlarmKinds(t, f.storePath)
		if _, ok := gotAlarms[alarms.TrunkReplayUnknown]; !ok {
			t.Fatalf("expected %s alarm on machinery error, got %+v", alarms.TrunkReplayUnknown, gotAlarms)
		}
		var faultReason string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.reason'), '') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, itemFaultKind, fixerID).Scan(&faultReason)
		})
		if faultReason != ReasonStageFailed {
			t.Fatalf("active item fault reason = %q, want %q (must hold instead of hot-looping)", faultReason, ReasonStageFailed)
		}

		// Second: compile error -> dispatches with compiler output in brief.
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				return HeavyCheck{}, errors.New("# github.com/mschulkind-oss/tillr-drain/drain\nfoo.go:3: undefined: missingSym\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/drain [build failed]")
			},
		}
		staged2, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged2) != 1 {
			t.Fatalf("compile error stageDispatches = (%d, %v), want 1, nil", len(staged2), err)
		}
		stager := &LaneStager{Root: f.root, Store: f.storePath}
		facts, _, err := stager.prepareTrunkFixerFacts(ctx, stagedItem{ItemID: fixerID}, StageSpec{ItemID: fixerID, RunID: "run-err-1"})
		if err != nil || !strings.Contains(facts, "undefined: missingSym") {
			t.Fatalf("expected compiler output in facts, got %q (err=%v)", facts, err)
		}
	})
}

func TestPreDispatchTipVerification_NonGoUntouchedReadsAndUnpinnableSuiteAndTipMovement(t *testing.T) {
	ctx := context.Background()

	t.Run("non-Go untouched reads skips replay with zero subprocesses", func(t *testing.T) {
		f, l, _, _ := fixerRoutingFixture(t)
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "tillr-docs.json"), `{"id":"tillr-docs","reads":["docs/"]}`+"\n")
		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "guide\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "init docs check")
		redTip := runGit(t, f.root, "rev-parse", TrunkRef)

		// Advance trunk touching only unrelated code, NOT docs/.
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "unrelated\n")
		runGit(t, f.root, "commit", "-qam", "chore: unrelated")

		fixerID := "fixer-main-" + shortSHA(redTip)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: tillr-docs)")

		var calls int
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				calls++
				return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-nongo-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, redTip, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1, nil", len(staged), err)
		}
		if calls != 0 {
			t.Fatalf("expected 0 replay subprocesses when non-Go reads untouched, got %d", calls)
		}
	})

	t.Run("unpinnable go-test-* never invokes whole-module shard replay", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: go-test-tillr-drain)", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
		})
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "go-test-tillr-drain.json"), `{"id":"go-test-tillr-drain","scope":"tree","tier":"heavy","reads":["tools/tillr-drain/"]}`+"\n")
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "advance trunk\n")
		runGit(t, f.root, "commit", "-qam", "chore: advance")

		var calls []string
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				calls = append(calls, checkID)
				return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-unpin-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1, nil", len(staged), err)
		}
		if len(calls) != 0 || slices.Contains(calls, "go-test-tillr-drain") {
			t.Fatalf("whole-module go-test-* suite must never be invoked at dispatch, got calls=%v", calls)
		}
	})

	t.Run("tip movement during verification binds checked_tip without looping", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestMovingTip"
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`, "the full gate is green at "+shortSHA(red)+" (red: "+sel+")", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
		})
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "tip 1\n")
		runGit(t, f.root, "commit", "-qam", "tip 1")
		checkedTip := runGit(t, f.root, "rev-parse", TrunkRef)

		var calls int
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				calls++
				// Advance main while verification is running!
				writeForkFile(t, filepath.Join(f.root, "base.txt"), "tip 2 while verifying\n")
				runGit(t, f.root, "commit", "-qam", "tip 2")
				return HeavyCheck{CheckID: checkID, Result: "pass"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-move-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, red, &LoopResult{})
		if err != nil || len(staged) != 0 {
			t.Fatalf("expected pass on checked_tip to close without looping, got staged=%d err=%v", len(staged), err)
		}
		if calls != 1 {
			t.Fatalf("expected exactly 1 verification call (no loop), got %d", calls)
		}
		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			proof, err := fixerProvedProof(r, fixerID)
			if err != nil || proof == nil || proof.Green != checkedTip {
				t.Fatalf("fixerProvedProof = %+v, %v; want Green=%s (checkedTip)", proof, err, checkedTip)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// A trunk fixer that names a heavy check the tip no longer declares (retired, such as
// scenario-suite) must not stall pre-dispatch verification as trunk-replay-unknown.
func TestPreDispatchTipVerification_UndeclaredRetiredHeavyCheckIsNotMachineryError(t *testing.T) {
	ctx := context.Background()

	t.Run("only retired check names resolves the fixer without replay or alarm", func(t *testing.T) {
		f, l, _, _ := fixerRoutingFixture(t)
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "tillr-docs.json"), `{"id":"tillr-docs","scope":"tree","tier":"heavy","reads":["docs/"]}`+"\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "declare tillr-docs only")
		redTip := runGit(t, f.root, "rev-parse", TrunkRef)

		writeForkFile(t, filepath.Join(f.root, "base.txt"), "advance trunk\n")
		runGit(t, f.root, "commit", "-qam", "chore: advance")

		fixerID := "fixer-main-" + shortSHA(redTip)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: scenario-suite)")

		var calls []string
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				calls = append(calls, checkID)
				return HeavyCheck{CheckID: checkID, Result: "fail"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-retired-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, redTip, &LoopResult{})
		if err != nil || len(staged) != 0 {
			t.Fatalf("stageDispatches = (%d, %v), want 0 staged and nil error", len(staged), err)
		}
		if len(calls) != 0 {
			t.Fatalf("retired check must not be judged, got calls=%v", calls)
		}
		if got := fixerState(t, f, fixerID); got != StateResolvedElsewhere {
			t.Fatalf("fixer state = %q, want %q", got, StateResolvedElsewhere)
		}
		if _, ok := activeAlarmKinds(t, f.storePath)[alarms.TrunkReplayUnknown]; ok {
			t.Fatalf("undeclared retired check raised %s", alarms.TrunkReplayUnknown)
		}
	})

	t.Run("retired name beside a declared failing check is skipped and dispatches on the declared one", func(t *testing.T) {
		f, l, _, _ := fixerRoutingFixture(t)
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "tillr-docs.json"), `{"id":"tillr-docs","scope":"tree","tier":"heavy","reads":["docs/"]}`+"\n")
		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "guide\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "declare tillr-docs")
		redTip := runGit(t, f.root, "rev-parse", TrunkRef)

		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "guide changed\n")
		runGit(t, f.root, "commit", "-qam", "docs: change guide")

		fixerID := "fixer-main-" + shortSHA(redTip)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: scenario-suite, tillr-docs)")

		var calls []string
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				calls = append(calls, checkID)
				return HeavyCheck{CheckID: checkID, Result: "fail", Detail: "guide: broken\n"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-retired-2", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, redTip, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1 staged and nil error", len(staged), err)
		}
		if !slices.Equal(calls, []string{"tillr-docs"}) {
			t.Fatalf("judged checks = %v, want only the declared tillr-docs", calls)
		}
		var criteria string
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return tx.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&criteria)
		})
		if want := "(red: tillr-docs)"; !strings.Contains(criteria, want) {
			t.Fatalf("trunk-green = %q, want retired scenario-suite narrowed out to %q", criteria, want)
		}
		if _, ok := activeAlarmKinds(t, f.storePath)[alarms.TrunkReplayUnknown]; ok {
			t.Fatalf("undeclared retired check raised %s", alarms.TrunkReplayUnknown)
		}
	})

	t.Run("declared fast check is not treated as retired and is judged", func(t *testing.T) {
		f, l, _, _ := fixerRoutingFixture(t)
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "pack-sync.json"), `{"id":"pack-sync","scope":"tree","tier":"fast","reads":["docs/"]}`+"\n")
		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "guide\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-m", "declare pack-sync")
		redTip := runGit(t, f.root, "rev-parse", TrunkRef)

		writeForkFile(t, filepath.Join(f.root, "docs", "guide.md"), "guide changed\n")
		runGit(t, f.root, "commit", "-qam", "docs: change guide")

		fixerID := "fixer-main-" + shortSHA(redTip)
		seedPredispatchFixer(t, f, fixerID, redTip, "the full gate is green at "+shortSHA(redTip)+" (red: pack-sync)")

		var calls []string
		l.cfg.Steps = &predispatchTestSteps{
			Steps: l.cfg.Steps,
			fn: func(ctx context.Context, dir, checkID, selector string) (HeavyCheck, error) {
				calls = append(calls, checkID)
				return HeavyCheck{CheckID: checkID, Result: "fail", Detail: "guide: broken\n"}, nil
			},
		}
		d := Decision{Action: ActionDispatch, ItemID: fixerID, LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-fast-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"}}
		staged, err := l.stageDispatches(ctx, []Decision{d}, redTip, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stageDispatches = (%d, %v), want 1 staged and nil error", len(staged), err)
		}
		if !slices.Equal(calls, []string{"pack-sync"}) {
			t.Fatalf("judged checks = %v, want the declared fast pack-sync judged", calls)
		}
		if got := fixerState(t, f, fixerID); got == StateResolvedElsewhere {
			t.Fatalf("declared fast check must not resolve the fixer as retired")
		}
		if _, ok := activeAlarmKinds(t, f.storePath)[alarms.TrunkReplayUnknown]; ok {
			t.Fatalf("declared fast check raised %s", alarms.TrunkReplayUnknown)
		}
	})
}

func TestFixerTipChangeBaseBindsOnlyGreenBeforeConfirmedRed(t *testing.T) {
	ctx := context.Background()
	root, green := heavyRepo(t)
	red := heavyCommit(t, root, "confirmed red")
	tip := heavyCommit(t, root, "checked tip")
	for _, tc := range []struct{ name, watermark, red, tip, want string }{
		{"missing green", "", red, tip, ""},
		{"green before red through tip", green, red, tip, green},
		{"green equals red", red, red, tip, ""},
		{"green after red", tip, red, tip, ""},
		{"red not in checked tip", green, tip, red, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.watermark == "" {
				heavyGit(t, root, "update-ref", "-d", GreenRef)
			} else {
				heavyGit(t, root, "update-ref", GreenRef, tc.watermark)
			}
			if got := fixerTipChangeBase(ctx, root, tc.red, tc.tip); got != tc.want {
				t.Fatalf("fixerTipChangeBase = %q, want %q", got, tc.want)
			}
		})
	}
}
