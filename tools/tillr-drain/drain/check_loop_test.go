package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	workflowir "github.com/mschulkind-oss/tillr/workflow"
)

func TestCheckLoopSettlementAndEventsUseTransitionWriter(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := &Loop{cfg: LoopConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Report: io.Discard, Now: func() time.Time { return time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC) }}}
	stage := WorkflowStage{ID: "build", Kind: "agent", Seat: "build", Access: "write", Check: &workflowir.CheckSpec{Mode: "exec", Argv: []string{"validator"}}}
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", Workflow: &Workflow{Stages: []WorkflowStage{stage}}, NodeIndex: 0, RunRequest: &run.Request{RunID: "run-check", Backend: "fixture"}}
	l.cfg.CheckLoopHooks.Exec = func(context.Context, []string, string) (checkloop.ExecResult, error) {
		return checkloop.ExecResult{ExitCode: 0}, nil
	}
	handled, err := l.settleStageCheckLoop(context.Background(), d, run.Record{RunID: "run-check"}, stage, "base", f.root, "head", "RESULT: done\n", &LoopResult{})
	if err != nil || handled {
		t.Fatalf("settle pass = handled %v, err %v", handled, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var transitions, passes int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='statemachine.transition' AND json_extract(payload,'$.stage_id')='build'`).Scan(&transitions); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='loop.check.pass'`).Scan(&passes); err != nil {
			return err
		}
		if transitions != 2 || passes != 1 {
			t.Fatalf("check records = transitions %d, pass %d; want 2 and 1", transitions, passes)
		}
		return nil
	})
}

func TestCheckLoopNovelFindingsUseWarmAndParkedWriter(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := &Loop{cfg: LoopConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Report: io.Discard, Now: func() time.Time { return time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC) }}}
	laneDir := l.laneDirPath("lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	workflow := &Workflow{Stages: []WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write"}}}
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Workflow: workflow, NodeIndex: 0, Attempt: 1, RunRequest: &run.Request{RunID: "run-warm", Backend: "fixture"}}
	candidate := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID, BaseSHA: "base", HeadSHA: "head"}
	result := checkloop.Result{Outcome: checkloop.OutcomeFindings, Batches: []checkloop.Batch{{Actor: "build", Findings: []checkloop.Finding{{Key: "schema", Text: "missing field"}}}}}
	session := l.checkLoopWriterSession(d, run.Record{RunID: d.RunRequest.RunID}, candidate, result.Batches)
	if session.SessionID != "11111111-1111-4111-8111-111111111111" || session.NodeIndex != 0 {
		t.Fatalf("warm writer session = %+v", session)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, "call-check", landingCall{landingOffer: landingOffer{CallID: "call-check", Tool: "land"}, ItemID: d.ItemID, RunID: d.RunRequest.RunID, SessionID: session.SessionID, Capability: run.EndingCallBlocks, Tool: "land"}, l.cfg.Now())
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		publication, err := l.answerLandingRefusal(tx, candidate, refusalPayload{Step: RefusalVerifyNotDone, Detail: checkLoopFindingDetail(result), WorkerSession: session}, refusalEvidence{}, l.cfg.Now())
		if err != nil {
			return err
		}
		if publication == nil || publication.Call.CallID != "call-check" || publication.Answer.Kind == "" {
			t.Fatalf("parked check publication = %+v", publication)
		}
		return nil
	})
}

