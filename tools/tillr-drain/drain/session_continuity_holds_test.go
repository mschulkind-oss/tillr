package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// S1: A failed designer resume holds as resume-failed carrying the harness's error
// words and session ID while preserving the recorded designer session.
func TestFailedDesignerResumeHoldsInsteadOfReplacing(t *testing.T) {
	f, l, _ := commentFixture(t, "")
	dir := t.TempDir()
	transcript := filepath.Join(dir, "designer.jsonl")
	writeForkFile(t, transcript, "designer-turn-1\n")
	writeForkFile(t, filepath.Join(dir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
	adapter := filepath.Join(dir, "run-fixture")
	writeForkFile(t, adapter, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(adapter, 0755); err != nil {
		t.Fatal(err)
	}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: adapter, Model: "fixture-model"}

	const sessionID = "11111111-1111-4111-8111-111111111111"
	lifetime := 3600
	putDesigner(t, f, lastDesigner{
		Document:             "docs/design/example.md",
		SessionID:            sessionID,
		Backend:              "fixture",
		Model:                "fixture-model",
		Transcript:           transcript,
		LastRequest:          l.cfg.Now().Add(-time.Minute).Format(time.RFC3339Nano),
		CacheLifetimeSeconds: &lifetime,
	})
	number := 1
	server := stubReview(t, &number)
	defer server.Close()
	id := takeFixtureComment(t, f, server.URL)

	var p plannedApplication
	for _, cand := range mustPlan(t, l) {
		if cand.decision.ItemID == id {
			p = cand
			break
		}
	}
	if p.decision.DesignerSessionID != sessionID || !strings.HasPrefix(p.decision.DesignerReason, "resumed-") {
		t.Fatalf("expected resumed designer plan, got %+v", p.decision)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}
	logFile := filepath.Join(t.TempDir(), "resume.log")
	writeForkFile(t, logFile, `{"type":"message_end","message":{"role":"assistant","stopReason":"error","content":[]}}`+"\n")
	rec := run.Record{
		RunID:        p.decision.RunRequest.RunID,
		ItemID:       id,
		LaneID:       p.decision.LaneID,
		Backend:      "fixture",
		State:        run.StateExited,
		ExitCode:     countPtr(1),
		StderrTail:   "Agent is already processing",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: logFile}},
	}
	// A second failed resume (already carrying ReasonResumeFailed) holds rather than replacing again.
	p.decision.Reason = ReasonResumeFailed
	outcome := l.settle(context.Background(), p.decision, rec, "", base, "tick", l.cfg.Now(), &LoopResult{}, nil, nil, false)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settle failed resume: %+v", outcome)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults[id]
		if !ok || fault.Reason != ReasonResumeFailed {
			t.Fatalf("expected %s fault, got (%v, %+v)", ReasonResumeFailed, ok, fault)
		}
		if !strings.Contains(fault.Detail, sessionID) || !strings.Contains(fault.Detail, "Agent is already processing") {
			t.Fatalf("fault detail missing session ID or harness error words: %q", fault.Detail)
		}
		d, err := readDesigner(r, "docs/design/example.md")
		if err != nil || d == nil || d.SessionID != sessionID {
			t.Fatalf("recorded designer session was not preserved: %+v %v", d, err)
		}
		return nil
	})
	rule := holdrules.For(ReasonResumeFailed)
	if rule.Class != "waits on work" || !strings.HasPrefix(rule.Mover, "drain") {
		t.Fatalf("unexpected holdrule for %s: %+v", ReasonResumeFailed, rule)
	}
}

