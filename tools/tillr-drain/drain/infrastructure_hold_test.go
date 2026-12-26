package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRecoveredBackendReusesOnlyItsOwnResumableSession(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	transcript := filepath.Join(adapterDir, "session.jsonl")
	writeForkFile(t, transcript, "{}\n")
	request := run.Request{RunID: "next", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
		Command: []string{filepath.Join(adapterDir, "run-fixture"), "--backend", "fixture", "--model", "test"}}
	prior := run.Record{RunID: "failed", ItemID: request.ItemID, LaneID: request.LaneID, Backend: request.Backend, Route: request.Route(),
		State: run.StateExited, ExitCode: code(4), StartedAt: "2026-11-18T00:00:00Z", FinishedAt: "2026-11-18T00:00:01Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "transcript", Ref: transcript}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, prior) })
	dir := RunDir(l.cfg.Root, prior.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const session = "503f6d2a-32b9-48b6-a09a-fa476150913e"
	writeForkFile(t, filepath.Join(dir, SessionIDFile), session+"\n")
	cases := []struct {
		name, lane, backend string
		resume              bool
	}{
		{"same lane and route", "lane-1", "fixture", true},
		{"different lane", "lane-2", "fixture", false},
		{"different backend", "lane-1", "alternate", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := request
			req.LaneID, req.Backend = tc.lane, tc.backend
			d := Decision{RunRequest: &req, InfrastructureFrom: prior.RunID}
			var spec StageSpec
			if err := l.stageInfrastructureSession(context.Background(), &d, &spec); err != nil {
				t.Fatal(err)
			}
			if req.SessionTurn != tc.resume || (spec.SessionID == session) != tc.resume {
				t.Fatalf("session turn=%v, session ID=%q; want resume=%v", req.SessionTurn, spec.SessionID, tc.resume)
			}
		})
	}
}

func TestPostConflictSessionCollisionStartsFresh(t *testing.T) {
	f, l := passFixture(t, "item-a")
	const oldSession = "503f6d2a-32b9-48b6-a09a-fa476150913e"
	prior := run.Record{
		RunID: "failed-post-conflict", ItemID: "item-a", LaneID: "lane-1", Backend: "claude", Route: "model",
		State: run.StateExited, ExitCode: code(1), StartedAt: "2026-12-24T10:16:40Z", FinishedAt: "2026-12-24T10:16:41Z",
		StderrTail: "Error: Session ID " + oldSession + " is already in use.\n",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, prior) })
	req := run.Request{RunID: "retry", ItemID: "item-a", LaneID: "lane-1", Backend: "claude", Command: []string{"run-claude", "--model", "model"}, SessionTurn: true}
	d := Decision{InfrastructureFrom: prior.RunID, RunRequest: &req, WorkerSessionReason: "resumed-worker",
		DesignerSessionID: oldSession, DesignerReason: "resumed-warm"}
	spec := StageSpec{SessionID: oldSession}
	if err := l.stageInfrastructureSession(context.Background(), &d, &spec); err != nil {
		t.Fatal(err)
	}
	if !req.FreshSession || req.SessionTurn || req.ResumePrompt != "" {
		t.Fatalf("collision retry request = %+v, want a fresh full-brief session", req)
	}
	if spec.SessionID != "" {
		t.Fatalf("collision retry kept old session %q", spec.SessionID)
	}
	if d.DesignerSessionID != "" || d.DesignerReason != "resume-failed" {
		t.Fatalf("collision retry kept designer session %q (%s)", d.DesignerSessionID, d.DesignerReason)
	}

	normalizeDispatchSession(&req, &spec)
	if spec.SessionID != "" {
		t.Fatalf("fresh normalization reintroduced session %q", spec.SessionID)
	}
}