func TestCheckLoopSettlementMapsEveryHoldOutcome(t *testing.T) {
	for _, tc := range []struct {
		outcome, reason string
		configure       func(*Loop, *WorkflowStage)
		seedRepeat      bool
	}{
		{outcome: checkloop.OutcomeInfraStalled, reason: ReasonGateStalled, configure: func(l *Loop, _ *WorkflowStage) {
			l.cfg.CheckLoopHooks.Exec = func(context.Context, []string, string) (checkloop.ExecResult, error) {
				return checkloop.ExecResult{ExitCode: 75}, nil
			}
		}},
		{outcome: checkloop.OutcomeConfigHold, reason: ReasonSettleFailed, configure: func(l *Loop, _ *WorkflowStage) {
			l.cfg.CheckLoopHooks.Exec = func(context.Context, []string, string) (checkloop.ExecResult, error) {
				return checkloop.ExecResult{ExitCode: 78}, nil
			}
		}},
		{outcome: checkloop.OutcomeJudgeUnreadable, reason: ReasonJudgeUnreadable, configure: func(l *Loop, stage *WorkflowStage) {
			stage.Check.Mode = "agent"
			l.cfg.CheckLoopHooks.Review = func(context.Context, string, workflowir.CheckSpec) (checkloop.Verdict, error) {
				return checkloop.Verdict{}, nil
			}
		}},
		{outcome: checkloop.OutcomeRepeatedFinding, reason: "owner-stop", seedRepeat: true},
		{outcome: checkloop.OutcomeHardFail, reason: ReasonSettleFailed, configure: func(_ *Loop, stage *WorkflowStage) { stage.Check.Argv = []string{"../escape"} }},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-a")
			l := &Loop{cfg: LoopConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Report: io.Discard, Now: func() time.Time { return time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC) }}}
			stage := WorkflowStage{ID: "build", Kind: "agent", Seat: "build", Access: "write", Check: &workflowir.CheckSpec{Mode: "exec", Argv: []string{"validator"}, InfraRetryMax: 0, MalformedRetryMax: 0}}
			if tc.configure != nil {
				tc.configure(l, &stage)
			}
			head := runGit(t, f.root, "rev-parse", TrunkRef)
			if tc.seedRepeat {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					id := "item-a"
					payload := []byte(`{"item_id":"item-a","stage_id":"build","round":1,"outcome":"findings","input_digest":"` + head + `","findings":[{"finding_key":"old","text":"old"}]}`)
					_, err := tx.Append(event.Event{Kind: checkloop.EventFindingsKind, ObjectType: "item", ObjectID: &id, Payload: payload, At: l.cfg.Now()})
					return err
				})
			}
			d := Decision{ItemID: "item-a", LaneID: "lane-1", Workflow: &Workflow{Stages: []WorkflowStage{stage}}, NodeIndex: 0, RunRequest: &run.Request{RunID: "run-hold", Backend: "fixture"}}
			handled, err := l.settleStageCheckLoop(context.Background(), d, run.Record{RunID: "run-hold"}, stage, f.root, f.root, head, "RESULT: done\n", &LoopResult{})
			if err != nil || !handled {
				t.Fatalf("settle hold = handled %v, err %v", handled, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var reason string
				if err := r.QueryRow(`SELECT json_extract(payload,'$.reason') FROM events WHERE kind=? AND object_id='item-a' ORDER BY seq DESC LIMIT 1`, itemFaultKind).Scan(&reason); err != nil {
					return err
				}
				if reason != tc.reason {
					t.Fatalf("fault reason = %q, want %q", reason, tc.reason)
				}
				return nil
			})
		})
	}
}

func TestCheckLoopHoldAndEscalationMappings(t *testing.T) {
	for _, tc := range []struct{ outcome, reason string }{
		{checkloop.OutcomeInfraStalled, ReasonGateStalled},
		{checkloop.OutcomeConfigHold, ReasonSettleFailed},
		{checkloop.OutcomeJudgeUnreadable, ReasonJudgeUnreadable},
		{checkloop.OutcomeRepeatedFinding, "owner-stop"},
		{checkloop.OutcomeHardFail, ReasonSettleFailed},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			got, ok := checkloop.HoldReason(tc.outcome)
			if !ok || got != tc.reason {
				t.Fatalf("HoldReason(%q) = %q, %v; want %q", tc.outcome, got, ok, tc.reason)
			}
		})
	}
}

