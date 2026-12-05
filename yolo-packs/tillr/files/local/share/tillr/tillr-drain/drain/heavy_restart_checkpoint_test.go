package drain

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/restart"
)

func TestHeavyReplacementKeepsProofAndReplayResults(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"proof", "replay"} {
		t.Run(hold, func(t *testing.T) {
			h := newRestartHarness(t, []byte("replacement"), func(context.Context, string) error { return nil }, "")
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			root := h.f.root
			base := heavyGit(t, root, "rev-parse", TrunkRef)
			heavyGit(t, root, "update-ref", GreenRef, base)
			tip := heavyCommit(t, root, "red")
			var tip2 string
			entered, release := make(chan struct{}), make(chan struct{})
			var calls []string
			judge := func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
				sha := heavyGit(t, dir, "rev-parse", "HEAD")
				calls = append(calls, only+":"+sha)
				if hold == "replay" && only == "" && sha == tip && tip2 == "" {
					// Advance trunk while the proof of tip runs so RetainRedRepairs replays at tip2.
					tip2 = heavyCommit(t, root, "advanced")
				}
				if (hold == "proof" && only == "") || (hold == "replay" && only != "" && sha == tip2) {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				result := "fail"
				if sha == base || (hold == "replay" && sha == tip2) {
					result = "pass"
				}
				return []HeavyCheck{{CheckID: "unit", Result: result}}, nil
			}
			h.l.cfg.Steps = heavyTestSteps{judge: judge}

			dir, err := heavyDirectory(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.l.startHeavy(ctx, tip); err != nil {
				t.Fatal(err)
			}

			awaitRestartTest(t, entered, "live "+hold)
			request := h.request(t, 1)[0]
			handled, stop, err := h.l.gateRestart(ctx, &LoopResult{})
			if err != nil || !handled || stop != StopRestarted || h.execed == nil {
				t.Fatalf("replacement during live %s = %v, %q, %v (execed=%v); want immediate replacement", hold, handled, stop, err, h.execed)
			}
			close(release)
			h.l.heavyState.WG.Wait()
			if hold == "replay" {
				wantOld := []string{":" + tip, "unit:" + base, "unit:" + tip, "unit:" + tip2}
				if !reflect.DeepEqual(calls, wantOld) {
					t.Fatalf("old image calls=%v want=%v", calls, wantOld)
				}
				if red, ok := readHeavyReplay(dir, tip2, "unit"); red || !ok {
					t.Fatal("finished replay was not recorded")
				}
				r2 := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
					t.Error("replacement reran the completed replay")
					return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
				})
				if r2.Lock != nil {
					defer r2.Lock.Close()
				}
				r2.Store = h.l.cfg.Store
				next := &Loop{cfg: h.l.cfg}
				next.cfg.GetEnv = mapEnv(map[string]string{restart.RequestEnv: request.ID, restart.FromEnv: "old-build"})
				if err := next.adoptRestart(ctx); err != nil {
					t.Fatal(err)
				}
				if ans := h.answer(t, request.ID); ans.Answer != restart.AnswerRestarted {
					t.Fatalf("restart answer = %+v, want %q", ans, restart.AnswerRestarted)
				}
				red, err := r2.Replay(ctx, tip2, "unit", "after restart")
				if err != nil || red {
					t.Fatalf("Replay after restart = (%v, %v); want (false, nil)", red, err)
				}
				return
			}
			wantOld := []string{":" + tip, "unit:" + base, "unit:" + tip}
			if !reflect.DeepEqual(calls, wantOld) {
				t.Fatalf("old image calls=%v want=%v", calls, wantOld)
			}
			completed, ok := completedHeavyRed(dir, base, tip)
			if !ok {
				t.Fatal("red proof did not publish completed red before restart")
			}
			if len(completed.Checks) != 1 || completed.Checks[0].CheckID != "unit" || completed.Checks[0].Result != "fail" {
				t.Fatalf("completed checks = %+v, want unit fail", completed.Checks)
			}
			events := readHeavyProgressEvents(t, h.l.cfg.Store)
			if len(events) == 0 {
				t.Fatal("expected heavy progress events")
			}
			wantEnded := HeavyProgressFact{TipSHA: tip, Phase: "ended", Outcome: "red", FailingChecks: "unit"}
			if last := events[len(events)-1].Fact; last != wantEnded {
				t.Fatalf("ended progress event = %+v, want %+v", last, wantEnded)
			}
			// The replacement has no old goroutine, attempted tip, or in-memory result.
			next := &Loop{cfg: h.l.cfg}
			next.cfg.Steps = heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
				t.Error("replacement reran the completed proof")
				return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
			}}
			next.cfg.GetEnv = mapEnv(map[string]string{restart.RequestEnv: request.ID, restart.FromEnv: "old-build"})
			if err := next.adoptRestart(ctx); err != nil {
				t.Fatal(err)
			}
			if ans := h.answer(t, request.ID); ans.Answer != restart.AnswerRestarted {
				t.Fatalf("restart answer = %+v, want %q", ans, restart.AnswerRestarted)
			}
			if err := next.startHeavy(ctx, tip); err != nil {
				t.Fatal(err)
			}
			next.heavyState.WG.Wait()
		})
	}
}