// S3 & S5: Missing/unreadable designer transcript holds as session-lost naming the path,
// and unreadable adapter pause-kind refuses the dispatch naming the file.
func TestDesignerTranscriptLostAndPauseKindUnreadableHold(t *testing.T) {
	for _, mode := range []string{"missing-transcript", "unreadable-transcript", "unreadable-pause-kind"} {
		t.Run(mode, func(t *testing.T) {
			f, l, _ := commentFixture(t, "")
			dir := t.TempDir()
			transcript := filepath.Join(dir, "designer.jsonl")
			writeForkFile(t, transcript, "transcript\n")
			pauseKind := filepath.Join(dir, "pause-kind")
			writeForkFile(t, pauseKind, run.PauseAtGap+"\n")
			writeForkFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
			adapter := filepath.Join(dir, "run-fixture")
			writeForkFile(t, adapter, "#!/bin/sh\nexit 0\n")
			if err := os.Chmod(adapter, 0755); err != nil {
				t.Fatal(err)
			}
			l.cfg.Policy.Backends["fixture"] = Backend{Adapter: adapter, Model: "fixture-model"}

			switch mode {
			case "missing-transcript":
				if err := os.Remove(transcript); err != nil {
					t.Fatal(err)
				}
			case "unreadable-transcript":
				if err := os.Chmod(transcript, 0000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(transcript, 0644) })
			case "unreadable-pause-kind":
				if err := os.Remove(pauseKind); err != nil {
					t.Fatal(err)
				}
			}
			lifetime := 3600
			putDesigner(t, f, lastDesigner{
				Document:             "docs/design/example.md",
				SessionID:            "11111111-1111-4111-8111-111111111111",
				Backend:              "fixture",
				Model:                "fixture-model",
				Transcript:           transcript,
				LastRequest:          l.cfg.Now().Add(-time.Minute).Format(time.RFC3339Nano),
				CacheLifetimeSeconds: &lifetime,
			})
			number := 1
			server := stubReview(t, &number)
			defer server.Close()
			id := takeFixtureComment(t, f, server.URL)

			var got Decision
			for _, cand := range mustPlan(t, l) {
				if cand.decision.ItemID == id {
					got = cand.decision
					break
				}
			}
			if got.Action != ActionHold || got.RunRequest != nil {
				t.Fatalf("expected ActionHold without RunRequest, got %+v", got)
			}
			if mode == "unreadable-pause-kind" {
				if !strings.HasPrefix(got.Reason, ReasonAdapterRefused) || !strings.Contains(got.Reason, pauseKind) {
					t.Fatalf("expected %s naming %s, got %q", ReasonAdapterRefused, pauseKind, got.Reason)
				}
			} else {
				if !strings.HasPrefix(got.Reason, ReasonSessionLost) || !strings.Contains(got.Reason, transcript) {
					t.Fatalf("expected %s naming %s, got %q", ReasonSessionLost, transcript, got.Reason)
				}
				if rule := holdrules.For(got.Reason); rule.Class != "waits on work" || !strings.HasPrefix(rule.Mover, "drain") {
					t.Fatalf("unexpected holdrule for %q: %+v", got.Reason, rule)
				}
			}
		})
	}
}

