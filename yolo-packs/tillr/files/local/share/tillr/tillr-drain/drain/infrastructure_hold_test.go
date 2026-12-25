package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-run/run"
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
