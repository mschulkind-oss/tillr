package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStageBreakerBriefsKeepSavedRequestWordsAtEOF(t *testing.T) {
	for _, tc := range []struct {
		name, trigger, retry, heading string
	}{
		{"mechanic triage", "retry circuit breaker tripped", "", "## Retry breaker diagnosis (read-only)"},
		{"authorized retry", "", "Use the recorded refusal to guide this attempt.", "## Mechanic diagnosis for this one authorized retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := generatedFixture(t)
			id := fileFixtureRequest(t, f, "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"})
			s := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
			if err := s.Stage(t.Context(), StageSpec{
				ItemID: id, LaneID: "lane-1", RunID: "run-breaker-brief", Backend: "claude",
				WorkingDir: WorktreeDir, BaseSHA: runGit(t, f.root, "rev-parse", TrunkRef),
				BreakerTrigger: tc.trigger, BreakerRetryBrief: tc.retry, EndingCapability: run.EndingCallSuspends,
			}); err != nil {
				t.Fatal(err)
			}
			brief := filepath.Join(f.laneRoot, "lane-1", BriefFile)
			if err := probePreflight(t, brief); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(brief)
			if err != nil {
				t.Fatal(err)
			}
			prefix, ok := strings.CutSuffix(string(raw), requestWordsSuffix([]byte(requestWords)))
			if !ok || !strings.Contains(prefix, tc.heading) {
				t.Fatalf("brief does not carry %q before the exact saved words suffix:\n%s", tc.heading, raw)
			}
			if tc.trigger != "" {
				if capability, err := stagedEndingCapability(filepath.Dir(brief)); err != nil || capability != run.EndingFooter {
					t.Fatalf("breaker diagnosis staged landing capability %q, err=%v", capability, err)
				}
				for _, want := range []string{"replaces the generic RESULT/OBSTACLE", "summary set to a string containing one JSON object", "file_defect_and_wait", `{"verdict":"escalate_whale","diagnosis":`} {
					if !strings.Contains(prefix, want) {
						t.Errorf("mechanic ending brief missing %q", want)
					}
				}
			}
		})
	}
}

func TestBreakerRetryWithBriefStartsFreshWorkerSession(t *testing.T) {
	t.Run("check named by refusal step", func(t *testing.T) {
		testBreakerRetryWithBriefStartsFreshWorkerSession(t, run.MechanicFinding{Check: RefusalVerifyNotDone})
	})
	t.Run("criterion from prose judge refusal", func(t *testing.T) {
		testBreakerRetryWithBriefStartsFreshWorkerSession(t, run.MechanicFinding{Criterion: "c2"})
	})
}