// S6: Loop startup refuses an adapter that declares compaction without an executable compact program.
func TestLoopStartupRefusesNonExecutableCompactDeclaration(t *testing.T) {
	_, l := designSeatFixture(t)
	dir := t.TempDir()
	adapter := filepath.Join(dir, "run-fixture")
	writeForkFile(t, adapter, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(adapter, 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(dir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
	compact := filepath.Join(dir, "compact")
	writeForkFile(t, compact, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(compact, 0644); err != nil {
		t.Fatal(err)
	}
	cfg := l.cfg
	cfg.Policy = &Policy{
		DefaultBackend: "fixture",
		Backends:       map[string]Backend{"fixture": {Adapter: adapter, Model: "fixture-model"}},
	}
	if _, err := NewLoop(cfg); err == nil || !strings.Contains(err.Error(), compact) {
		t.Fatalf("NewLoop accepted non-executable compact: err=%v", err)
	}
	if err := os.Chmod(compact, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLoop(cfg); err != nil {
		t.Fatalf("NewLoop rejected executable compact: %v", err)
	}
}

// S7: workerSessionReason separates no-worker-session from session-lost.
func TestWorkerSessionReasonSplitsNotOwedFromLost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	adapter := filepath.Join(dir, "run-fixture")
	writeForkFile(t, adapter, "#!/bin/sh\nexit 0\n")
	writeForkFile(t, filepath.Join(dir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(dir, "ending-capability"), "footer\n")
	req := &run.Request{Backend: "fixture", Command: []string{adapter}}

	if got := workerSessionReason(nil, req); got != "no-worker-session" {
		t.Fatalf("nil WorkerSession = %q, want no-worker-session", got)
	}
	if got := workerSessionReason(&WorkerSession{LaneDir: dir}, req); got != "no-worker-session" {
		t.Fatalf("empty SessionID = %q, want no-worker-session", got)
	}

	ws := &WorkerSession{SessionID: "11111111-1111-4111-8111-111111111111", LaneDir: dir, Backend: "fixture", Route: req.Route()}
	if got := workerSessionReason(ws, req); got != ReasonSessionLost {
		t.Fatalf("missing session-id = %q, want %s", got, ReasonSessionLost)
	}
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "22222222-2222-4222-8222-222222222222\n")
	if got := workerSessionReason(ws, req); got != ReasonSessionLost {
		t.Fatalf("mismatched session-id = %q, want %s", got, ReasonSessionLost)
	}
	if err := os.Chmod(filepath.Join(dir, SessionIDFile), 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, SessionIDFile), 0644) })
	if got := workerSessionReason(ws, req); got != ReasonSessionLost {
		t.Fatalf("unreadable session-id = %q, want %s", got, ReasonSessionLost)
	}
}

// S10: captureWorkerSession and captureLandedWorkerSession read each fact from one
// authoritative source and hold candidate-record-incomplete when any is missing.
func TestCaptureWorkerSessionRequiresSingleAuthoritativeSources(t *testing.T) {
	for _, missing := range []string{"session-id", "item-base", "worker-head"} {
		t.Run("captureWorkerSession/"+missing, func(t *testing.T) {
			f, l, first, base := returnedSessionFixture(t, RefusalGate)
			runID := first.decision.RunRequest.RunID
			lane := first.decision.LaneID
			target := l.laneTarget(lane)
			head := runGit(t, target, "rev-parse", "HEAD")

			// Clear any item fault recorded during fixture setup if needed; here we call captureWorkerSession directly.
			switch missing {
			case "session-id":
				// Even though laneDir still has SessionIDFile, RunDir is the single source.
				if err := os.Remove(filepath.Join(RunDir(f.root, runID), SessionIDFile)); err != nil {
					t.Fatal(err)
				}
			case "item-base":
				// Even though laneDir still has BaseSHAFile, ItemBaseSHAFile is the single source.
				if err := os.Remove(filepath.Join(l.laneDirPath(lane), ItemBaseSHAFile)); err != nil {
					t.Fatal(err)
				}
			case "worker-head":
				head = ""
			}
			c := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head, Request: first.decision.RunRequest}
			got, err := l.captureWorkerSession(context.Background(), c)
			if !errors.Is(err, errItemFaultHeld) || got != nil {
				t.Fatalf("captureWorkerSession(%s) = (%+v, %v), want errItemFaultHeld", missing, got, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault, ok := faults["item-a"]
				if !ok || fault.Reason != ReasonCandidateRecordIncomplete {
					t.Fatalf("expected %s fault, got (%v, %+v)", ReasonCandidateRecordIncomplete, ok, fault)
				}
				return nil
			})
		})

		t.Run("captureLandedWorkerSession/"+missing, func(t *testing.T) {
			f, l, first, base := returnedSessionFixture(t, RefusalGate)
			runID := first.decision.RunRequest.RunID
			lane := first.decision.LaneID
			target := l.laneTarget(lane)
			head := runGit(t, target, "rev-parse", "HEAD")
			runDir := RunDir(f.root, runID)
			writeForkFile(t, filepath.Join(runDir, BaseSHAFile), base+"\n")
			writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")

			switch missing {
			case "session-id":
				if err := os.Remove(filepath.Join(runDir, SessionIDFile)); err != nil {
					t.Fatal(err)
				}
			case "item-base":
				if err := os.Remove(filepath.Join(runDir, ItemBaseSHAFile)); err != nil {
					t.Fatal(err)
				}
			case "worker-head":
				head = ""
			}
			c := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head, Request: first.decision.RunRequest}
			got, err := l.captureLandedWorkerSession(context.Background(), c)
			if !errors.Is(err, errItemFaultHeld) || got != nil {
				t.Fatalf("captureLandedWorkerSession(%s) = (%+v, %v), want errItemFaultHeld", missing, got, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault, ok := faults["item-a"]
				if !ok || fault.Reason != ReasonCandidateRecordIncomplete {
					t.Fatalf("expected %s fault, got (%v, %+v)", ReasonCandidateRecordIncomplete, ok, fault)
				}
				return nil
			})
		})
	}
	rule := holdrules.For(ReasonCandidateRecordIncomplete)
	if rule.Class != "waits on work" || !strings.HasPrefix(rule.Mover, "drain") {
		t.Fatalf("unexpected holdrule for %s: %+v", ReasonCandidateRecordIncomplete, rule)
	}
}