func TestDispatchSessionIDRequiresResumeMode(t *testing.T) {
	const oldSession = "503f6d2a-32b9-48b6-a09a-fa476150913e"
	for _, tc := range []struct {
		name string
		req  run.Request
		keep bool
	}{
		{"new launch", run.Request{}, false},
		{"fresh recovery", run.Request{FreshSession: true, SessionTurn: true}, false},
		{"session turn", run.Request{SessionTurn: true}, true},
		{"same-run resume", run.Request{Resume: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := StageSpec{SessionID: oldSession}
			normalizeDispatchSession(&tc.req, &spec)
			if got := spec.SessionID != ""; got != tc.keep {
				t.Fatalf("session retained = %v, want %v", got, tc.keep)
			}
		})
	}
}

func TestSessionCollisionIsRecoverableOnceThenHolds(t *testing.T) {
	f, l := passFixture(t, "item-a")
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", RunRequest: &run.Request{}}
	collision := func(id, session string) run.Record {
		return run.Record{RunID: id, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "claude", Route: "model",
			State: run.StateExited, ExitCode: code(1), EndCause: run.EndNormalExit,
			StderrTail: "Error: Session ID " + session + " is already in use.\n"}
	}
	first := collision("run-collision-1", "503f6d2a-32b9-48b6-a09a-fa476150913e")
	held, err := l.recordInfrastructureFailure(context.Background(), d, first, "")
	if err != nil || held {
		t.Fatalf("first collision = (%v, %v), want recoverable", held, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault := faults[d.ItemID]; fault.Reason != "" {
			t.Fatalf("first collision fault = %+v", fault)
		}
		return nil
	})

	d.RunRequest.FreshSession = true
	second := collision("run-collision-2", "11111111-1111-4111-8111-111111111111")
	held, err = l.recordInfrastructureFailure(context.Background(), d, second, "")
	if err != nil || !held {
		t.Fatalf("second fresh-session collision = (%v, %v), want hold", held, err)
	}
}

func TestNonZeroPiWorkerStderrAppearsInEndingAndAlarm(t *testing.T) {
	t.Parallel()
	f, _ := passFixture(t, "item-a")
	ctx := context.Background()
	laneDir := filepath.Join(f.laneRoot, "lane-1")
	workDir := filepath.Join(laneDir, "worktree")
	binDir := filepath.Join(t.TempDir(), "bin")
	for _, d := range []string{workDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const brief = "# test\n\n## Header\n## Task\n## Scope and boundaries\n## Seats\n## Settled decisions\n## Facts carried\n## Method\n## Verification commands\n## Report shape\n## Stop conditions\n"
	writeForkFile(t, filepath.Join(laneDir, "brief.md"), brief)
	writeForkFile(t, filepath.Join(laneDir, "ending-capability"), "footer\n")
	writeForkFile(t, filepath.Join(laneDir, "brace-literals"), "0\n")

	agentDir := filepath.Join(t.TempDir(), "agent")
	for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(agentDir, "yolo-patched", pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const stderrLine = "Error: ECONNRESET while streaming github-copilot response"
	fakePi := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"turn_start\"}' '{\"type\":\"request_start\",\"timestamp\":1795365026487}'\n" +
		"printf '%s\\n' 'Warning: startup noise' '" + stderrLine + "' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte(fakePi), 0o755); err != nil {
		t.Fatal(err)
	}

	backendsDir, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends"))
	if err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(backendsDir, "pi", "run-pi")

	steps := &ProcessSteps{
		Root:        f.root,
		Store:       f.storePath,
		LaneRoot:    f.laneRoot,
		BackendsDir: backendsDir,
		RunBin:      continuationRunBin(t),
		Now:         func() time.Time { return time.Date(2026, 11, 22, 16, 30, 26, 0, time.UTC) },
		ChildEnv: []string{
			"PI_CODING_AGENT_DIR=" + agentDir,
			"TILLR_DEPLOYED_PI_AGENT_DIR=",
			"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		},
	}
	rec, _, err := steps.Run(ctx, run.Request{
		RunID:      "run-pi-exit-1",
		ItemID:     "item-a",
		LaneID:     "lane-1",
		Backend:    "pi",
		WorkingDir: "worktree",
		Command:    []string{adapter, "--backend", "pi", "--model", "fixture/model", "--effort", "low"},
	})
	if err != nil {
		t.Fatalf("ProcessSteps.Run: %v", err)
	}
	if rec.ExitCode == nil || *rec.ExitCode != 1 {
		t.Fatalf("exit_code = %v, want 1", rec.ExitCode)
	}
	if !strings.Contains(rec.StderrTail, stderrLine) {
		t.Fatalf("recorded ending stderr_tail = %q, want %q", rec.StderrTail, stderrLine)
	}
	// Confirm the extracted report itself has no result body (ends with '---'),
	// matching the real failure mode where the alarm previously showed ': ---'.
	if tail := strings.TrimSpace(logTail(rec.ArtifactRefs)); !strings.HasSuffix(tail, "---") {
		t.Fatalf("expected report tail to end with '---', got %q", tail)
	}

	if err := RecordBackendOutcomes(ctx, f.storePath); err != nil {
		t.Fatalf("RecordBackendOutcomes: %v", err)
	}
	var active []alarms.Alarm
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, time.Date(2026, 11, 22, 16, 31, 0, 0, time.UTC), nil)
		return err
	})
	var matched []alarms.Alarm
	for _, a := range active {
		if a.Kind == alarms.Closed && a.Backend == "pi" {
			matched = append(matched, a)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("alarms = %+v, want one backend-closed alarm for pi", active)
	}
	text := matched[0].String()
	if !strings.Contains(text, stderrLine) {
		t.Fatalf("alarm text = %q, want stderr line %q", text, stderrLine)
	}
	if strings.Contains(text, ": ---") {
		t.Fatalf("alarm text still contains ': ---': %q", text)
	}
}