func TestCheckLoopGroupSettlementAggregatesReadersInDeclarationOrder(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	group := WorkflowStage{ID: "review", Kind: "check_group", Children: []string{"policy", "landing"}, RepairActorOrder: []string{"designer", "build"}}
	stages := []WorkflowStage{{ID: "policy", Kind: "agent", Seat: "review"}, {ID: "landing", Kind: "agent", Seat: "review"}, group}
	request, active, err := checkloop.RequestFor(group, stages, "build", "digest")
	if err != nil || !active || len(request.Readers) != 2 {
		t.Fatalf("group request = %+v active=%v err=%v", request, active, err)
	}
	calls := make(chan string, 2)
	result, err := checkloop.RunRecorded(context.Background(), checkloop.TransitionWriter{Store: f.storePath}, checkloop.Hooks{
		Review: func(_ context.Context, id string, _ workflowir.CheckSpec) (checkloop.Verdict, error) {
			calls <- id
			return checkloop.Verdict{Valid: true, Status: checkloop.OutcomeFindings, Findings: []checkloop.Finding{{Key: id, Text: id}}}, nil
		},
	}, checkloop.RecordedRequest{ItemID: "item-a", RunID: "run-group", Request: request})
	close(calls)
	if err != nil || result.Outcome != checkloop.OutcomeFindings || len(result.Findings) != 2 {
		t.Fatalf("group result = %+v, %v", result, err)
	}
	if result.Findings[0].Key != "policy" || result.Findings[1].Key != "landing" {
		t.Fatalf("group order = %+v", result.Findings)
	}
}

func TestCheckLoopRepeatedDigestStopsBeforeChecker(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	calls := 0
	hooks := checkloop.Hooks{Review: func(context.Context, string, workflowir.CheckSpec) (checkloop.Verdict, error) {
		calls++
		return checkloop.Verdict{Valid: true, Status: checkloop.OutcomeFindings, Findings: []checkloop.Finding{{Key: "key", Text: "finding"}}}, nil
	}}
	req := checkloop.RecordedRequest{ItemID: "item-a", RunID: "run-1", Request: checkloop.Request{StageID: "review", InputDigest: "same", Spec: workflowir.CheckSpec{Mode: "agent"}}}
	writer := checkloop.TransitionWriter{Store: f.storePath}
	first, err := checkloop.RunRecorded(context.Background(), writer, hooks, req)
	if err != nil || first.Outcome != checkloop.OutcomeFindings {
		t.Fatalf("first = %+v, %v", first, err)
	}
	req.RunID = "run-2"
	second, err := checkloop.RunRecorded(context.Background(), writer, hooks, req)
	if err != nil || second.Outcome != checkloop.OutcomeRepeatedFinding || calls != 1 {
		t.Fatalf("repeat = %+v, %v calls=%d", second, err, calls)
	}
}

func TestCheckLoopWriterSessionOmitsRunIdentityOffWriterNode(t *testing.T) {
	laneRoot := t.TempDir()
	laneDir := filepath.Join(laneRoot, "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("lane-session\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Loop{cfg: LoopConfig{Root: t.TempDir(), LaneRoot: laneRoot}}
	workflow := &Workflow{Stages: []WorkflowStage{
		{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
		{ID: "review", Kind: "agent", Seat: "review", Access: "read"},
	}}
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "review", Workflow: workflow, NodeIndex: 1, RunRequest: &run.Request{RunID: "run-review", Backend: "fixture"}}
	batches := []checkloop.Batch{{Actor: "build"}}
	session := l.checkLoopWriterSession(d, run.Record{RunID: "run-review"}, Candidate{BaseSHA: "base", HeadSHA: "head"}, batches)
	if session.NodeIndex != 0 {
		t.Fatalf("writer node index = %d, want 0", session.NodeIndex)
	}
	if session.SessionID != "" || session.RunID != "" || session.Backend != "" || session.Route != "" {
		t.Fatalf("off-writer session carried run identity: %+v", session)
	}
	if session.LaneDir != laneDir {
		t.Fatalf("lane dir = %q, want %q", session.LaneDir, laneDir)
	}
}