// A resumed run stages nothing of its own, so its run directory holds no session-id;
// the lane's staged session is the one it ran under, and that is not an incomplete record.
func TestCaptureWorkerSessionResumedRunReadsLaneSession(t *testing.T) {
	f, l, first, base := returnedSessionFixture(t, RefusalGate)
	runID := first.decision.RunRequest.RunID
	lane := first.decision.LaneID
	head := runGit(t, l.laneTarget(lane), "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(RunDir(f.root, runID), SessionIDFile)); err != nil {
		t.Fatal(err)
	}
	resumed := first.decision
	req := *first.decision.RunRequest
	req.Resume = true
	resumed.RunRequest = &req
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: resumed, BaseSHA: base}, l.cfg.Now())
	})
	c := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head, Request: first.decision.RunRequest}
	got, err := l.captureWorkerSession(context.Background(), c)
	if err != nil || got == nil || got.SessionID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("captureWorkerSession(resumed) = (%+v, %v), want the lane session", got, err)
	}
}

func TestCaptureLandedWorkerSessionResumedRunReadsLaneSession(t *testing.T) {
	f, l, first, base := returnedSessionFixture(t, RefusalGate)
	runID := first.decision.RunRequest.RunID
	lane := first.decision.LaneID
	head := runGit(t, l.laneTarget(lane), "rev-parse", "HEAD")
	runDir := RunDir(f.root, runID)
	writeForkFile(t, filepath.Join(runDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")
	if err := os.Remove(filepath.Join(runDir, SessionIDFile)); err != nil {
		t.Fatal(err)
	}
	resumed := first.decision
	req := *first.decision.RunRequest
	req.Resume = true
	resumed.RunRequest = &req
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: resumed, BaseSHA: base}, l.cfg.Now())
	})
	c := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head, Request: first.decision.RunRequest}
	got, err := l.captureLandedWorkerSession(context.Background(), c)
	if err != nil || got == nil || got.SessionID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("captureLandedWorkerSession(resumed) = (%+v, %v), want the lane session", got, err)
	}
}

// A resumed run stages no item_base_sha of its own either, so the lane's whole-item base is
// the one it ran against; that is not an incomplete candidate record.
func TestCaptureLandedWorkerSessionResumedRunReadsLaneItemBase(t *testing.T) {
	f, l, first, base := returnedSessionFixture(t, RefusalGate)
	runID := first.decision.RunRequest.RunID
	lane := first.decision.LaneID
	head := runGit(t, l.laneTarget(lane), "rev-parse", "HEAD")
	runDir := RunDir(f.root, runID)
	writeForkFile(t, filepath.Join(l.laneDirPath(lane), ItemBaseSHAFile), base+"\n")
	for _, name := range []string{SessionIDFile, ItemBaseSHAFile, BaseSHAFile} {
		if err := os.Remove(filepath.Join(runDir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	resumed := first.decision
	req := *first.decision.RunRequest
	req.Resume = true
	resumed.RunRequest = &req
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: resumed, BaseSHA: base}, l.cfg.Now())
	})
	c := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head, Request: first.decision.RunRequest}
	got, err := l.captureLandedWorkerSession(context.Background(), c)
	if err != nil || got == nil || got.BaseSHA != base {
		t.Fatalf("captureLandedWorkerSession(resumed, no run item base) = (%+v, %v), want the lane item base %s", got, err, base)
	}
}