func testBreakerRetryWithBriefStartsFreshWorkerSession(t *testing.T, finding run.MechanicFinding) {
	t.Helper()
	finding.Problem = "validation missing"
	finding.Paths = []string{"tools/item-a/result.txt"}
	f, l, base := gitLeanCharterFixture(t, "work-then-judge@v1.json")
	declareWorkerResumeFixture(t, l)
	l.cfg.Policy.Seats[item.SeatMechanic] = "fixture"
	const diagnosis = "Keep the rejected commit and finish the validation."
	steps := &breakerRetrySteps{
		workThenJudgeNormalFailSteps: &workThenJudgeNormalFailSteps{gitLeanSteps: base, rejectAttempts: 1,
			rejectionReport: "# Judge Review\n\nVerdict: CHANGES REQUESTED\n\nFinding 1: c2 needs more validation.\nRESULT: failed\n",
		},
		finding:   finding,
		diagnosis: diagnosis,
	}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('item-a','c2','validate result','not-done','verification-only')`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='work-then-judge@v1' WHERE item_id='item-a'`)
		return err
	})

	result := &LoopResult{}
	pass := func() {
		t.Helper()
		if _, err := l.pass(t.Context(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	for i := 0; i < 6 && steps.judgeCallCount() < 1; i++ {
		pass()
	}
	if len(steps.runs) != 2 || steps.runs[0].NodeID != "work" || steps.runs[1].NodeID != "judge" {
		t.Fatalf("runs before the breaker = %+v, want work then judge", steps.runs)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, RefusalKind, steps.runs[1].RunID).Scan(&raw); err != nil {
			return err
		}
		var refusal refusalPayload
		if err := json.Unmarshal(raw, &refusal); err != nil {
			return err
		}
		if refusal.Step != RefusalVerifyNotDone || len(refusal.UnmetCriteria) != 0 || len(refusal.FailingChecks) != 0 {
			t.Fatalf("expected prose-only judge refusal, got %s", raw)
		}
		return nil
	})
	work := steps.runs[0]
	priorSession, err := ReadSessionID(RunDir(f.root, work.RunID))
	if err != nil || priorSession == "" {
		t.Fatalf("read prior worker session: %q, %v", priorSession, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// Trip the usage breaker without spending more failed attempts.
		if _, err := tx.Exec(`UPDATE runs SET usage_tokens=16000000 WHERE run_id=?`, work.RunID); err != nil {
			return err
		}
		return flowgraph.WriteNodeSession(tx, flowgraph.NodeSessionBinding{
			ItemID: work.ItemID, NodeID: work.NodeID, Seat: work.Seat, Backend: work.Backend, Route: work.Route(),
			SessionID: priorSession, LastRunID: work.RunID, TranscriptLocator: "work.log", UpdatedAt: 1,
		})
	})

	for i := 0; i < 12 && len(steps.workBriefs) < 2; i++ {
		pass()
	}
	if len(steps.runs) < 4 || steps.runs[2].Node != internalplanner.BreakerTriageNode || steps.runs[3].NodeID != "work" || len(steps.workBriefs) != 2 {
		t.Fatalf("runs = %+v, want work, judge, mechanic, work; detail: %s", steps.runs, result.Detail)
	}
	retry := steps.runs[3]
	if retry.Resume || retry.SessionTurn || retry.ResumePrompt != "" {
		t.Fatalf("retry would resume the old worker instead of reading its brief: %+v", retry)
	}
	retrySession, err := ReadSessionID(RunDir(f.root, retry.RunID))
	if err != nil || retrySession == "" || retrySession == priorSession {
		t.Fatalf("retry session = %q, err = %v; want a fresh handle, not %q", retrySession, err, priorSession)
	}
	if !strings.Contains(steps.workBriefs[1], diagnosis) {
		t.Fatalf("retry brief omitted the mechanic's diagnosis:\n%s", steps.workBriefs[1])
	}
	var reviewed, recordedDiagnosis string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.retry.binding.head_sha'), ''), json_extract(payload,'$.diagnosis')
			FROM events WHERE kind=? AND object_id='item-a'`, internalplanner.BreakerTriageKind).Scan(&reviewed, &recordedDiagnosis)
	})
	if reviewed == "" || steps.firstHead != reviewed || reviewed == runGit(t, f.root, "rev-parse", TrunkRef) {
		t.Fatalf("retry started on %s, want reviewed non-trunk commit %s (mechanic: %s)", steps.firstHead, reviewed, recordedDiagnosis)
	}
	restarted, err := NewLoop(l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.readStore(t.Context(), func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, internalplanner.BreakerRetrySpentKind)
		if err != nil {
			return err
		}
		if len(events) != 1 {
			t.Fatalf("spent events = %d, want 1", len(events))
		}
		var spent internalplanner.BreakerRetrySpent
		if err := json.Unmarshal(events[0].Payload, &spent); err != nil {
			return err
		}
		if spent.RetryRunID != retry.RunID || spent.MechanicRunID != steps.runs[2].RunID {
			t.Fatalf("wrong spend: %+v", spent)
		}
		triages, _, err := internalplanner.ReadBreakerLedger(r)
		if err != nil {
			return err
		}
		reason, err := internalplanner.CheckBreakerRetry(r, work.ItemID, spent.MechanicRunID, &triages[work.ItemID].Retry.Binding)
		if err != nil {
			return err
		}
		if reason != "mechanic retry already spent" {
			t.Fatalf("restarted authorization check: %q", reason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

}

type breakerRetrySteps struct {
	*workThenJudgeNormalFailSteps
	diagnosis string
	finding   run.MechanicFinding
}

func (s *breakerRetrySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.Node != internalplanner.BreakerTriageNode {
		return s.workThenJudgeNormalFailSteps.Run(ctx, req)
	}
	s.runs = append(s.runs, req)
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit,
		StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z",
		StatedEnding: &run.StatedEnding{
			Cause: "pass", Source: run.MechanicFinishSource,
			Evidence: mustJSON(run.MechanicVerdict{Verdict: string(runrecovery.StateRetryWithBrief), Diagnosis: s.diagnosis, Findings: []run.MechanicFinding{s.finding}}),
		},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "", nil
}

func TestBreakerMechanicSettlement(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, route string
		want                 runrecovery.State
	}{
		{"close on trunk evidence", "close_obsolete", "", runrecovery.StateCloseObsolete},
		{"prose retry routes to whale", "retry_with_brief", "", runrecovery.StateEscalateWhale},
		{"design amendment", "amend_or_split", "", runrecovery.StateAmendOrSplit},
		{"self-hosted defect", "file_defect_and_wait", settings.BreakerTillrBugFileItem, runrecovery.StateFileDefectAndWait},
		{"consumer defect", "file_defect_and_wait", settings.BreakerTillrBugEscalateWhale, runrecovery.StateEscalateWhale},
		{"explicit escalation", "escalate_whale", "", runrecovery.StateEscalateWhale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture", item.SeatMechanic: "fixture"}
			if tc.route != "" {
				if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte("breaker_tillr_bug_route = \""+tc.route+"\"\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			repoSettings, err := settings.Read(f.root)
			if err != nil {
				t.Fatal(err)
			}
			l.cfg.PostLanding = repoSettings
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens) VALUES('failed-run','item-a','lane-1','fixture','exited',1,2,16000000)`)
				return err
			})
			d := decisionFor(t, l, "item-a").decision
			if !d.BreakerTriage || d.RunRequest == nil || d.RunRequest.Seat != item.SeatMechanic || !strings.Contains(d.RunRequest.EndingContract, "finish_node") {
				t.Fatalf("first breaker trip did not dispatch a mechanic: %+v", d)
			}
			if err := os.WriteFile(filepath.Join(f.root, "check-tool.sh"), []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
				t.Fatal(err)
			}
			id := d.RunRequest.RunID
			sha := runGit(t, f.root, "rev-parse", TrunkRef)
			v := run.MechanicVerdict{Verdict: tc.verdict, Diagnosis: "Check the previous refusal before changing code.", CommitSHA: sha, Command: "./check-tool.sh", Paths: []string{"check-tool.sh"}}
			summary, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			adapterEnding := map[string]string{"kind": "mechanic", "summary": string(summary)}
			if tc.verdict != "retry_with_brief" { // Pi omits the tool key.
				adapterEnding["tool"] = "finish_node"
			}
			raw, err := json.Marshal(adapterEnding)
			if err != nil {
				t.Fatal(err)
			}
			dir := run.DurableDir(l.laneDirPath(d.LaneID), id)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, run.EndingRecordFile), raw, 0644); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,node,state,started_at,finished_at) VALUES(?,'item-a',?,'fixture','mechanic',?,'exited',3,4)`, id, d.LaneID, internalplanner.BreakerTriageNode)
				return err
			})
			code := 0
			ending := run.ResolveStatedEnding(run.StatedEndingInput{DurableDir: dir, State: run.StateExited, ExitCode: &code, ReportBody: "Verdict: " + tc.verdict + "\nRESULT: done"})
			if err := run.WriteStatedEnding(dir, ending); err != nil {
				t.Fatal(err)
			}
			out := l.settleBreakerTriage(ctx, d, run.Record{RunID: id, State: run.StateExited, ExitCode: &code, StatedEnding: ending}, l.cfg.Now())
			if out.err != nil || out.stop != "" {
				t.Fatalf("settlement: stop=%q err=%v", out.stop, out.err)
			}
			if err := l.readStore(ctx, func(r *store.Reader) error {
				var raw string
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id='item-a'`, internalplanner.BreakerTriageKind).Scan(&raw); err != nil {
					return err
				}
				var recorded internalplanner.BreakerTriage
				if err := json.Unmarshal([]byte(raw), &recorded); err != nil {
					return err
				}
				if recorded.Disposition != tc.want {
					t.Fatalf("recorded %+v; want %s", recorded, tc.want)
				}
				if tc.want == runrecovery.StateAmendOrSplit {
					call, err := item.PendingSplitCall(r, "item-a")
					if err != nil || call == nil {
						t.Fatalf("split call = %+v, %v", call, err)
					}
				}
				if tc.want == runrecovery.StateFileDefectAndWait {
					var count int
					if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='item-a' AND blocked_by LIKE 'defect-%'`).Scan(&count); err != nil {
						return err
					}
					if count != 1 {
						t.Fatalf("expected one defect dependency, got %d", count)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.want == runrecovery.StateEscalateWhale {
				next := decisionFor(t, l, "item-a").decision
				if next.Action != ActionHold || next.BreakerTriage || !strings.Contains(next.Reason, v.Diagnosis) {
					t.Fatalf("expected whale hold with diagnosis, got %+v", next)
				}
			}
		})
	}
}

func TestBreakerRetryAuthorizationRejectsStaleEvidenceAndSurvivesStageFailure(t *testing.T) {
	for _, scenario := range []string{"stale edit at settlement", "wrong generation finding", "reviewed commit missing", "stage failure", "edit after Git stage"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
			l.cfg.Lanes = []string{"lane-1"}
			l.cfg.Policy.Seats = map[string]string{"build": "fixture", item.SeatMechanic: "fixture"}
			realStage := l.cfg.Stage
			at := l.cfg.Now()
			trunk := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "commit", "--allow-empty", "-qm", "reviewed candidate")
			reviewed := runGit(t, f.root, "rev-parse", "HEAD")
			runGit(t, f.root, "reset", "--hard", trunk)
			changedRevision := func() {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET edit_revision=edit_revision+1 WHERE item_id='item-a'`)
					return err
				})
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				// Record a finding from before a breaker reset, and a different current refusal.
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens) VALUES
     ('old-run','item-a','lane-1','fixture','exited',1,2,0), ('current-run','item-a','lane-1','fixture','exited',?,?,16000000)`, at.Add(-2*time.Second).UnixMilli(), at.Add(-time.Second).UnixMilli()); err != nil {
					return err
				}
				if err := appendEffect(tx, RefusalKind, "old-run", refusalPayload{ItemID: "item-a", Step: RefusalGate, FailingChecks: []string{"old-check"}}, at.Add(-4*time.Second)); err != nil {
					return err
				}
				if err := appendEffectOn(tx, item.VerdictsWithdrawnKind, "item", "item-a", struct{}{}, at.Add(-3*time.Second)); err != nil {
					return err
				}
				return appendEffect(tx, RefusalKind, "current-run", refusalPayload{ItemID: "item-a", Step: RefusalGate, HeadSHA: reviewed, BaseSHA: trunk, FailingChecks: []string{"current-check"}}, at.Add(-time.Second))
			})
			claim := func() *pendingWork {
				t.Helper()
				plan := decisionFor(t, l, "item-a")
				ok, work, err := l.applyPlan(ctx, plan, trunk, at)
				if !ok || work == nil || err != nil {
					t.Fatalf("claim: ok=%v work=%+v err=%v plan=%+v", ok, work, err, plan.decision)
				}
				return work
			}
			mechanic := claim()
			d := mechanic.Decision
			if !d.BreakerTriage || d.BreakerBinding == nil || d.BreakerBinding.HeadSHA != reviewed || d.BreakerBinding.Generation.EventSeq == 0 {
				t.Fatalf("mechanic dispatch did not bind revision, commit and generation: %+v", d)
			}
			ready, cancelled, err := l.stageAssignedRun(ctx, d, trunk, at, &LoopResult{})
			if ready == nil || cancelled || err != nil {
				fixtureRead(t, f, func(r *store.Reader) error {
					faults, err := ReadItemFaults(r)
					t.Logf("stage faults: %+v", faults)
					return err
				})
				t.Fatalf("stage mechanic: ready=%v cancelled=%v err=%v", ready != nil, cancelled, err)
			}
			if scenario == "stale edit at settlement" {
				changedRevision()
			}
			check := "current-check"
			if scenario == "wrong generation finding" {
				check = "old-check"
			}
			rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: at.Format(time.RFC3339Nano), FinishedAt: at.Format(time.RFC3339Nano)}
			rec.StatedEnding = &run.StatedEnding{Cause: "pass", Source: run.MechanicFinishSource, Evidence: mustJSON(run.MechanicVerdict{
				Verdict: "retry_with_brief", Diagnosis: "finish validation", Findings: []run.MechanicFinding{{Check: check, Problem: "test fails", Paths: []string{"tools/item-a/result.txt"}}},
			})}
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			if out := l.settleBreakerTriage(ctx, *ready, rec, at); out.err != nil || out.stop != "" {
				t.Fatalf("settle mechanic: %+v", out)
			}
			if err := l.markExamined(ctx, *ready); err != nil {
				t.Fatal(err)
			}
			if scenario == "stale edit at settlement" || scenario == "wrong generation finding" {
				plan := decisionFor(t, l, d.ItemID).decision
				if plan.RunRequest != nil || !strings.Contains(plan.Reason, "retry refused:") {
					t.Fatalf("wanted whale hold: %+v", plan)
				}
				return
			}
			work := claim()
			if work.Decision.BreakerRetryRunID != rec.RunID {
				t.Fatalf("missing authorization: %+v", work.Decision)
			}
			switch scenario {
			case "reviewed commit missing":
				object := runGit(t, f.root, "rev-parse", "--path-format=absolute", "--git-path", "objects/"+reviewed[:2]+"/"+reviewed[2:])
				if err := os.Remove(object); err != nil {
					t.Fatal(err)
				}
			case "stage failure":
				l.cfg.Stage = stagerFunc(func(ctx context.Context, spec StageSpec) error {
					if err := realStage.Stage(ctx, spec); err != nil {
						return err
					}
					return Externalf("simulated request staging failure")
				})
			case "edit after Git stage":
				l.cfg.Stage = stagerFunc(func(ctx context.Context, spec StageSpec) error {
					if err := realStage.Stage(ctx, spec); err != nil {
						return err
					}
					changedRevision()
					return nil
				})
			}
			staged, _, err := l.stageAssignedRun(ctx, work.Decision, trunk, at, &LoopResult{})
			if err != nil || staged != nil {
				t.Fatalf("stage should not commit: staged=%v err=%v", staged != nil, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				events, err := r.EventsOfKind(0, internalplanner.BreakerRetrySpentKind)
				if err != nil {
					return err
				}
				if len(events) != 0 {
					t.Fatal("failed stage spent authorization")
				}
				reason, err := internalplanner.CheckBreakerRetry(r, d.ItemID, rec.RunID, work.Decision.BreakerBinding)
				if err != nil {
					return err
				}
				if scenario == "edit after Git stage" {
					if reason != "item edit revision changed" {
						t.Fatalf("expected invalid revision, got %q", reason)
					}
				} else if reason != "" {
					t.Fatalf("authorization no longer available: %s", reason)
				}
				if scenario == "reviewed commit missing" {
					faults, err := ReadItemFaults(r)
					if err != nil {
						return err
					}
					if faults[d.ItemID].Reason != ReasonCandidateLost {
						t.Fatalf("faults = %+v, want candidate-lost", faults)
					}
				}
				return nil
			})
		})
	}
}
