package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-run/claude"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func seedCallBlocksOffer(t *testing.T, f refusalLoopFixture, l *Loop, runID, callID, capability string) landingCall {
	t.Helper()
	dir := run.DurableDir(l.laneDirPath("lane-1"), runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	call := landingCall{
		landingOffer: landingOffer{CallID: callID, Tool: "land", Commit: "candidate", Base: "base"},
		ItemID:       "item-a", RunID: runID, SessionID: "session", Worktree: l.laneTarget("lane-1"),
		Scratch: dir, Adapter: "fixture", Capability: capability, Tool: "land",
	}
	db, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, callID, call, l.cfg.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	return call
}

func callBlocksFixture(t *testing.T) (refusalLoopFixture, *Loop) {
	t.Helper()
	f := newRefusalLoopFixture(t, "item-a")
	l := &Loop{cfg: LoopConfig{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Lanes: []string{"lane-1"}, Now: time.Now}}
	return f, l
}

func readCallBlocksTerminal[T any](t *testing.T, path string) T {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestCallBlocksLandingSettlementWrittenAtomicallyAtLanded(t *testing.T) {
	f, l := callBlocksFixture(t)
	call := seedCallBlocksOffer(t, f, l, "run-settled", "call-settled", run.EndingCallBlocks)
	if err := os.WriteFile(filepath.Join(call.Scratch, landingSettledFile), []byte(`{"call_id":"stale","text":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := l.recordLandingCallLanded(context.Background(), call.RunID, "candidate"); err != nil {
		t.Fatal(err)
	}
	settled := readCallBlocksTerminal[landingSettlement](t, filepath.Join(call.Scratch, landingSettledFile))
	if settled.CallID != call.CallID || settled.Text != "Landing settled." {
		t.Fatalf("settlement = %+v, want call %q acknowledgement", settled, call.CallID)
	}
	if leftovers, err := filepath.Glob(filepath.Join(call.Scratch, ".landing-*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("atomic publish left temporary files %v, err=%v", leftovers, err)
	}
}

func TestCallBlocksLandingAnswerIncludesMatchingCallAndKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		ans  landingAnswer
	}{
		{"refusal", landingAnswer{Kind: "refused", Text: "gate refused"}},
		{"surface_work", landingAnswer{Kind: "surfaced", Mode: "continue", Text: "recorded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := callBlocksFixture(t)
			call := seedCallBlocksOffer(t, f, l, "run-"+tc.name, "call-"+tc.name, run.EndingCallBlocks)
			tc.ans.CallID = call.CallID
			if tc.name == "refusal" {
				db, err := store.Open(context.Background(), f.storePath, true)
				if err != nil {
					t.Fatal(err)
				}
				var publication *landingAnswerPublication
				err = db.WriteTx(context.Background(), func(tx *store.Tx) error {
					var answerErr error
					publication, answerErr = l.answerLandingRefusal(tx, Candidate{ItemID: call.ItemID, RunID: call.RunID}, refusalPayload{Step: RefusalGate, Detail: tc.ans.Text}, refusalEvidence{}, l.cfg.Now().UTC())
					return answerErr
				})
				db.Close()
				if err != nil {
					t.Fatal(err)
				}
				if err := publishLandingAnswer(publication); err != nil {
					t.Fatal(err)
				}
			} else if err := l.stageSurfaceWorkAnswer("lane-1", call.RunID, call, tc.ans); err != nil {
				t.Fatal(err)
			}

			got := readCallBlocksTerminal[landingAnswer](t, filepath.Join(call.Scratch, landingAnswerFile))
			if got.CallID != call.CallID || got.Kind != tc.ans.Kind {
				t.Fatalf("answer = %+v, want call %q kind %q", got, call.CallID, tc.ans.Kind)
			}
			if !strings.Contains(got.Text, tc.ans.Text) {
				t.Fatalf("answer text %q does not contain %q", got.Text, tc.ans.Text)
			}
			if leftovers, err := filepath.Glob(filepath.Join(call.Scratch, ".landing-*")); err != nil || len(leftovers) != 0 {
				t.Fatalf("answer publish left temporary files %v, err=%v", leftovers, err)
			}
		})
	}
}

func TestCallBlocksLandingRefusalCapsToolOutputAndKeepsFullLog(t *testing.T) {
	f, l := callBlocksFixture(t)
	call := seedCallBlocksOffer(t, f, l, "run-capped", "call-capped", run.EndingCallBlocks)
	detail := strings.Repeat("界", boundedoutput.MaxBytes/len("界")+100)
	db, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	var publication *landingAnswerPublication
	err = db.WriteTx(context.Background(), func(tx *store.Tx) error {
		var answerErr error
		publication, answerErr = l.answerLandingRefusal(tx, Candidate{ItemID: call.ItemID, RunID: call.RunID}, refusalPayload{Step: RefusalGate, Detail: detail}, refusalEvidence{}, l.cfg.Now().UTC())
		return answerErr
	})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := publishLandingAnswer(publication); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(call.Scratch, "landing-refusal-call-capped.log")
	if publication == nil || publication.Answer.Text == "" || strings.Contains(publication.Answer.Text, detail) {
		t.Fatalf("landing refusal was not bounded: %+v", publication)
	}
	if !strings.Contains(publication.Answer.Text, "full output: "+logPath) || !utf8.ValidString(publication.Answer.Text) {
		t.Fatalf("bounded landing refusal lacks a full-path pointer or valid UTF-8: %q", publication.Answer.Text)
	}
	if len(publication.Answer.Text) > boundedoutput.MaxBytes {
		t.Fatalf("land tool output is %d bytes, want <= %d", len(publication.Answer.Text), boundedoutput.MaxBytes)
	}
	full, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), detail) {
		t.Fatal("landing refusal log did not preserve the full tool output")
	}
}

func TestCallBlocksLandingRefusalHandlesMissingScratchAndClosedCall(t *testing.T) {
	f, l := callBlocksFixture(t)
	for _, tc := range []struct {
		name   string
		closed bool
	}{
		{name: "missing-scratch"},
		{name: "already-closed", closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID, callID := "run-"+tc.name, "call-"+tc.name
			call := landingCall{
				landingOffer: landingOffer{CallID: callID, Tool: "land", Commit: "candidate", Base: "base"},
				ItemID:       "item-a", RunID: runID, SessionID: "session", Worktree: l.laneTarget("lane-1"),
				Adapter: "fixture", Capability: run.EndingCallBlocks, Tool: "land",
			}
			db, err := store.Open(context.Background(), f.storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
				if err := appendLandingCallEvent(tx, callOffered, callID, call, l.cfg.Now().UTC()); err != nil {
					return err
				}
				if tc.closed {
					return appendLandingCallEvent(tx, callClosed, callID, map[string]string{"reason": "proven"}, l.cfg.Now().UTC())
				}
				return nil
			}); err != nil {
				db.Close()
				t.Fatal(err)
			}
			var publication *landingAnswerPublication
			if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
				var answerErr error
				publication, answerErr = l.answerLandingRefusal(tx, Candidate{ItemID: call.ItemID, RunID: call.RunID}, refusalPayload{Step: RefusalGate, Detail: "refused"}, refusalEvidence{}, l.cfg.Now().UTC())
				return answerErr
			}); err != nil {
				db.Close()
				t.Fatal(err)
			}
			db.Close()
			runDir := RunDir(f.root, runID)
			if tc.closed {
				if publication != nil {
					t.Fatalf("closed call produced publication: %+v", publication)
				}
				if _, err := os.Stat(runDir); !os.IsNotExist(err) {
					t.Fatalf("closed call touched fallback directory %s: %v", runDir, err)
				}
				return
			}
			if publication == nil || publication.Call.Scratch != runDir {
				t.Fatalf("missing scratch did not resolve to %s: %+v", runDir, publication)
			}
			if err := publishLandingAnswer(publication); err != nil {
				t.Fatal(err)
			}
			answer := readCallBlocksTerminal[landingAnswer](t, filepath.Join(runDir, landingAnswerFile))
			if answer.CallID != callID {
				t.Fatalf("fallback answer call id = %q, want %q", answer.CallID, callID)
			}
		})
	}
}

func TestCallBlocksStageLandingAnswerReturnsTextWithoutReplay(t *testing.T) {
	f, l := callBlocksFixture(t)
	call := seedCallBlocksOffer(t, f, l, "run-answer", "call-answer", run.EndingCallBlocks)
	answer := landingAnswer{CallID: call.CallID, Kind: "refused", Text: "gate refused with detail"}
	db, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callAnswered, call.CallID, answer, l.cfg.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	d := Decision{
		ItemID: call.ItemID, LaneID: "lane-1",
		RunRequest: &run.Request{RunID: "run-returned", ItemID: call.ItemID, LaneID: "lane-1", SessionTurn: true},
		Returned:   &ReturnedEnding{RunID: call.RunID},
	}
	spec := StageSpec{SessionID: call.SessionID}
	if err := l.stageLandingAnswer(context.Background(), d, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Returned == nil || spec.Returned.Detail != landingAnswerForTurn(answer, d.RunRequest.RunID, run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)).Text {
		t.Fatalf("returned = %+v, want blocking call text", spec.Returned)
	}
	if _, err := os.Stat(filepath.Join(run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID), landingAnswerFile)); !os.IsNotExist(err) {
		t.Fatalf("call-blocks answer entered replay branch: %v", err)
	}
}

func TestCallBlocksSurvivingProcessCheckIgnoresPendingBlockingCall(t *testing.T) {
	f, l, d, rec := savedFixture(t)
	call := seedCallBlocksOffer(t, f, l, rec.RunID, "call-live", run.EndingCallBlocks)
	runDir := RunDir(l.cfg.Root, rec.RunID)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, endingCapabilityFile), []byte(run.EndingCallBlocks+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(call.recordedOffer()); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(filepath.Join(call.Scratch, landingOfferFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	startExitingRunFace(t, f.storePath, f.laneRoot, rec.RunID)

	out, held := l.checkSurvivingRunProcesses(context.Background(), d.ItemID, d.LaneID, rec.RunID)
	if held || out.err != nil || out.stop != "" {
		t.Fatalf("pending call-blocks process check = held %v, outcome %+v", held, out)
	}
}

func TestCallBlocksSettlementDoesNotPublishPostLandedRefusal(t *testing.T) {
	f, l := callBlocksFixture(t)
	call := seedCallBlocksOffer(t, f, l, "run-reverted", "call-reverted", run.EndingCallBlocks)
	db, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	var publication *landingAnswerPublication
	if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
		if err := recordLandingCallLanding(tx, call.RunID, call.Commit, l.cfg.Now().UTC()); err != nil {
			return err
		}
		var answerErr error
		publication, answerErr = l.answerLandingRefusal(tx, Candidate{RunID: call.RunID}, refusalPayload{Step: RefusalReverted, Detail: "reverted"}, refusalEvidence{}, l.cfg.Now().UTC())
		return answerErr
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if publication != nil {
		t.Fatalf("post-landed refusal queued answer publication: %+v", publication)
	}
	if err := publishLandingAnswer(publication); err != nil {
		t.Fatal(err)
	}
	if err := writeLandingSettlement(call); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(call.Scratch, landingAnswerFile)); !os.IsNotExist(err) {
		t.Fatalf("post-landed refusal wrote %s: %v", landingAnswerFile, err)
	}
	if _, err := os.Stat(filepath.Join(call.Scratch, landingSettledFile)); err != nil {
		t.Fatalf("landed call did not write %s: %v", landingSettledFile, err)
	}
}

func TestCallBlocksSettlementNotWrittenForOtherCapabilities(t *testing.T) {
	for _, capability := range []string{run.EndingCallSuspends, run.EndingCallThenMessage, run.EndingFooter} {
		t.Run(capability, func(t *testing.T) {
			f, l := callBlocksFixture(t)
			call := seedCallBlocksOffer(t, f, l, "run-"+capability, "call-"+capability, capability)
			if err := l.recordLandingCallLanded(context.Background(), call.RunID, call.Commit); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(call.Scratch, landingSettledFile)); !os.IsNotExist(err) {
				t.Fatalf("non-call-blocks capability %q wrote %s: %v", capability, landingSettledFile, err)
			}
		})
	}
}

func TestCallBlocksDrainToRunAwaitRoundTrip(t *testing.T) {
	type awaitResult struct {
		resp claude.LandingResponse
		err  error
	}

	t.Run("settled", func(t *testing.T) {
		f, l := callBlocksFixture(t)
		call := seedCallBlocksOffer(t, f, l, "run-roundtrip-settled", "call-roundtrip-settled", run.EndingCallBlocks)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		ch := make(chan awaitResult, 1)
		go func() {
			resp, err := claude.AwaitLandingResponse(ctx, call.Scratch, call.CallID, time.Millisecond)
			ch <- awaitResult{resp: resp, err: err}
		}()

		if err := l.settleBlockingLandingCall(ctx, call.RunID); err != nil {
			t.Fatalf("settleBlockingLandingCall: %v", err)
		}

		select {
		case res := <-ch:
			if res.err != nil {
				t.Fatalf("AwaitLandingResponse: %v", res.err)
			}
			if res.resp.CallID != call.CallID {
				t.Fatalf("CallID = %q, want %q", res.resp.CallID, call.CallID)
			}
			if res.resp.Outcome != claude.LandingResponseSettled {
				t.Fatalf("Outcome = %q, want %q", res.resp.Outcome, claude.LandingResponseSettled)
			}
			if res.resp.IsError {
				t.Fatalf("IsError = true, want false")
			}
			if res.resp.Text != "Landing settled." {
				t.Fatalf("Text = %q, want %q", res.resp.Text, "Landing settled.")
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for AwaitLandingResponse: %v", ctx.Err())
		}
	})

	t.Run("refusal", func(t *testing.T) {
		f, l := callBlocksFixture(t)
		call := seedCallBlocksOffer(t, f, l, "run-roundtrip-refused", "call-roundtrip-refused", run.EndingCallBlocks)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		ch := make(chan awaitResult, 1)
		go func() {
			resp, err := claude.AwaitLandingResponse(ctx, call.Scratch, call.CallID, time.Millisecond)
			ch <- awaitResult{resp: resp, err: err}
		}()

		db, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		var publication *landingAnswerPublication
		err = db.WriteTx(ctx, func(tx *store.Tx) error {
			var answerErr error
			publication, answerErr = l.answerLandingRefusal(tx, Candidate{ItemID: call.ItemID, RunID: call.RunID}, refusalPayload{Step: RefusalGate, Detail: "gate refused"}, refusalEvidence{}, l.cfg.Now().UTC())
			return answerErr
		})
		db.Close()
		if err != nil {
			t.Fatalf("answerLandingRefusal: %v", err)
		}
		if err := publishLandingAnswer(publication); err != nil {
			t.Fatalf("publishLandingAnswer: %v", err)
		}

		select {
		case res := <-ch:
			if res.err != nil {
				t.Fatalf("AwaitLandingResponse: %v", res.err)
			}
			if res.resp.CallID != call.CallID {
				t.Fatalf("CallID = %q, want %q", res.resp.CallID, call.CallID)
			}
			if res.resp.Outcome != claude.LandingResponseAnswer {
				t.Fatalf("Outcome = %q, want %q", res.resp.Outcome, claude.LandingResponseAnswer)
			}
			if !res.resp.IsError {
				t.Fatalf("IsError = false, want true")
			}
			if !strings.Contains(res.resp.Text, "gate refused") {
				t.Fatalf("Text = %q, want substring %q", res.resp.Text, "gate refused")
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for AwaitLandingResponse: %v", ctx.Err())
		}
	})
}