// A resumed workflow node may carry no Resume flag on its request; a run directory with no
// staged brief is still a run that staged nothing, so the lane's session is the one it used.
func TestCaptureWorkerSessionUnstagedRunReadsLaneSession(t *testing.T) {
	f, l, first, base := returnedSessionFixture(t, RefusalGate)
	runID := first.decision.RunRequest.RunID
	lane := first.decision.LaneID
	head := runGit(t, l.laneTarget(lane), "rev-parse", "HEAD")
	for _, name := range []string{SessionIDFile, BriefFile, ItemBaseSHAFile} {
		if err := os.Remove(filepath.Join(RunDir(f.root, runID), name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	c := Candidate{ItemID: "item-a", LaneID: lane, RunID: runID, BaseSHA: base, HeadSHA: head, Request: first.decision.RunRequest}
	got, err := l.captureWorkerSession(context.Background(), c)
	if err != nil || got == nil || got.SessionID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("captureWorkerSession(unstaged) = (%+v, %v), want the lane session", got, err)
	}
}

func TestPlannedBuildVerifyNamedCandidateLandsWithoutVerifySessionID(t *testing.T) {
	f, l, base := plannedFixture(t)
	steps := &quickWaySteps{workflowSteps: base, mode: "normal"}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		graphPass(t, l, result)
	}
	if base.gates != 1 || result.Landed != 1 {
		t.Fatalf("gates=%d landed=%d result=%+v", base.gates, result.Landed, result)
	}
	var workRunID, verifyRunID string
	var landingCount int
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT run_id FROM node_runs WHERE item_id='item-a' AND node_id='work' ORDER BY attempt DESC LIMIT 1`).Scan(&workRunID); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT run_id FROM node_runs WHERE item_id='item-a' AND node_id='verify' ORDER BY attempt DESC LIMIT 1`).Scan(&verifyRunID); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM landings WHERE item_id='item-a' AND run_id=?`, verifyRunID).Scan(&landingCount)
	})
	if landingCount != 1 {
		t.Fatalf("landings for verify run %s = %d, want 1", verifyRunID, landingCount)
	}
	if _, err := os.Stat(filepath.Join(RunDir(f.root, verifyRunID), SessionIDFile)); !os.IsNotExist(err) {
		t.Fatalf("verify run dir %s unexpectedly has %s (err=%v)", verifyRunID, SessionIDFile, err)
	}
	if id, err := ReadSessionID(RunDir(f.root, workRunID)); err != nil || id == "" {
		t.Fatalf("work run dir %s missing %s: id=%q err=%v", workRunID, SessionIDFile, id, err)
	}
}

func TestCaptureLandedWorkerSessionVerifyNamedCandidate(t *testing.T) {
	newVerifyCandidate := func(t *testing.T) (refusalLoopFixture, *Loop, Candidate, string, string) {
		t.Helper()
		f, l, first, base := returnedSessionFixture(t, RefusalGate)
		writerRunID := first.decision.RunRequest.RunID
		lane := first.decision.LaneID
		target := l.laneTarget(lane)
		head := runGit(t, target, "rev-parse", "HEAD")
		writerDir := RunDir(f.root, writerRunID)
		writeForkFile(t, filepath.Join(writerDir, BaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(writerDir, ItemBaseSHAFile), base+"\n")
		writerSession, err := ReadSessionID(writerDir)
		if err != nil || writerSession == "" {
			t.Fatalf("ReadSessionID(%s): %q %v", writerDir, writerSession, err)
		}
		verifyRunID := writerRunID + "-verify"
		c := Candidate{
			ItemID:  "item-a",
			LaneID:  lane,
			RunID:   verifyRunID,
			BaseSHA: base,
			HeadSHA: head,
			Writers: []JudgeWriter{{NodeID: "work", RunID: writerRunID, SessionID: writerSession, Backend: first.decision.RunRequest.Backend, Route: first.decision.RunRequest.Route()}},
		}
		return f, l, c, writerRunID, writerSession
	}

	t.Run("lands-reading-writer-run", func(t *testing.T) {
		_, l, c, writerRunID, writerSession := newVerifyCandidate(t)
		got, err := l.captureLandedWorkerSession(context.Background(), c)
		if err != nil {
			t.Fatalf("captureLandedWorkerSession: %v", err)
		}
		if got == nil || got.RunID != writerRunID || got.SessionID != writerSession {
			t.Fatalf("got = %+v, want RunID=%s SessionID=%s", got, writerRunID, writerSession)
		}
	})

	for _, missing := range []string{"session-id", "item-base", "dispatch-record", "worker-head"} {
		t.Run("missing/"+missing, func(t *testing.T) {
			f, l, c, writerRunID, _ := newVerifyCandidate(t)
			writerDir := RunDir(f.root, writerRunID)
			var wantDetail string
			switch missing {
			case "session-id":
				if err := os.Remove(filepath.Join(writerDir, SessionIDFile)); err != nil {
					t.Fatal(err)
				}
				wantDetail = "missing worker session ID"
			case "item-base":
				if err := os.Remove(filepath.Join(writerDir, ItemBaseSHAFile)); err != nil {
					t.Fatal(err)
				}
				wantDetail = "missing whole-item base"
			case "dispatch-record":
				missingDispatchRunID := writerRunID + "-no-dispatch"
				missingDispatchDir := RunDir(f.root, missingDispatchRunID)
				if err := os.MkdirAll(missingDispatchDir, 0755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(missingDispatchDir, SessionIDFile), c.Writers[0].SessionID+"\n")
				writeForkFile(t, filepath.Join(missingDispatchDir, ItemBaseSHAFile), c.BaseSHA+"\n")
				c.Writers[0].RunID = missingDispatchRunID
				wantDetail = "missing dispatch record"
			case "worker-head":
				c.HeadSHA = ""
				c.WorkerHeadSHA = ""
				wantDetail = "missing worker head"
			}
			got, err := l.captureLandedWorkerSession(context.Background(), c)
			if !errors.Is(err, errItemFaultHeld) || got != nil {
				t.Fatalf("captureLandedWorkerSession(%s) = (%+v, %v), want errItemFaultHeld", missing, got, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault, ok := faults["item-a"]
				if !ok || fault.Reason != ReasonCandidateRecordIncomplete {
					t.Fatalf("expected %s fault, got (%v, %+v)", ReasonCandidateRecordIncomplete, ok, fault)
				}
				if !strings.Contains(fault.Detail, wantDetail) {
					t.Fatalf("fault detail = %q, want substring %q", fault.Detail, wantDetail)
				}
				return nil
			})
		})
	}
}

func TestCaptureLandedWorkerSessionParallelSiblingWriter(t *testing.T) {
	f, l, first, base := returnedSessionFixture(t, RefusalGate)
	primaryRunID := first.decision.RunRequest.RunID
	siblingRunID := "run-item-a-a1-n3"
	siblingSession := "11111111-2222-3333-4444-555555555555"
	lane := first.decision.LaneID
	target := l.laneTarget(lane)
	head := runGit(t, target, "rev-parse", "HEAD")

	siblingDir := RunDir(f.root, siblingRunID)
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(siblingDir, SessionIDFile), siblingSession+"\n")
	writeForkFile(t, filepath.Join(siblingDir, ItemBaseSHAFile), base+"\n")

	siblingReq := *first.decision.RunRequest
	siblingReq.RunID = siblingRunID
	siblingReq.NodeID = "work/p2"
	siblingDec := first.decision
	siblingDec.RunRequest = &siblingReq
	siblingDec.Parallel = nil

	primaryDec := first.decision
	primaryDec.Parallel = []Decision{siblingDec}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, primaryRunID, &pendingWork{
			Decision: primaryDec,
			BaseSHA:  base,
		}, l.cfg.Now())
	})

	c := Candidate{
		ItemID:   "item-a",
		LaneID:   lane,
		RunID:    "run-item-a-a1-n5-g1-verify",
		BaseSHA:  base,
		HeadSHA:  head,
		Worktree: target,
		Writers: []JudgeWriter{
			{NodeID: "work/p1", RunID: primaryRunID, SessionID: "sess-1", Backend: first.decision.RunRequest.Backend},
			{NodeID: "work/p2", RunID: siblingRunID, SessionID: siblingSession, Backend: siblingReq.Backend},
		},
	}

	got, err := l.captureLandedWorkerSession(context.Background(), c)
	if err != nil {
		t.Fatalf("captureLandedWorkerSession(parallel sibling): %v", err)
	}
	if got == nil || got.RunID != siblingRunID || got.SessionID != siblingSession {
		t.Fatalf("got = %+v, want RunID=%s SessionID=%s", got, siblingRunID, siblingSession)
	}

	dec, found, err := l.startedDecision(context.Background(), siblingRunID)
	if err != nil || !found || dec.RunRequest == nil || dec.RunRequest.RunID != siblingRunID {
		t.Fatalf("startedDecision(%s) = (%+v, %v, %v), want RunID=%s", siblingRunID, dec, found, err, siblingRunID)
	}
}

func TestReleaseResumeFailedFaultsClearsAndRestartsFresh(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Backends["fixture-2"] = l.cfg.Policy.Backends["fixture"]
	l.cfg.Policy.Seats = map[string]string{"build": "fixture-2"}
	now := l.cfg.Now().UTC()

	const sessionID = "606a67ab-3b7b-43c2-90bc-3af9178ac36d"
	runID := "run-item-a-a4-restart"
	defectID := "item-defect-resume"
	detail := "session " + sessionID + ": No session found matching '" + sessionID + "'"

	putDesigner(t, f, lastDesigner{
		Document:    "docs/design/example.md",
		SessionID:   sessionID,
		Backend:     "fixture",
		Model:       "fixture-model",
		LastRequest: now.Format(time.RFC3339Nano),
	})

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, kind, updated_at) VALUES (?, 'Fix drain resume-failed hold', 'in-queue', 'request', ?)`, defectID, now.UnixMilli()); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID:      runID,
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "fixture",
			State:      run.StateExited,
			ExitCode:   countPtr(1),
			StartedAt:  now.Format(time.RFC3339),
			FinishedAt: now.Format(time.RFC3339),
			EndCause:   run.EndNormalExit,
		}); err != nil {
			return err
		}
		req := l.cfg.Policy.Request("item-a", "lane-1", runID, "fixture")
		req.Resume = true
		req.SessionTurn = true
		dec := Decision{
			Action:     ActionDispatch,
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Attempt:    4,
			RunRequest: req,
		}
		if err := appendEffect(tx, dispatchStartedKind, runID, &pendingWork{
			Decision: dec,
			BaseSHA:  runGit(t, f.root, "rev-parse", TrunkRef),
			Ready:    true,
		}, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES ('item-a', 4, 'work', ?, 'running')`, runID); err != nil {
			return err
		}
		return l.recordItemFaultTx(tx, ItemFault{
			ItemID:    "item-a",
			RunID:     runID,
			LaneID:    "lane-1",
			Reason:    ReasonResumeFailed,
			Detail:    detail,
			ClearKind: "item",
			ClearItem: defectID,
		})
	})

	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatalf("runTrunkProofStep: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("resume-failed fault still active after release: %+v", faults["item-a"])
		}
		var edges int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='item-a' AND blocked_by=?`, defectID).Scan(&edges); err != nil {
			return err
		}
		if edges != 0 {
			t.Fatalf("blocked_by edge to %s still present: %d", defectID, edges)
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works["item-a"]; w != nil && !w.Done {
			t.Fatalf("pending work for %s not marked done: %+v", runID, w)
		}
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, runID).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "superseded" {
			t.Fatalf("node_runs outcome = %q, want superseded", outcome)
		}
		d, err := readDesigner(r, "docs/design/example.md")
		if err != nil {
			return err
		}
		if d != nil {
			t.Fatalf("missing-session last_designers row was not cleared: %+v", d)
		}
		return nil
	})

	var foundFresh bool
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" {
			foundFresh = true
			if p.decision.Action != ActionDispatch || p.decision.RunRequest == nil || p.decision.RunRequest.Resume || p.decision.RunRequest.SessionTurn {
				t.Fatalf("expected fresh dispatch after resume-failed clear, got %+v", p.decision)
			}
		}
	}
	if !foundFresh {
		t.Fatal("item-a was not planned for fresh dispatch after resume-failed cleared")
	}

	// Verify bounded auto-clearing: after 2 drain auto-clears, a 3rd hold remains held.
	for attempt := 5; attempt <= 6; attempt++ {
		nextRun := runID + "-" + string(rune('0'+attempt))
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: nextRun, LaneID: "lane-1"}, ReasonResumeFailed, detail); err != nil {
			t.Fatalf("holdItemFault(%s): %v", nextRun, err)
		}
		if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
			t.Fatalf("runTrunkProofStep(%s): %v", nextRun, err)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults["item-a"]
		if !ok || fault.Reason != ReasonResumeFailed {
			t.Fatalf("expected 3rd resume-failed hold to remain active after 2 auto-clears, got (%v, %+v)", ok, fault)
		}
		return nil
	})
}