// A resumed session the harness no longer has ends with the same diagnostic every time.
// That is the item's stale session, not a broken backend, so two such endings are not a
// repeat of an infrastructure failure and never hold the item as infrastructure-repeat.
func TestStaleResumedSessionEndingsNeverRepeatInfrastructureHold(t *testing.T) {
	f, l := passFixture(t, "item-a")
	const stale = "62043222-24f6-4f6f-bea9-5aa0b4e1e7d8"
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", RunRequest: &run.Request{SessionTurn: true, Backend: "claude"}}
	ending := func(id string) run.Record {
		return run.Record{RunID: id, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "claude", Route: "model",
			State: run.StateExited, ExitCode: code(1), EndCause: run.EndNormalExit,
			StderrTail: "No conversation found with session ID: " + stale + "\n"}
	}
	for i, id := range []string{"run-stale-1", "run-stale-1-restart"} {
		held, err := l.recordInfrastructureFailure(context.Background(), d, ending(id), "")
		if err != nil || held {
			t.Fatalf("stale-session ending %d = (%v, %v), want recoverable without a repeat hold", i+1, held, err)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault := faults[d.ItemID]; fault.Reason != "" {
			t.Fatalf("stale-session endings left item fault %+v", fault)
		}
		return nil
	})
}

// The retry after a stale-session ending starts a new session with the full brief instead
// of resuming the session the harness no longer has.
func TestStaleResumedSessionRetryStartsFresh(t *testing.T) {
	f, l := passFixture(t, "item-a")
	const stale = "62043222-24f6-4f6f-bea9-5aa0b4e1e7d8"
	prior := run.Record{
		RunID: "failed-stale", ItemID: "item-a", LaneID: "lane-1", Backend: "claude", Route: "model",
		State: run.StateExited, ExitCode: code(1), EndCause: run.EndNormalExit, StartedAt: "2026-12-25T10:00:00Z", FinishedAt: "2026-12-25T10:00:01Z",
		StderrTail: "No conversation found with session ID: " + stale + "\n",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, prior) })
	req := run.Request{RunID: "retry", ItemID: "item-a", LaneID: "lane-1", Backend: "claude", Command: []string{"run-claude", "--model", "model"}, SessionTurn: true}
	d := Decision{InfrastructureFrom: prior.RunID, RunRequest: &req, WorkerSessionReason: "resumed-worker"}
	spec := StageSpec{SessionID: stale}
	if err := l.stageInfrastructureSession(context.Background(), &d, &spec); err != nil {
		t.Fatal(err)
	}
	if !req.FreshSession || req.SessionTurn || req.ResumePrompt != "" {
		t.Fatalf("stale-session retry request = %+v, want a fresh full-brief session", req)
	}
	if spec.SessionID != "" {
		t.Fatalf("stale-session retry kept session %q", spec.SessionID)
	}
	if d.WorkerSessionReason != "session-missing" {
		t.Fatalf("worker session reason = %q, want session-missing", d.WorkerSessionReason)
	}
}