func TestRedProofFinishesBeforePendingRestartAndFindFirstRedReusesReplays(t *testing.T) {
	t.Parallel()
	h := newRestartHarness(t, []byte("replacement"), func(context.Context, string) error { return nil }, "")
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	root := h.f.root
	base := heavyGit(t, root, "rev-parse", TrunkRef)
	heavyGit(t, root, "update-ref", GreenRef, base)
	c1 := heavyCommit(t, root, "green-1")
	c2 := heavyCommit(t, root, "red-culprit")
	c3 := heavyCommit(t, root, "red-tip")

	isGreen := func(sha string) bool {
		return sha == base || sha == c1
	}

	enteredProof := make(chan struct{})
	releaseProof := make(chan struct{})
	var oldCalls []string
	oldJudge := func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		sha := heavyGit(t, dir, "rev-parse", "HEAD")
		oldCalls = append(oldCalls, only+":"+sha)
		if only == "" && sha == c3 {
			close(enteredProof)
			select {
			case <-releaseProof:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		result := "fail"
		if isGreen(sha) {
			result = "pass"
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Detail: "first failure"}}, nil
	}
	h.l.cfg.Steps = heavyTestSteps{judge: oldJudge}

	if err := h.l.startHeavy(ctx, c3); err != nil {
		t.Fatal(err)
	}
	awaitRestartTest(t, enteredProof, "live judgeTip proof at c3")

	req := h.request(t, 1)[0]
	if handled, stop, err := h.l.gateRestart(ctx, &LoopResult{}); !handled || stop != StopRestarted || err != nil || h.execed == nil {
		t.Fatalf("gateRestart during live proof = %v, %q, %v (execed=%v); want immediate replacement", handled, stop, err, h.execed)
	}

	close(releaseProof)
	h.l.heavyState.WG.Wait()

	dir, err := heavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	completed, ok := completedHeavyRed(dir, base, c3)
	if !ok {
		t.Fatal("red proof did not finish and publish before pending restart")
	}
	if len(completed.Checks) != 1 || completed.Checks[0].CheckID != "unit" || completed.Checks[0].Result != "fail" {
		t.Fatalf("completed checks = %+v, want unit fail", completed.Checks)
	}
	events := readHeavyProgressEvents(t, h.l.cfg.Store)
	if len(events) == 0 {
		t.Fatal("expected heavy progress events")
	}
	wantEnded := HeavyProgressFact{TipSHA: c3, Phase: "ended", Outcome: "red", FailingChecks: "unit"}
	if last := events[len(events)-1].Fact; last != wantEnded {
		t.Fatalf("ended progress event = %+v, want %+v", last, wantEnded)
	}

	r1 := heavyFixture(t, root, oldJudge)
	r1.Store = h.l.cfg.Store
	firstRed, fault, reason, err := r1.FindFirstRed(ctx, HeavyRun{BaseSHA: base, TipSHA: c3}, HeavyCheck{CheckID: "unit", Result: "fail", Detail: "first failure"})
	if r1.Lock != nil {
		r1.Lock.Close()
	}
	if err != nil || fault || firstRed != c2 {
		t.Fatalf("FindFirstRed(c3) = (%q, %v, %q, %v); want (%s, false, \"\", nil)", firstRed, fault, reason, err, c2)
	}

	// A new commit lands and the replacement loop proves it with a different failure detail
	// so attribution cannot short-circuit on heavy-attributions.json; FindFirstRed must still
	// reuse the replays recorded before the restart instead of searching from the beginning.
	c4 := heavyCommit(t, root, "red-after-restart")
	var nextCalls []string
	nextJudge := func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		sha := heavyGit(t, dir, "rev-parse", "HEAD")
		nextCalls = append(nextCalls, only+":"+sha)
		result := "fail"
		if isGreen(sha) {
			result = "pass"
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Detail: "second failure"}}, nil
	}
	next := &Loop{cfg: h.l.cfg}
	next.cfg.Steps = heavyTestSteps{judge: nextJudge}
	next.cfg.GetEnv = mapEnv(map[string]string{restart.RequestEnv: req.ID, restart.FromEnv: "old-build"})
	if err := next.adoptRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if ans := h.answer(t, req.ID); ans.Answer != restart.AnswerRestarted {
		t.Fatalf("restart answer = %+v, want %q", ans, restart.AnswerRestarted)
	}

	if err := next.startHeavy(ctx, c4); err != nil {
		t.Fatal(err)
	}
	next.heavyState.WG.Wait()

	completedNext, ok := completedHeavyRed(dir, base, c4)
	if !ok {
		t.Fatal("replacement did not complete the red proof at new tip")
	}
	if len(completedNext.Checks) != 1 || completedNext.Checks[0].CheckID != "unit" || completedNext.Checks[0].Result != "fail" {
		t.Fatalf("replacement completed checks = %+v, want unit fail", completedNext.Checks)
	}

	r2 := heavyFixture(t, root, nextJudge)
	r2.Store = h.l.cfg.Store
	firstRedNext, faultNext, reasonNext, err := r2.FindFirstRed(ctx, HeavyRun{BaseSHA: base, TipSHA: c4}, HeavyCheck{CheckID: "unit", Result: "fail", Detail: "second failure"})
	if r2.Lock != nil {
		r2.Lock.Close()
	}
	if err != nil || faultNext || firstRedNext != c2 {
		t.Fatalf("FindFirstRed(c4) = (%q, %v, %q, %v); want (%s, false, \"\", nil)", firstRedNext, faultNext, reasonNext, err, c2)
	}
	for _, alreadyJudged := range []string{base, c1, c2} {
		if slices.Contains(nextCalls, "unit:"+alreadyJudged) {
			t.Fatalf("replacement repeated already-judged replay at %s: calls=%v (old calls=%v)", alreadyJudged, nextCalls, oldCalls)
		}
	}
}