// appendBackendProbe records a backend probe the way the loop and the operator do.
func appendBackendProbe(t *testing.T, f refusalLoopFixture, backend string, p policy.BackendProbePayload) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: policy.BackendProbeKind, ObjectType: "run", ObjectID: &backend, Payload: raw, At: time.Now().UTC()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func assertInfrastructureRepeatHeld(t *testing.T, f refusalLoopFixture, itemID string, want bool) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if got := faults[itemID].Reason == ReasonInfrastructureRepeat; got != want {
			t.Fatalf("infrastructure-repeat held = %v, want %v; fault = %+v", got, want, faults[itemID])
		}
		return nil
	})
}

func TestInfrastructureRepeatClearsOnlyAfterBackendRecovers(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", RunRequest: &run.Request{}}
	adapterFault := run.Record{RunID: "run-adapter-1", ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", Route: "model",
		State: run.StateExited, ExitCode: code(1), EndCause: run.EndAdapterFault, AdapterFault: "adapter rejected the call"}
	held, err := l.recordInfrastructureFailure(ctx, d, adapterFault, "")
	if err != nil || !held {
		t.Fatalf("adapter fault = (%v, %v), want held", held, err)
	}
	if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, d.ItemID, true)

	// A probe that reopens the backend with changed inputs clears the fault once.
	appendBackendProbe(t, f, "fixture", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain,
		Trigger: policy.ProbeTriggerInputChange, InputsDigest: "digest-2"})
	if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, d.ItemID, false)
}

// A qualifying recovery record does not clear the hold while the availability reading still says
// the backend is closed; the hold clears once a later probe reads the backend open.
func TestInfrastructureRepeatStaysHeldWhileBackendReadsClosed(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", RunRequest: &run.Request{}}
	adapterFault := run.Record{RunID: "run-adapter-closed", ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", Route: "model",
		State: run.StateExited, ExitCode: code(1), EndCause: run.EndAdapterFault, AdapterFault: "adapter rejected the call"}
	held, err := l.recordInfrastructureFailure(ctx, d, adapterFault, "")
	if err != nil || !held {
		t.Fatalf("adapter fault = (%v, %v), want held", held, err)
	}

	// A probe with changed inputs qualifies as recovery; a closing ending after it closes the backend again.
	appendBackendProbe(t, f, "fixture", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain,
		Trigger: policy.ProbeTriggerInputChange, InputsDigest: "digest-closed-1"})
	backendRun(t, f, "closes-again", "fixture", 2)
	fixtureRead(t, f, func(r *store.Reader) error {
		closed, err := readInfrastructureClosedFrom(r, nil)
		if err != nil {
			return err
		}
		if _, ok := closed["fixture"]; !ok {
			t.Fatal("precondition: the availability reading must say the backend is closed")
		}
		return nil
	})
	if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, d.ItemID, true)

	// A probe with a new digest after the closure reads the backend open and clears the fault.
	appendBackendProbe(t, f, "fixture", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain,
		Trigger: policy.ProbeTriggerInputChange, InputsDigest: "digest-closed-2"})
	if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, d.ItemID, false)
}

func TestReturningInfrastructureRepeatNeedsChangedInputsOrManualProbe(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	failure := infrastructureFailure{Backend: "fixture", Node: "build:", Cause: "exited:1", Words: "same words"}
	fault := ItemFault{ItemID: "item-a", Reason: ReasonInfrastructureRepeat, Detail: "identical infrastructure endings: x"}
	prior := []infraClearedFact{{InputsDigest: "digest-1"}}
	cases := []struct {
		name string
		p    policy.BackendProbePayload
		want bool
	}{
		{"unchanged closing-outcome probe", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain, Trigger: policy.ProbeTriggerClosingOutcome, InputsDigest: "digest-2"}, false},
		{"backoff probe", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain, Trigger: policy.ProbeTriggerBackoff, InputsDigest: "digest-2"}, false},
		{"legacy probe without provenance", policy.BackendProbePayload{Success: true}, false},
		{"input-change with a digest already cleared", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain, Trigger: policy.ProbeTriggerInputChange, InputsDigest: "digest-1"}, false},
		{"input-change with a new digest", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain, Trigger: policy.ProbeTriggerInputChange, InputsDigest: "digest-2"}, true},
		{"explicit manual probe", policy.BackendProbePayload{Success: true, Actor: "operator", Trigger: "manual"}, true},
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		for _, c := range cases {
			ev := infraRecoveryEvidence{Kind: "backend-probe", Seq: 1, Probe: c.p}
			got, err := infraRecoveryQualifies(r, ev, fault, failure, true, prior)
			if err != nil {
				return err
			}
			if got != c.want {
				t.Errorf("%s: qualifies = %v, want %v", c.name, got, c.want)
			}
		}
		return nil
	})
}

// Two exit-1 endings with empty report bodies are told apart by their raw log's diagnostic
// lines: distinct lines are not a repeat, identical lines are, and two truly silent endings
// still hold so a silent crash cannot loop.
func TestEmptyReportEndingsCompareByRawLogDiagnostic(t *testing.T) {
	const emptyReport = "# run report\n\nbackend: pi\ncomplete: no\nresult: missing\n\n---\n"
	ending := func(t *testing.T, id, diagnostic string) (run.Record, string) {
		dir := t.TempDir()
		path := filepath.Join(dir, id+".log")
		body := "{\"type\":\"turn_start\"}\n"
		if diagnostic != "" {
			body += diagnostic + "\n"
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return run.Record{RunID: id, ItemID: "item-a", LaneID: "lane-1", Backend: "pi", Route: "model",
			State: run.StateExited, ExitCode: code(1), EndCause: run.EndNormalExit,
			ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: path}}}, emptyReport
	}
	cases := []struct {
		name             string
		first, second    string
		wantHeldOnRepeat bool
	}{
		{"distinct diagnostics are not a repeat", "Error: auth refused", "Error: model not found", false},
		{"identical diagnostics repeat", "Error: auth refused", "Error: auth refused", true},
		{"both silent repeat", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, l := passFixture(t, "item-a")
			d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", RunRequest: &run.Request{Backend: "pi"}}
			first, firstLog := ending(t, "run-empty-1", tc.first)
			if held, err := l.recordInfrastructureFailure(context.Background(), d, first, firstLog); err != nil || held {
				t.Fatalf("first empty-report ending = (%v, %v), want recoverable", held, err)
			}
			second, secondLog := ending(t, "run-empty-2", tc.second)
			held, err := l.recordInfrastructureFailure(context.Background(), d, second, secondLog)
			if err != nil {
				t.Fatal(err)
			}
			if held != tc.wantHeldOnRepeat {
				t.Fatalf("second empty-report ending held = %v, want %v", held, tc.wantHeldOnRepeat)
			}
		})
	}
}
