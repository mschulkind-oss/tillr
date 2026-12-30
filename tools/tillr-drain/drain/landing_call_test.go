package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-run/pihelper"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type landingCallGateSteps struct{ *continuationSteps }

func (s landingCallGateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gates++
	if c.HeadSHA != runGit(s.t, c.Worktree, "rev-parse", "HEAD") || c.HeadSHA == c.BaseSHA {
		s.t.Fatalf("unexpected gate candidate: %+v", c)
	}
	return GateOutcome{Outcome: GateFailed}, nil
}

const standInLandingOffer = `
set -eu
printf '%s\n' "$1" > candidate.txt
git add candidate.txt
git commit -qm "$1"
printf '{"call_id":"%s","commit":"%s","base":"%s","summary":"candidate"}\n' "$1" "$(git rev-parse HEAD)" "$(cat ../base_sha)" > "$YOLO_DURABLE_DIR/offer.tmp"
mv "$YOLO_DURABLE_DIR/offer.tmp" "$YOLO_DURABLE_DIR/landing-offer.json"
exit 29
`

func TestLandingCallOfferAndFooterSettlement(t *testing.T) {
	t.Parallel()
	for _, offers := range []bool{false, true} {
		t.Run(map[bool]string{false: "footer", true: "killed-after-offer-is-written-run-ends-submitted"}[offers], func(t *testing.T) {
			script := `set -eu; echo first > candidate.txt; git add candidate.txt; git commit -qm first; echo 'RESULT: done'`
			if offers {
				script = "set -- first\n" + strings.Replace(standInLandingOffer, "exit 29", "kill -KILL $$", 1)
			}
			f, l, steps, d := continuationDispatchFixture(t, script, false)
			l.cfg.Steps = landingCallGateSteps{steps}
			var result LoopResult
			settleContinuation(t, l, &result)
			if steps.gates != 1 || result.RefusedSteps[RefusalGate] != 1 {
				t.Fatalf("did not judge commit: gates=%d result=%+v", steps.gates, result)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, callOffered).Scan(&count); err != nil {
					return err
				}
				if (count == 1) != offers {
					t.Fatalf("offers=%d", count)
				}
				if !offers {
					return nil
				}
				var raw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=?`, callOffered).Scan(&raw); err != nil {
					return err
				}
				var c landingCall
				if err := json.Unmarshal(raw, &c); err != nil {
					return err
				}
				dir := l.laneDirPath(d.LaneID)
				if c.RunID != d.RunRequest.RunID || c.Base != l.laneBase(d.LaneID) || c.Commit != l.headOf(context.Background(), d.LaneID) || c.SessionID != "33b5f2d2-0cd4-4a49-b293-c58f5635561f" || c.Worktree != l.laneTarget(d.LaneID) || c.RunLog != filepath.Join(dir, c.RunID+".log") {
					t.Fatalf("incorrect call: %+v", c)
				}
				return nil
			})
			if !offers {
				return
			}
			if ok, err := l.intakeLandingOffer(context.Background(), d, run.Record{RunID: d.RunRequest.RunID}, l.laneBase(d.LaneID)); ok != landingOfferSettled || err != nil {
				t.Fatalf("offer replay: %v %v", ok, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, callOffered).Scan(&count); err != nil {
					return err
				}
				if count != 1 {
					t.Fatalf("replay inserted %d call offers", count)
				}
				return nil
			})
		})
	}
}

func TestLandingCallRefusesSecondAnswer(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendLandingCallEvent(tx, callOffered, "first", landingCall{landingOffer: landingOffer{CallID: "first"}, ItemID: "item-a", RunID: "writer"}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendLandingCallEvent(tx, callAnswered, "first", landingAnswer{Kind: "refused", Text: "first"}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendLandingCallEvent(tx, callAnswered, "first", landingAnswer{Kind: "refused", Text: "replacement"}, l.cfg.Now()); err == nil {
			t.Fatal("second answer accepted")
		}
		return nil
	})
}

func TestLandingStateScopesOpenCallsToRunAndSession(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, c := range []landingCall{
			{landingOffer: landingOffer{CallID: "refused", Commit: "old-head"}, ItemID: "item-a", RunID: "run-previous", SessionID: "session"},
			{landingOffer: landingOffer{CallID: "stale-open", Commit: "stale-head"}, ItemID: "item-a", RunID: "run-previous", SessionID: "session"},
			{landingOffer: landingOffer{CallID: "open", Commit: "new-head"}, ItemID: "item-a", RunID: "run-current", SessionID: "session"},
			{landingOffer: landingOffer{CallID: "other-session", Commit: "other-head"}, ItemID: "item-a", RunID: "run-current", SessionID: "other-session"},
		} {
			if err := appendLandingCallEvent(tx, callOffered, c.CallID, c, l.cfg.Now()); err != nil {
				return err
			}
		}
		if err := appendLandingCallEvent(tx, callAnswered, "refused", landingAnswer{CallID: "refused", Kind: "refused", Text: "gate evidence"}, l.cfg.Now()); err != nil {
			return err
		}
		return appendLandingCallEvent(tx, callDelivered, "refused", landingCallDelivery{Form: "tool-result", RunID: "run-previous"}, l.cfg.Now())
	})
	state, err := l.landingState(context.Background(), "item-a", "run-current", "session")
	if err != nil {
		t.Fatal(err)
	}
	open := state["open"].([]landingOffer)
	refused := state["refused"].([]landingRefusal)
	if len(open) != 1 || open[0].CallID != "open" || len(refused) != 1 || refused[0] != (landingRefusal{Commit: "old-head", Answer: "gate evidence"}) {
		t.Fatalf("wrong state: %+v", state)
	}

	state, err = l.landingState(context.Background(), "item-a", "run-next", "session")
	if err != nil {
		t.Fatal(err)
	}
	if open = state["open"].([]landingOffer); len(open) != 0 {
		t.Fatalf("attempt run-next inherited stale open calls from prior runs: %+v", open)
	}

	d := Decision{ItemID: "item-a", LaneID: "lane-next", RunRequest: &run.Request{RunID: "run-next"}}
	durable := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
	if err := os.MkdirAll(durable, 0o700); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(durable, "landing-state.json"), `{"open":[{"call_id":"stale-open"}],"refused":[]}`)
	if err := l.stageLandingAnswer(context.Background(), d, &StageSpec{SessionID: "session"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(durable, "landing-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var staged struct {
		Open []landingOffer `json:"open"`
	}
	if err := json.Unmarshal(raw, &staged); err != nil {
		t.Fatal(err)
	}
	if len(staged.Open) != 0 {
		t.Fatalf("staged landing-state.json inherited a previous run's open call: %s", raw)
	}
}

func returnedLandingFixture(t *testing.T, transcript string) (refusalLoopFixture, *Loop, Decision, string) {
	t.Helper()
	script := "set -- first\n" + standInLandingOffer
	if transcript != "" {
		script = strings.Replace(script, `"summary":"candidate"`, `"summary":"candidate","transcript":"`+transcript+`"`, 1)
	}
	f, l, steps, first := continuationDispatchFixture(t, script, false)
	for _, dir := range []string{l.laneDirPath(first.LaneID), RunDir(l.cfg.Root, first.RunRequest.RunID)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, endingCapabilityFile), []byte(run.EndingCallSuspends+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	declareWorkerResumeFixture(t, l)
	l.cfg.Steps = landingCallGateSteps{steps}
	var result LoopResult
	settleContinuation(t, l, &result)
	p := mustPlan(t, l)[0]
	if p.decision.RunRequest == nil || !p.decision.RunRequest.SessionTurn || p.decision.LaneID != first.LaneID {
		t.Fatalf("not reopening the original session: %+v", p.decision)
	}
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	d := applyReturnedTurn(t, l, p, l.laneBase(first.LaneID))
	dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
	return f, l, d, dir
}

func TestReturnedLandingAnswerStaging(t *testing.T) {
	t.Parallel()
	for _, transcript := range []string{"", "/session/file.jsonl"} {
		t.Run(map[bool]string{true: "path", false: "no-path"}[transcript != ""], func(t *testing.T) {
			f, l, d, dir := returnedLandingFixture(t, transcript)
			fixtureRead(t, f, func(r *store.Reader) error {
				var raw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=?`, callOffered).Scan(&raw); err != nil {
					return err
				}
				var c struct {
					Transcript string `json:"transcript"`
				}
				if err := json.Unmarshal(raw, &c); err != nil {
					return err
				}
				if c.Transcript != transcript {
					t.Fatalf("record transcript = %q, want %q", c.Transcript, transcript)
				}
				return nil
			})
			path, pathErr := os.ReadFile(filepath.Join(dir, "landing-transcript"))
			if transcript == "" {
				if !os.IsNotExist(pathErr) {
					t.Fatalf("unexpected transcript: %q, %v", path, pathErr)
				}
			} else if pathErr != nil || string(path) != transcript+"\n" {
				t.Fatalf("staged transcript = %q, %v", path, pathErr)
			}
			raw, err := os.ReadFile(filepath.Join(dir, landingAnswerFile))
			if err != nil {
				t.Fatal(err)
			}
			var answer landingAnswer
			if err := json.Unmarshal(raw, &answer); err != nil {
				t.Fatal(err)
			}
			if answer.CallID != "first" || answer.Kind != "refused" || answer.Stage != "gate" || !strings.Contains(answer.Text, d.RunRequest.RunID) {
				t.Fatalf("wrong staged answer: %+v", answer)
			}
			if err := l.reconcileLandingDelivery(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, callDelivered).Scan(&count); err != nil {
					return err
				}
				if count != 0 {
					t.Fatal("staging alone recorded a delivery")
				}
				return nil
			})
		})
	}
}

func TestLandingCallDeliversRefusalsAsToolResults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapter, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"gate", "judge", "fence", "missing-transcript", "open-refusal"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			stage := scenario
			if scenario == "missing-transcript" || scenario == "open-refusal" {
				stage = "gate"
			}
			bin := t.TempDir()
			transcript := filepath.Join(bin, "session.jsonl")
			// Pi is the only stand-in at the reopening seam: run-pi must choose
			// promptless delivery from the held call before invoking it.
			if err := writeForkSafe(filepath.Join(bin, "pi"), []byte(`#!/usr/bin/env python3
import json, os, pathlib, sys
scr = pathlib.Path(os.environ['YOLO_DURABLE_DIR'])
prompt = sys.stdin.buffer.read()
if os.environ['TILLR_SESSION_MODE'] == 'new':
    assert b'document lint: invalid heading' in prompt, prompt
    (scr / 'fresh-prompt').write_bytes(prompt)
    sys.exit(0)
if os.environ.get('LANDING_OPEN_REFUSAL') == '1':
    print('Pi refused to open the recorded session', file=sys.stderr)
    sys.exit(1)
(scr / 'received-prompt').write_bytes(prompt)
assert os.environ['TILLR_SESSION_MODE'] == 'resume'
session = sys.argv[sys.argv.index('--session') + 1]
path = pathlib.Path((scr / 'landing-transcript').read_text().rstrip('\n'))
header, call = [json.loads(line) for line in path.read_text().splitlines()]
assert header['id'] == session
answer = json.loads((scr / 'landing-answer.json').read_text())
assert call['message']['content'][0]['id'] == answer['call_id']
with path.open('a') as out:
    out.write(json.dumps(dict(type='message', id='result', parentId=call['id'], message=dict(
        role='toolResult', toolName='land', toolCallId=answer['call_id'], isError=True,
        content=[dict(type='text', text=answer['text'])], details=answer))) + '\n')
`), 0700); err != nil {
				t.Fatal(err)
			}
			agentDir := t.TempDir()
			// run-pi checks both writer packages before it starts the stub harness.
			for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
				if err := os.MkdirAll(filepath.Join(agentDir, "yolo-patched", pkg), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			childEnv := []string{
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"TILLR_DEPLOYED_PI_AGENT_DIR=" + agentDir,
			}
			script := "set -- first\n" + strings.Replace(standInLandingOffer, `"summary":"candidate"`, `"summary":"candidate","transcript":`+strconv.Quote(transcript), 1)
			if stage == "fence" {
				script = "mkdir -p .forks\n" + strings.ReplaceAll(strings.ReplaceAll(script, "candidate.txt", ".forks/outside.txt"), "git add ", "git add -f ")
			}
			f, l, steps, first := continuationDispatchFixture(t, script, false)
			steps.process = &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: l.cfg.Now, RunBin: continuationRunBin(t), ChildEnv: childEnv}
			if stage == "fence" {
				commitDenyListFixture(t, f.root)
			}
			lane := l.laneDirPath(first.LaneID)
			firstDir := RunDir(f.root, first.RunRequest.RunID)
			for _, dir := range []string{lane, firstDir} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(dir, endingCapabilityFile), run.EndingCallSuspends+"\n")
			}
			session, err := ReadSessionID(lane)
			if err != nil || session == "" {
				t.Fatalf("original session: %q %v", session, err)
			}
			parked := `{"type":"session","id":` + strconv.Quote(session) + "}\n" +
				`{"type":"message","id":"offered","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","name":"land","id":"first"}]}}` + "\n"
			writeForkFile(t, transcript, parked)
			base := l.laneBase(first.LaneID)
			head := runGit(t, l.laneTarget(first.LaneID), "rev-parse", "HEAD")
			var evidence []string
			var detail []string
			switch stage {
			case "gate":
				l.cfg.Steps = &designRepairSteps{returnedLandingSteps: &returnedLandingSteps{continuationSteps: steps, root: f.root}, failures: 1, output: triageFixtureBlock}
				writeForkFile(t, filepath.Join(firstDir, GatePlanRecord), `{"record_version":1,"kind":"gate.plan","id":"plan","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"checks":[{"check_id":"documents","command":["lint-docs","--strict"]}]}}`)
				evidence = []string{filepath.Join(firstDir, "documents.log")}
				detail = []string{"Check: documents", `Command: ["lint-docs" "--strict"]`, "document lint: invalid heading",
					"check go-drain", "case: TestGatheredWriteFairness", "at: tools/tillr-drain/drain/gathered_fairness_test.go:113",
					"assertion: a check asserts elapsed time", "reproduce only this case: " + triageFixtureOneCase, "not the whole suite"}
			case "judge":
				l.cfg.Policy.Seats = map[string]string{"review": "reviewer"}
				l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: fixtureAdapterPath(t), Model: "review-model"}
				// This fixture selects review after staging the worker. Model the
				// selection migration rather than relying on a late mode toggle.
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE workflow_selections SET graph=? WHERE item_id='item-a'`, schema.CompatibilityJudgeGraph(singleWorkerWorkflow, ""))
					return err
				})
				l.cfg.Steps = &judgeRouteSteps{workflowSteps: &workflowSteps{t: t, f: f}, mode: "not-done", workerHead: head}
				evidence = []string{"commit:" + head}
				detail = []string{"Criterion c1 (content): the first judge reason"}
			case "fence":
				detail = []string{".forks/outside.txt matches denied entry"}
			}
			declareWorkerResumeFixture(t, l)
			var result LoopResult
			settleContinuation(t, l, &result)
			plans := mustPlan(t, l)
			if len(plans) != 1 || plans[0].decision.RunRequest == nil || !plans[0].decision.RunRequest.SessionTurn || plans[0].decision.LaneID != first.LaneID {
				t.Fatalf("%s refusal did not plan a turn in the original session: %+v (settlement: %+v)", stage, plans, result)
			}
			p := plans[0]
			p.decision.RunRequest.Command = []string{adapter, "--backend", "pi", "--model", "fixture", "--effort", "low"}
			l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
			d := applyReturnedTurn(t, l, p, base)
			dir := run.DurableDir(lane, d.RunRequest.RunID)
			if scenario == "missing-transcript" {
				if err := os.Remove(transcript); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "open-refusal" {
				steps.process.ChildEnv = append(append([]string(nil), childEnv...), "LANDING_OPEN_REFUSAL=1")
			}
			rec, log, err := steps.Run(ctx, *d.RunRequest)
			wantExit := 0
			if stage != scenario {
				wantExit = 1
			}
			if err != nil || rec.ExitCode == nil || *rec.ExitCode != wantExit {
				exit := "missing"
				if rec.ExitCode != nil {
					exit = strconv.Itoa(*rec.ExitCode)
				}
				stderr, _ := os.ReadFile(filepath.Join(lane, "stream.err"))
				t.Fatalf("reopen: exit %s, want %d; err=%v\nlog: %s\nstream.err: %s", exit, wantExit, err, log, stderr)
			}
			if stage != scenario {
				// A second failed resume (already carrying ReasonResumeFailed) holds rather than replacing again.
				d.Reason = ReasonResumeFailed
				outcome := l.settle(ctx, d, rec, log, base, "tick", l.cfg.Now(), &result, nil, nil, false)
				if outcome.err != nil || outcome.stop != "" {
					t.Fatalf("fresh fallback: %+v", outcome)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var count int
					if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, callDelivered).Scan(&count); err != nil {
						return err
					}
					if count != 0 {
						t.Fatal("failed open recorded a delivery to the original session")
					}
					faults, err := ReadItemFaults(r)
					if err != nil {
						return err
					}
					if fault, ok := faults[d.ItemID]; !ok || fault.Reason != ReasonResumeFailed {
						t.Fatalf("expected resume-failed hold, got %+v (%v)", fault, ok)
					}
					return nil
				})
				return
			}
			prompt, err := os.ReadFile(filepath.Join(dir, "received-prompt"))
			if err != nil || len(prompt) != 0 {
				t.Fatalf("reopened prompt = %q / %v", prompt, err)
			}
			body, err := os.ReadFile(transcript)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
			if len(lines) != 3 || !strings.HasPrefix(string(body), parked) {
				t.Fatalf("expected session, parked call, and result only: %s", body)
			}
			var resultEntry struct {
				Message struct {
					Role    string
					Details landingAnswer
				}
			}
			if err := json.Unmarshal([]byte(lines[2]), &resultEntry); err != nil {
				t.Fatal(err)
			}
			answer := resultEntry.Message.Details
			if resultEntry.Message.Role != "toolResult" || answer.CallID != "first" || answer.Kind != "refused" || answer.Stage != stage || !reflect.DeepEqual(answer.Evidence, evidence) || !landingResultPersisted(body, session, answer) {
				t.Fatalf("not the expected persisted error result: %+v", resultEntry)
			}
			if !strings.HasPrefix(answer.Text, "ANSWER: refused\n") {
				t.Fatalf("wrong answer heading: %q", answer.Text)
			}
			for _, want := range append(detail, "Offer commit: "+head, "Branch head: "+head, "Last base: "+base, "Turn: "+d.RunRequest.RunID, "Scratch: "+dir) {
				if !strings.Contains(answer.Text, want) {
					t.Errorf("answer lacks %q: %s", want, answer.Text)
				}
			}
			if stage == "gate" {
				// The failing case opens the answer: before the offer lines and the logs.
				if at, offer := strings.Index(answer.Text, "check go-drain"), strings.Index(answer.Text, "Offer commit:"); at < 0 || offer < at || !strings.Contains(answer.Text[:offer], failureHeading) {
					t.Errorf("the failing case is not at the top of the answer: %s", answer.Text)
				}
			}
			outcome := l.settle(ctx, d, rec, log, base, "tick", l.cfg.Now(), &LoopResult{}, nil, nil, false)
			if outcome.err != nil || outcome.stop != "" {
				t.Fatalf("settle reopened run: %+v", outcome)
			}
			assertDelivered := func() {
				fixtureRead(t, f, func(r *store.Reader) error {
					var count int
					var id, form, runID string
					if err := r.QueryRow(`SELECT count(*), COALESCE(MAX(object_id),''), COALESCE(MAX(json_extract(payload,'$.form')),''), COALESCE(MAX(json_extract(payload,'$.run_id')),'') FROM events WHERE kind=?`, callDelivered).Scan(&count, &id, &form, &runID); err != nil {
						return err
					}
					if count != 1 || id != "first" || form != "tool-result" || runID != d.RunRequest.RunID {
						t.Fatalf("delivery: count=%d call=%q form=%q run=%q", count, id, form, runID)
					}
					return nil
				})
			}
			assertDelivered()
			if err := l.reconcileLandingDelivery(ctx, d); err != nil {
				t.Fatal(err)
			}
			assertDelivered()
		})
	}
}

func TestLandingTranscriptIsWrittenBeforeAnswer(t *testing.T) {
	t.Parallel()
	_, l, d, dir := returnedLandingFixture(t, "/session/file.jsonl")
	if err := os.Remove(filepath.Join(dir, landingAnswerFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "landing-transcript")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "landing-transcript"), 0700); err != nil {
		t.Fatal(err)
	}
	spec := StageSpec{SessionID: d.Returned.WorkerSession.SessionID}
	if err := l.stageLandingAnswer(context.Background(), d, &spec); err == nil {
		t.Fatal("staging should fail when the transcript path cannot be written")
	}
	if _, err := os.Stat(filepath.Join(dir, landingAnswerFile)); !os.IsNotExist(err) {
		t.Fatalf("answer published before transcript: %v", err)
	}
}

func TestLandingCallAnswerCannotExistBeforeOfferProcessExits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
	rec := run.Record{RunID: d.RunRequest.RunID}
	child := exec.Command("sleep", "60")
	child.Env = append(os.Environ(), "TILLR_RUN_ID="+rec.RunID, "TILLR_LOOP_STORE="+f.storePath)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if got, err := l.intakeLandingOffer(ctx, d, rec, l.laneBase(d.LaneID)); got != landingOfferAbsent || err == nil || !strings.Contains(err.Error(), "processes survive") {
		t.Fatalf("offer with surviving child: %v / %v", got, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind IN (?,?)`, callOffered, callAnswered).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("recorded %d call events while the child survived", count)
		}
		return nil
	})
}

func TestLandingMessageWaitsForRunEnd(t *testing.T) {
	t.Parallel()
	f, l, d, dir := returnedLandingFixture(t, "")
	if err := os.WriteFile(filepath.Join(dir, "landing-delivery"), []byte("message\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.Env = append(os.Environ(), "TILLR_RUN_ID="+d.RunRequest.RunID, "TILLR_LOOP_STORE="+f.storePath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if err := l.reconcileLandingDelivery(context.Background(), d); err == nil || !strings.Contains(err.Error(), "processes survive") {
		t.Fatalf("live run: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, callDelivered).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("delivered while live: %d", count)
		}
		return nil
	})
}

func TestLandingDeliveryForms(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"message", "tool-result", "absent"} {
		t.Run(form, func(t *testing.T) {
			f, l, d, dir := returnedLandingFixture(t, "")
			if form != "absent" {
				if err := os.WriteFile(filepath.Join(dir, "landing-delivery"), []byte(form+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// A directory is not a readable transcript: message must not inspect it.
			if err := os.WriteFile(filepath.Join(dir, "landing-transcript"), []byte(dir+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if form == "message" {
				if err := l.reconcileLandingDelivery(context.Background(), d); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := l.reconcileLandingDelivery(context.Background(), d); err == nil {
					t.Fatal("tool-result must inspect transcript")
				}
				var answer landingAnswer
				raw, err := os.ReadFile(filepath.Join(dir, landingAnswerFile))
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &answer); err != nil {
					t.Fatal(err)
				}
				details, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}
				text, err := json.Marshal(answer.Text)
				if err != nil {
					t.Fatal(err)
				}
				session := d.Returned.WorkerSession.SessionID
				transcript := `{"type":"session","id":"` + session + `"}` + "\n" + `{"type":"message","id":"r","parentId":null,"message":{"role":"toolResult","toolName":"land","toolCallId":"first","isError":true,"content":[{"type":"text","text":` + string(text) + `}],"details":` + string(details) + `}}` + "\n"
				path := filepath.Join(dir, "session.jsonl")
				if err := os.WriteFile(path, []byte(transcript), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "landing-transcript"), []byte(path+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := l.reconcileLandingDelivery(context.Background(), d); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.reconcileLandingDelivery(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var count int
				var got string
				if err := r.QueryRow(`SELECT count(*), COALESCE(MAX(json_extract(payload,'$.form')),'') FROM events WHERE kind=?`, callDelivered).Scan(&count, &got); err != nil {
					return err
				}
				want := "tool-result"
				if form == "message" {
					want = form
				}
				if count != 1 || got != want {
					t.Fatalf("delivery count=%d form=%q, want 1 %q", count, got, want)
				}
				return nil
			})
		})
	}
}

func TestLandingCallLoopRecordsShippedCapabilities(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		script         string
		wantPi         string
		wantFeatures   []string
		wantCapability string
	}{
		{
			name:           "supported",
			script:         "printf '[\"parked-tool-calls\"]\\n'",
			wantPi:         run.EndingCallSuspends,
			wantFeatures:   []string{"parked-tool-calls"},
			wantCapability: run.EndingCallSuspends,
		},
		{
			name:           "rejects",
			script:         "exit 2",
			wantPi:         run.EndingFooter,
			wantCapability: run.EndingFooter,
		},
		{
			name:           "unsupported",
			script:         "printf '[\"other\"]\\n'",
			wantPi:         run.EndingFooter,
			wantFeatures:   []string{"other"},
			wantCapability: run.EndingFooter,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			piPath := filepath.Join(bin, "pi")
			if err := writeForkSafe(piPath, []byte("#!/bin/sh\n"+tc.script+"\n"), 0755); err != nil {
				t.Fatal(err)
			}
			fakeClaude(t, bin, "echo 'No conversation found to continue' >&2; exit 1")
			f, l := passFixture(t)
			l.cfg.ChildEnv = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
			l.cfg.Policy.Backends = map[string]Backend{}
			want := map[string]string{}
			for _, name := range []string{"agy", "claude", "muse", "pi"} {
				adapter, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", name, "run"))
				if err != nil {
					t.Fatal(err)
				}
				l.cfg.Policy.Backends[name] = Backend{Adapter: adapter}
				want[adapter] = run.EndingFooter
				if name == "pi" {
					want[adapter] = tc.wantPi
				}
			}
			if _, err := l.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var raw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=?`, endingCapabilitiesKind).Scan(&raw); err != nil {
					return err
				}
				got := map[string]string{}
				if err := json.Unmarshal(raw, &got); err != nil {
					return err
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("effective capabilities %v; want %v", got, want)
				}
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, piFeaturesKind).Scan(&count); err != nil {
					return err
				}
				if count != 1 {
					t.Fatalf("pi features events=%d, want 1", count)
				}
				var featRaw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=?`, piFeaturesKind).Scan(&featRaw); err != nil {
					return err
				}
				var feat struct {
					Path       string   `json:"path"`
					Capability string   `json:"capability"`
					Features   []string `json:"features"`
				}
				if err := json.Unmarshal(featRaw, &feat); err != nil {
					return err
				}
				if feat.Path != piPath || feat.Capability != tc.wantCapability || !reflect.DeepEqual(feat.Features, tc.wantFeatures) {
					t.Fatalf("pi features payload=%+v, want path=%q capability=%q features=%v", feat, piPath, tc.wantCapability, tc.wantFeatures)
				}
				return nil
			})
		})
	}
}

func TestLandingCallLoopWithoutPiBackendSkipsProbe(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	marker := filepath.Join(bin, "pi-started")
	piPath := filepath.Join(bin, "pi")
	if err := writeForkSafe(piPath, []byte("#!/bin/sh\n: > "+marker+"\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	fakeClaude(t, bin, "echo 'No conversation found to continue' >&2; exit 1")
	f, l := passFixture(t)
	l.cfg.ChildEnv = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	l.cfg.Policy.Backends = map[string]Backend{}
	want := map[string]string{}
	for _, name := range []string{"agy", "claude", "muse"} {
		adapter, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", name, "run"))
		if err != nil {
			t.Fatal(err)
		}
		l.cfg.Policy.Backends[name] = Backend{Adapter: adapter}
		want[adapter] = run.EndingFooter
	}
	if _, err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("loop without pi backend started pi (stat err=%v)", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=?`, endingCapabilitiesKind).Scan(&raw); err != nil {
			return err
		}
		got := map[string]string{}
		if err := json.Unmarshal(raw, &got); err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("effective capabilities %v; want %v", got, want)
		}
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, piFeaturesKind).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("pi features events=%d, want 0", count)
		}
		return nil
	})
}

func TestLandingCallClosesOnProvenSupersededOrWithdrawn(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"proven", "superseded", "withdrawn"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			at := l.cfg.Now()
			tip := runGit(t, f.root, "rev-parse", TrunkRef)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := appendLandingCallEvent(tx, callOffered, "call", landingCall{landingOffer: landingOffer{CallID: "call", Commit: tip}, ItemID: "item-a", RunID: "run"}, at); err != nil {
					return err
				}
				switch outcome {
				case "superseded":
					_, err := tx.Exec(`UPDATE items SET state='resolved-elsewhere' WHERE item_id='item-a'`)
					return err
				case "withdrawn":
					_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`)
					return err
				default:
					return recordFixtureLanding(tx, "item-a", "run", tip, 1)
				}
			})
			if outcome == "proven" {
				if err := l.reconcileLandingCalls(ctx); err != nil {
					t.Fatal(err)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var landed, closed int
					err := r.QueryRow(`SELECT count(*) FILTER (WHERE kind=?),count(*) FILTER (WHERE kind=?) FROM events WHERE object_type='call'`, callLanded, callClosed).Scan(&landed, &closed)
					if err == nil && (landed != 1 || closed != 0) {
						t.Fatalf("before proof: %d landings and %d closes", landed, closed)
					}
					return err
				})
				runGit(t, f.root, "update-ref", GreenRef, tip)
			}
			for range 2 {
				if err := l.reconcileLandingCalls(ctx); err != nil {
					t.Fatal(err)
				}
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var reason string
				var count int
				err := r.QueryRow(`SELECT count(*),COALESCE(MAX(json_extract(payload,'$.reason')),'') FROM events WHERE object_type='call' AND kind=?`, callClosed).Scan(&count, &reason)
				if err == nil && (count != 1 || reason != outcome) {
					t.Fatalf("closed %d times as %q; want %q", count, reason, outcome)
				}
				return err
			})
		})
	}
}

func TestLandingCallReplayDistinguishesOpenSettledAndDuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, steps, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
	req := *d.RunRequest
	base := l.laneBase(d.LaneID)
	rec := run.Record{RunID: req.RunID}
	for range 2 {
		got, err := l.intakeLandingOffer(ctx, d, rec, base)
		if err != nil || got != landingOfferSubmitted {
			t.Fatalf("open replay: %v, %v", got, err)
		}
	}
	original, err := os.ReadFile(filepath.Join(run.DurableDir(l.laneDirPath(d.LaneID), req.RunID), landingOfferFile))
	if err != nil {
		t.Fatal(err)
	}
	req.RunID = "later-run"
	d.RunRequest = &req
	dir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(dir, landingOfferFile), string(original))
	got, err := l.intakeLandingOffer(ctx, d, run.Record{RunID: req.RunID}, base)
	if err != nil || got != landingOfferDuplicate {
		t.Fatalf("later replay: %v, %v", got, err)
	}
	var report bytes.Buffer
	l.cfg.Report = &report
	outcome := l.settle(ctx, d, run.Record{RunID: req.RunID}, "", base, "tick", l.cfg.Now(), &LoopResult{}, nil, nil, false)
	if outcome.err != nil || outcome.stop != "" || steps.gates != 0 {
		t.Fatalf("duplicate was judged: %+v, gates=%d", outcome, steps.gates)
	}
	if got := report.String(); !strings.Contains(got, req.RunID) || !strings.Contains(got, "repeated a landing call already recorded") {
		t.Fatalf("duplicate report = %q, want run ID %q and repeat notice", got, req.RunID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		err := r.QueryRow(`SELECT count(*) FROM events WHERE object_type='call'`).Scan(&count)
		if err == nil && count != 1 {
			t.Fatalf("recorded %d call events, want 1", count)
		}
		return err
	})
	if c := itemConflict(t, f); c.ConflictID != "" {
		t.Fatalf("duplicate raised conflict: %+v", c)
	}
}

func TestLandingCallReplayRejectsChangedHeadOrBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
	rec := run.Record{RunID: d.RunRequest.RunID}
	base := l.laneBase(d.LaneID)
	if got, err := l.intakeLandingOffer(ctx, d, rec, base); err != nil || got != landingOfferSubmitted {
		t.Fatalf("initial offer: %v, %v", got, err)
	}
	baseFile := filepath.Join(l.laneDirPath(d.LaneID), BaseSHAFile)
	writeForkFile(t, baseFile, "different-base\n")
	if got, err := l.intakeLandingOffer(ctx, d, rec, base); err != nil || got != landingOfferMissingCommit {
		t.Fatalf("unfinished replay under a different base = (%v, %v), want (%v, nil): a no-op refusal, not a settle fault", got, err, landingOfferMissingCommit)
	}
	writeForkFile(t, baseFile, base+"\n")
	target := l.laneTarget(d.LaneID)
	writeForkFile(t, filepath.Join(target, "candidate.txt"), "changed after offer\n")
	runGit(t, target, "add", "candidate.txt")
	runGit(t, target, "commit", "-qm", "advance after offer")
	if got, err := l.intakeLandingOffer(ctx, d, rec, base); err != nil || got != landingOfferMissingCommit {
		t.Fatalf("unfinished replay under a different HEAD = (%v, %v), want (%v, nil): a no-op refusal, not a settle fault", got, err, landingOfferMissingCommit)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callAnswered, "first", landingAnswer{CallID: "first", Kind: "refused"}, l.cfg.Now())
	})
	if got, err := l.intakeLandingOffer(ctx, d, rec, base); err != nil || got != landingOfferSettled {
		t.Fatalf("settled replay: %v, %v", got, err)
	}
}

func TestLandingCallReplayHoldsNoChangeWithoutRebaseReceipt(t *testing.T) {
	ctx := context.Background()
	steps := &singleWorkerNoChangeSteps{callSuspend: true}
	f, l := setupSingleWorkerNoChange(t, ctx, steps, run.EndingCallSuspends)
	l.cfg.Lanes = []string{"lane-1"}
	l.build = BuildStamp{Revision: "before-restart", Digest: "before-restart"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: %v, %v", ok, err)
	}
	staged, err := l.stageDispatches(ctx, []Decision{p.decision}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage: %v (len=%d)", err, len(staged))
	}
	d := staged[0]
	rec, _, err := steps.Run(ctx, *d.RunRequest)
	if err != nil {
		t.Fatal(err)
	}

	// The fc4dfae20a part's call and HEAD match after an in-run fast-forward,
	// but both staged base pins still name the old commit and the receipt is absent.
	target := l.laneTarget(d.LaneID)
	writeForkFile(t, filepath.Join(f.root, "trunk-change.txt"), "already on trunk\n")
	runGit(t, f.root, "add", "trunk-change.txt")
	runGit(t, f.root, "commit", "-qm", "advance trunk during the run")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, target, "merge", "--ff-only", head)
	offer := landingOffer{
		CallID: "toolu_01CAUcera1SFSGfthewwKzxo", Tool: "no_change", Base: head,
		Finding: &landingOfferFinding{Cause: "criterion already met", Evidence: "focused guard test passed on the rebased tip", WhyNoChange: "the exemption already exists"},
	}
	offerPath := filepath.Join(run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID), landingOfferFile)
	if err := writeLandingArtifact(filepath.Dir(offerPath), landingOfferFile, offer); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(offerPath)
	if err != nil {
		t.Fatal(err)
	}

	graphPass(t, l, &LoopResult{})
	assertHeld := func() {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault := faults[d.ItemID]
			if fault.Reason != ReasonCandidateMismatch || fault.RunID != rec.RunID || fault.HeadSHA != head {
				t.Fatalf("fault = %+v, want the original run held for a candidate mismatch", fault)
			}
			for _, want := range []string{offer.CallID, "staged base " + base, "HEAD " + head, "whale"} {
				if !strings.Contains(fault.Detail, want) {
					t.Fatalf("fault detail = %q, missing %q", fault.Detail, want)
				}
			}
			var holds, settled, exams int
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, itemFaultKind, d.ItemID).Scan(&holds); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id=? OR kind=?`, offer.CallID, noChangeKind).Scan(&settled); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, examinationClaimedKind, rec.RunID).Scan(&exams); err != nil {
				return err
			}
			if holds != 1 || settled != 0 || exams != 1 {
				t.Fatalf("hold events=%d, call or no_change events=%d, examination claims=%d; want one examination, one hold and no settlement", holds, settled, exams)
			}
			return nil
		})
	}
	assertHeld()

	unknown := filepath.Join(target, "unknown.txt")
	writeForkFile(t, unknown, "keep this edit\n")
	next := replaceGraphLoop(t, f, l, steps)
	next.build = BuildStamp{Revision: "after-restart", Digest: "after-restart"}
	if err := next.releasePreUpgradeSettleFaults(ctx); err != nil {
		t.Fatal(err)
	}
	graphPass(t, next, &LoopResult{})
	assertHeld()
	if raw, err := os.ReadFile(unknown); err != nil || string(raw) != "keep this edit\n" {
		t.Fatalf("unknown edit = %q, %v", raw, err)
	}
	if raw, err := os.ReadFile(offerPath); err != nil || !bytes.Equal(raw, original) {
		t.Fatalf("original offer changed: %q, %v", raw, err)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != head || l.laneFile(d.LaneID, BaseSHAFile) != base || steps.runs != 1 {
		t.Fatalf("restart changed worktree or dispatched a replacement: HEAD=%s staged base=%s runs=%d", got, l.laneFile(d.LaneID, BaseSHAFile), steps.runs)
	}
}

func TestLandingCallAnswersJudgeAndRevertFromTheirDurableRecords(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"judge", "reverted"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return appendLandingCallEvent(tx, callOffered, "call", landingCall{landingOffer: landingOffer{CallID: "call", Commit: "offered", Base: "base"}, ItemID: "item-a", RunID: "writer"}, l.cfg.Now())
			})
			switch outcome {
			case "judge":
				c := Candidate{RunID: "different-candidate", ItemID: "item-a", Judge: &JudgeReceipt{Writers: []JudgeWriter{{RunID: "writer"}}, Raw: json.RawMessage(`{"verdicts":[{"criterion_id":"c1","verdict":"not-done","reason":"check failed","evidence":["commit:head"]},{"criterion_id":"c2","verdict":"not-done","reason":"missing candidate test","evidence":["node:work"]}]}`)}}
				if err := l.holdJudge(ctx, c, "judge", ReasonEvalFailed, "check failed", &LoopResult{}); err != nil {
					t.Fatal(err)
				}
			case "reverted":
				p := revertPayload{Landing: "landed", RunID: "writer", Result: "reverted", Revert: "revert", Tip: "tip"}
				if err := l.appendRevert(ctx, p, &refusalPayload{Step: RefusalReverted, RedSHA: "landed", Detail: "check failed", WorkerSession: &WorkerSession{HeadSHA: "branch-head"}}); err != nil {
					t.Fatal(err)
				}
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var raw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id='call'`, callAnswered).Scan(&raw); err != nil {
					return err
				}
				var answer landingAnswer
				if err := json.Unmarshal(raw, &answer); err != nil {
					return err
				}
				if outcome == "judge" {
					want := []landingFinding{{CriterionID: "c1", Scope: "content"}, {CriterionID: "c2", Scope: "content"}}
					if answer.Kind != "refused" || answer.Stage != "judge" || !reflect.DeepEqual(answer.Findings, want) ||
						!strings.Contains(answer.Text, "Criterion c1 (content): check failed") || !strings.Contains(answer.Text, "Criterion c2 (content): missing candidate test") ||
						!reflect.DeepEqual(answer.Evidence, []string{"commit:head", "node:work"}) {
						t.Fatalf("judge answer: %+v", answer)
					}
				} else {
					var landed string
					if err := r.QueryRow(`SELECT json_extract(payload,'$.commit') FROM events WHERE kind=? AND object_id='call'`, callLanded).Scan(&landed); err != nil {
						return err
					}
					if answer.Kind != "reverted" || landed != "landed" || !strings.Contains(answer.Text, "Branch head: branch-head") ||
						!strings.Contains(answer.Text, "Offer commit: offered") || !strings.Contains(answer.Text, "Landed commit: landed") ||
						!strings.Contains(answer.Text, "Revert commit (trunk tip): revert") || !strings.Contains(answer.Text, "check failed") {
						t.Fatalf("revert answer: %+v; landed=%s", answer, landed)
					}
				}
				return nil
			})
		})
	}
}

func TestLandingCallIdenticalRefusalWaitsForDesign(t *testing.T) {
	t.Parallel()
	f, l := designSeatFixture(t)
	for _, id := range []string{"first", "second"} {
		p := mustPlan(t, l)[0]
		runID := p.decision.RunRequest.RunID
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendLandingCallEvent(tx, callOffered, id, landingCall{landingOffer: landingOffer{CallID: id}, ItemID: p.decision.ItemID, RunID: runID}, l.cfg.Now())
		})
		finishRefused(t, f, l, p, RefusalGate, "same refusal", "unit", "same failing output")
	}
	if c := itemConflict(t, f); !strings.HasPrefix(c.Text, IdenticalRepeatPrefix) || c.WaitingOn != "design" {
		t.Fatalf("not routed to design: %+v", c)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		var id string
		err := r.QueryRow(`SELECT count(*),COALESCE(MAX(object_id),'') FROM events WHERE kind=?`, callAnswered).Scan(&count, &id)
		if err == nil && (count != 1 || id != "first") {
			t.Fatalf("recorded %d answers, last ID %q, want first only", count, id)
		}
		return err
	})
}

func TestLandingCallFooterLandingDoesNotTakeWriter(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(_ *store.Tx) error {
		// A footer-only landing must not wait on the writer already held here.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return l.recordLandingCallLanded(ctx, "footer-run", "landed")
	})
}

func TestLandingResultPersisted(t *testing.T) {
	t.Parallel()
	answer := landingAnswer{CallID: "c", Kind: "refused", Text: "ANSWER: refused"}
	header := `{"type":"session","id":"s"}` + "\n"
	result := `{"type":"message","id":"r","parentId":null,"message":{"role":"toolResult","toolName":"land","toolCallId":"c","isError":true,"content":[{"type":"text","text":"ANSWER: refused"}],"details":{"call_id":"c","kind":"refused","text":"ANSWER: refused"}}}` + "\n"
	for _, tc := range []struct {
		name, transcript string
		want             bool
	}{
		{"matching", header + result, true},
		{"later turn", header + result + `{"type":"message","id":"m","parentId":"r"}` + "\n", true},
		{"another branch", header + result + `{"type":"message","id":"m","parentId":null}` + "\n", false},
		{"different session", strings.Replace(header, `"s"`, `"other"`, 1) + result, false},
		{"different result", header + strings.Replace(result, `"c"`, `"other"`, 1), false},
		{"truncated", header + result[:len(result)/2], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := landingResultPersisted([]byte(tc.transcript), "s", answer); got != tc.want {
				t.Fatalf("persisted = %t; want %t", got, tc.want)
			}
		})
	}
}

// fakeClaude keeps a loop test from starting the real harness when it probes for the capability.
func fakeClaude(t *testing.T, dir, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestLandingCallLoopRecordsClaudeCallSuspendsOnlyWhenTheBinaryProbesSo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, script, want string }{
		{"binary knows deferred resume", "echo 'No deferred tool marker found in the resumed session' >&2; exit 1", run.EndingCallSuspends},
		{"binary predates it", "echo 'No conversation found to continue' >&2; exit 1", run.EndingFooter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			fakeClaude(t, bin, tc.script)
			f, l := passFixture(t)
			l.cfg.ChildEnv = []string{
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"CLAUDE_CODE_DISABLE_DEFERRED_TOOL_RESUME=",
			}
			adapter, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "claude", "run"))
			if err != nil {
				t.Fatal(err)
			}
			l.cfg.Policy.Backends = map[string]Backend{"claude": {Adapter: adapter}}
			if _, err := l.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var raw []byte
				if err := r.QueryRow(`SELECT payload FROM events WHERE kind=?`, endingCapabilitiesKind).Scan(&raw); err != nil {
					return err
				}
				got := map[string]string{}
				if err := json.Unmarshal(raw, &got); err != nil {
					return err
				}
				if !reflect.DeepEqual(got, map[string]string{adapter: tc.want}) {
					t.Fatalf("effective capabilities %v; want %s", got, tc.want)
				}
				return nil
			})
		})
	}
}

// A restart run whose worker session is missing opens a fresh session, so the old call
// cannot be answered as a call: the outcome goes in the brief and staging succeeds.
func TestLandingAnswerForMissingSessionGoesInBrief(t *testing.T) {
	t.Parallel()
	_, l, d, dir := returnedLandingFixture(t, "")
	if err := os.Remove(filepath.Join(dir, landingAnswerFile)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	spec := StageSpec{Returned: &ReturnedEnding{RunID: d.Returned.RunID}}
	if err := l.stageLandingAnswer(context.Background(), d, &spec); err != nil {
		t.Fatalf("stage landing answer with no session to reopen: %v", err)
	}
	if spec.Returned == nil || !strings.HasPrefix(spec.Returned.Detail, "ANSWER:") {
		t.Fatalf("brief does not carry the landing outcome: %+v", spec.Returned)
	}
	if _, err := os.Stat(filepath.Join(dir, landingAnswerFile)); !os.IsNotExist(err) {
		t.Fatalf("answer staged as a call answer for a session that is not reopened: %v", err)
	}
}

func TestClearStaleLandingOfferOnResumeAndRestage(t *testing.T) {
	t.Parallel()
	t.Run("runContinuation clears stale offer after base_sha change", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		req := *d.RunRequest
		laneDir := l.laneDirPath(d.LaneID)
		durableDir := run.DurableDir(laneDir, req.RunID)
		runDir := RunDir(f.root, req.RunID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}

		oldBase := l.laneBase(d.LaneID)
		oldHead := l.headOf(ctx, d.LaneID)
		writeForkFile(t, filepath.Join(durableDir, landingOfferFile), mustJSON(landingOffer{
			CallID: "stale-call",
			Commit: oldHead,
			Base:   oldBase,
		})+"\n")
		writeForkFile(t, filepath.Join(runDir, landingOfferFile), mustJSON(landingOffer{
			CallID: "stale-call",
			Commit: oldHead,
			Base:   oldBase,
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-state.json"), `{
  "open": [{"call_id":"stale-call","tool":"land","base":"`+oldBase+`","commit":"`+oldHead+`"}],
  "refused": [{"commit":"keep-refusal","answer":"keep"}]
}
`)

		// Advance base_sha on disk (simulating a rebase/restage before clear-fault resume).
		target := l.laneTarget(d.LaneID)
		writeForkFile(t, filepath.Join(target, "base.txt"), "new base\n")
		runGit(t, target, "add", "base.txt")
		runGit(t, target, "commit", "-qm", "new base commit")
		newBase := runGit(t, target, "rev-parse", "HEAD")
		writeForkFile(t, filepath.Join(target, "work.txt"), "rebased work\n")
		runGit(t, target, "add", "work.txt")
		runGit(t, target, "commit", "-qm", "rebased commit")
		newHead := runGit(t, target, "rev-parse", "HEAD")
		writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), newBase+"\n")

		// Wrap steps so we can verify stale files were cleared BEFORE the resumed run executes,
		// and then write a fresh offer with the updated base_sha.
		origSteps := l.cfg.Steps
		var sawStaleDuringRun bool
		l.cfg.Steps = stepFunc{
			Steps: origSteps,
			runFn: func(ctx context.Context, r run.Request) (run.Record, string, error) {
				if _, err := os.Stat(filepath.Join(durableDir, landingOfferFile)); !os.IsNotExist(err) {
					sawStaleDuringRun = true
				}
				if err := writeLandingArtifact(durableDir, landingOfferFile, landingOffer{
					CallID: "fresh-call",
					Commit: newHead,
					Base:   newBase,
				}); err != nil {
					return run.Record{}, "", err
				}
				return run.Record{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Backend: r.Backend, State: run.StateExited}, "", nil
			},
		}

		resumed, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), run.Record{RunID: req.RunID, State: run.StatePaused}, "tick", l.cfg.Now(), &LoopResult{}, nil, "clear-fault resume")
		if err != nil || stop != "" {
			t.Fatalf("runContinuation: stop=%q err=%v", stop, err)
		}
		if sawStaleDuringRun {
			t.Fatal("stale landing-offer.json was still present when resumed run started")
		}
		if _, err := os.Stat(filepath.Join(runDir, landingOfferFile)); !os.IsNotExist(err) {
			t.Fatalf("stale runDir landing-offer.json was not removed: %v", err)
		}
		stateRaw, err := os.ReadFile(filepath.Join(durableDir, "landing-state.json"))
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			Open    []map[string]any `json:"open"`
			Refused []map[string]any `json:"refused"`
		}
		if err := json.Unmarshal(stateRaw, &state); err != nil {
			t.Fatal(err)
		}
		if len(state.Open) != 0 {
			t.Fatalf("landing-state.json open = %+v, want empty", state.Open)
		}
		if len(state.Refused) != 1 || state.Refused[0]["commit"] != "keep-refusal" {
			t.Fatalf("landing-state.json refused = %+v, want preserved entry", state.Refused)
		}
		got, err := l.intakeLandingOffer(ctx, d, resumed, newBase)
		if err != nil || got != landingOfferSubmitted {
			t.Fatalf("intakeLandingOffer after resume = (%v, %v), want (%v, nil)", got, err, landingOfferSubmitted)
		}
	})

	t.Run("stageSpec clears stale offer on restage with new base_sha", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a")
		laneDir := l.laneDirPath("lane-1")
		runID := "run-restage-1"
		durableDir := run.DurableDir(laneDir, runID)
		runDir := RunDir(f.root, runID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
		writeForkFile(t, filepath.Join(durableDir, landingOfferFile), mustJSON(landingOffer{
			CallID: "stale-restage-call",
			Commit: "deadbeef",
			Base:   oldBase,
		})+"\n")
		writeForkFile(t, filepath.Join(runDir, landingOfferFile), mustJSON(landingOffer{
			CallID: "stale-restage-call",
			Commit: "deadbeef",
			Base:   oldBase,
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-state.json"), `{
  "open": [{"call_id":"stale-restage-call","tool":"land","base":"`+oldBase+`"}]
}
`)

		writeForkFile(t, filepath.Join(f.root, "trunk-advance.txt"), "advance\n")
		runGit(t, f.root, "add", "trunk-advance.txt")
		runGit(t, f.root, "commit", "-qm", "advance trunk")
		newBase := runGit(t, f.root, "rev-parse", TrunkRef)

		stager := &LaneStager{
			Root:     f.root,
			LaneRoot: f.laneRoot,
			Store:    f.storePath,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			Now:      l.cfg.Now,
		}
		if err := stager.Stage(ctx, StageSpec{
			ItemID:     "item-a",
			LaneID:     "lane-1",
			RunID:      runID,
			BaseSHA:    newBase,
			Backend:    "stub",
			WorkingDir: WorktreeDir,
		}); err != nil {
			t.Fatalf("Stage: %v", err)
		}
		for _, p := range []string{filepath.Join(durableDir, landingOfferFile), filepath.Join(runDir, landingOfferFile)} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected stale %s to be removed on restage, err=%v", p, err)
			}
		}
	})

	t.Run("matching base_sha is preserved", func(t *testing.T) {
		dir := t.TempDir()
		runDir := t.TempDir()
		offerBody := mustJSON(landingOffer{CallID: "keep-call", Commit: "abc123", Base: "samebase"}) + "\n"
		writeForkFile(t, filepath.Join(dir, landingOfferFile), offerBody)
		writeForkFile(t, filepath.Join(runDir, landingOfferFile), offerBody)
		if err := clearStaleLandingOffer(dir, runDir, "samebase"); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Join(dir, landingOfferFile), filepath.Join(runDir, landingOfferFile)} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("expected matching %s to be preserved: %v", p, err)
			}
		}
	})
}

type stepFunc struct {
	Steps
	runFn  func(context.Context, run.Request) (run.Record, string, error)
	gateFn func(context.Context, Candidate) (GateOutcome, error)
	landFn func(context.Context, Candidate) (LandOutcome, error)
}

func (s stepFunc) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if s.runFn != nil {
		return s.runFn(ctx, req)
	}
	return s.Steps.Run(ctx, req)
}

func (s stepFunc) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if s.gateFn != nil {
		return s.gateFn(ctx, c)
	}
	return s.Steps.Gate(ctx, c)
}

func (s stepFunc) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	if s.landFn != nil {
		return s.landFn(ctx, c)
	}
	return s.Steps.Land(ctx, c)
}

func TestLandingOfferMissingCommitAutoRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("intake returns landingOfferMissingCommit", func(t *testing.T) {
		f, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
		_ = f
		base := l.laneBase(d.LaneID)
		dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
		if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{
			CallID: "call-no-commit",
			Base:   base,
			Commit: "",
		}); err != nil {
			t.Fatal(err)
		}
		got, err := l.intakeLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, base)
		if err != nil || got != landingOfferMissingCommit {
			t.Fatalf("intakeLandingOffer(missing commit) = (%v, %v), want (%v, nil)", got, err, landingOfferMissingCommit)
		}
	})

	t.Run("intake refuses an offer missing its call id or base", func(t *testing.T) {
		_, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
		base := l.laneBase(d.LaneID)
		dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
		for name, offer := range map[string]landingOffer{
			"no call id": {Base: base, Commit: base},
			"no base":    {CallID: "call-no-base", Commit: base},
		} {
			if err := writeLandingArtifact(dir, landingOfferFile, offer); err != nil {
				t.Fatal(err)
			}
			got, err := l.intakeLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, base)
			if err != nil || got != landingOfferMissingCommit {
				t.Fatalf("intakeLandingOffer(%s) = (%v, %v), want (%v, nil)", name, got, err, landingOfferMissingCommit)
			}
		}
	})

	t.Run("intake refuses an offer naming the staged base as its commit", func(t *testing.T) {
		_, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
		base := l.laneBase(d.LaneID)
		dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
		if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{CallID: "call-at-base", Base: base, Commit: base}); err != nil {
			t.Fatal(err)
		}
		got, err := l.intakeLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, base)
		if err != nil || got != landingOfferMissingCommit {
			t.Fatalf("intakeLandingOffer(commit at base) = (%v, %v), want (%v, nil)", got, err, landingOfferMissingCommit)
		}
	})

	t.Run("intake submits an obstacle naming a moved base and preserves unfinished replay", func(t *testing.T) {
		_, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
		base := l.laneBase(d.LaneID)
		dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
		if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{
			CallID:   "call-obstacle-moved-base",
			Tool:     "obstacle",
			Base:     "0000000000000000000000000000000000000000",
			Obstacle: &landingOfferObstacle{Kind: "definition", Fields: map[string]string{"criteria": "plan", "evidence": "plan-wrong: q"}},
		}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			got, err := l.intakeLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, base)
			if err != nil || got != landingOfferSubmitted {
				t.Fatalf("intakeLandingOffer(obstacle on moved base, pass %d) = (%v, %v), want (%v, nil)", i+1, got, err, landingOfferSubmitted)
			}
		}
		var raw []byte
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=?`, callOffered, "call-obstacle-moved-base").Scan(&raw)
		}); err != nil {
			t.Fatal(err)
		}
		var call landingCall
		if err := json.Unmarshal(raw, &call); err != nil {
			t.Fatal(err)
		}
		if call.Tool != "obstacle" || call.BaseIssue == nil || call.BaseIssue.OfferedBase != "0000000000000000000000000000000000000000" || call.BaseIssue.StagedBase != base {
			t.Fatalf("recorded obstacle base issue = %+v", call.BaseIssue)
		}
	})

	for _, kind := range []string{"access", "definition"} {
		t.Run("valid commitless "+kind+" obstacle", func(t *testing.T) {
			_, l, _, d := continuationDispatchFixture(t, "set -- first\n"+standInLandingOffer, false)
			base := l.laneBase(d.LaneID)
			fields := map[string]string{"evidence": "observed"}
			if kind == "access" {
				fields["missing"] = "credential"
			} else {
				fields["criteria"] = "plan"
			}
			if err := writeLandingArtifact(run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID), landingOfferFile, landingOffer{
				CallID: "call-" + kind, Tool: "obstacle", Base: base,
				Obstacle: &landingOfferObstacle{Kind: kind, Fields: fields},
			}); err != nil {
				t.Fatal(err)
			}
			got, err := l.intakeLandingOffer(ctx, d, run.Record{RunID: d.RunRequest.RunID}, base)
			if err != nil || got != landingOfferSubmitted {
				t.Fatalf("intakeLandingOffer(%s obstacle) = (%v, %v), want (%v, nil)", kind, got, err, landingOfferSubmitted)
			}
		})
	}

	t.Run("zero-commit parked resume keeps the run linked", func(t *testing.T) {
		f, l, steps, d := continuationDispatchFixtureWithWorkflow(t, "kill -TERM $$", true, false)
		var result LoopResult
		settleContinuation(t, l, &result)

		resume := *d.RunRequest
		resume.Command = []string{continuationShell(t), "-c", `set -eu
printf '{"call_id":"resume-no-commit","commit":"%s","base":"%s"}\n' "$(git rev-parse HEAD)" "$(cat ../base_sha)" > "$YOLO_DURABLE_DIR/landing-offer.json"
exit 29
`}
		steps.at = steps.at.Add(time.Second)
		resumed, err := Resume(context.Background(), ResumeConfig{
			Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Steps: steps,
			Now: func() time.Time { return steps.at },
		}, ResumeSpec{RunID: resume.RunID, Request: &resume})
		if err != nil || !resumed.Run.Resumed {
			t.Fatalf("resume: %+v / %v", resumed, err)
		}

		settleContinuation(t, l, &result)
		if result.RefusedSteps[RefusalNoOp] != 1 || steps.gates != 0 || steps.lands != 0 {
			t.Fatalf("zero-commit parked resume settlement = %+v gates=%d lands=%d", result.RefusedSteps, steps.gates, steps.lands)
		}
		if next := decisionFor(t, l, d.ItemID).decision; next.Action == ActionHold && strings.HasPrefix(next.Reason, ReasonRunLinkMissing) {
			t.Fatalf("zero-commit parked resume lost its run link: %+v", next)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			var finishes int
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, run.FinishKind, d.RunRequest.RunID).Scan(&finishes); err != nil {
				return err
			}
			if finishes == 0 {
				t.Fatal("zero-commit parked resume has no terminal run link")
			}
			return nil
		})
	})

	t.Run("recovers automatically on retry without settle-failed hold", func(t *testing.T) {
		runCtx, cancel := context.WithTimeout(ctx, hangGuard)
		defer cancel()
		f := newRefusalLoopFixture(t, "item-a")
		var attempt int
		var steps *stepFunc
		steps = &stepFunc{
			Steps: &recordingSteps{},
			landFn: func(_ context.Context, c Candidate) (LandOutcome, error) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, c.ItemID)
					return err
				})
				return LandOutcome{Result: LandLanded, TrunkAfter: c.HeadSHA}, nil
			},
			runFn: func(ctx context.Context, req run.Request) (run.Record, string, error) {
				attempt++
				base := runGit(t, f.root, "rev-parse", TrunkRef)
				laneDir := filepath.Join(f.laneRoot, req.LaneID)
				dir := run.DurableDir(laneDir, req.RunID)
				if err := os.MkdirAll(dir, 0700); err != nil {
					return run.Record{}, "", err
				}
				if attempt == 1 {
					// Worker exits without creating a commit on its landing offer.
					if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{
						CallID: "call-1",
						Base:   base,
						Commit: "",
					}); err != nil {
						return run.Record{}, "", err
					}
					code := 0
					rec := run.Record{
						RunID:      req.RunID,
						ItemID:     req.ItemID,
						LaneID:     req.LaneID,
						Backend:    req.Backend,
						State:      run.StateExited,
						ExitCode:   &code,
						StartedAt:  "2026-12-03T12:00:00Z",
						FinishedAt: "2026-12-03T12:00:01Z",
						EndCause:   run.EndNormalExit,
					}
					fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
					return rec, "", nil
				}
				// Retry attempt creates a commit and offers it.
				target := filepath.Join(laneDir, WorktreeDir)
				writeForkFile(t, filepath.Join(target, "recovered.txt"), "recovered\n")
				runGit(t, target, "add", "recovered.txt")
				runGit(t, target, "commit", "-qm", "recover on retry")
				head := runGit(t, target, "rev-parse", "HEAD")
				if err := writeLandingArtifact(dir, landingOfferFile, landingOffer{
					CallID: "call-2",
					Base:   base,
					Commit: head,
				}); err != nil {
					return run.Record{}, "", err
				}
				code := 0
				rec := run.Record{
					RunID:      req.RunID,
					ItemID:     req.ItemID,
					LaneID:     req.LaneID,
					Backend:    req.Backend,
					State:      run.StateExited,
					ExitCode:   &code,
					StartedAt:  "2026-12-03T12:00:02Z",
					FinishedAt: "2026-12-03T12:00:03Z",
					EndCause:   run.EndNormalExit,
				}
				fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
				return rec, "RESULT: done\n", nil
			},
		}
		l := f.loop(t, steps, &LaneStager{
			Root:     f.root,
			LaneRoot: f.laneRoot,
			Store:    f.storePath,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			Now:      func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) },
		})
		var report bytes.Buffer
		l.cfg.Report = &report
		l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
		holdWALKeeper(t, f.storePath)

		res, err := l.Run(runCtx)
		if err != nil {
			t.Fatalf("Loop.Run: %v\nreport:\n%s", err, report.String())
		}
		if attempt != 2 {
			t.Fatalf("worker attempts = %d, want 2\nreport:\n%s", attempt, report.String())
		}
		if res.Landed != 1 {
			t.Fatalf("res.Landed = %d, want 1 (result=%+v)", res.Landed, res)
		}
		if res.RefusedSteps[RefusalNoOp] != 1 {
			t.Fatalf("res.RefusedSteps[%s] = %d, want 1 (%+v)", RefusalNoOp, res.RefusedSteps[RefusalNoOp], res.RefusedSteps)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, ok := faults["item-a"]; ok {
				t.Fatalf("unexpected item fault on item-a: %+v", fault)
			}
			var settleFailedCount int
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.reason')=?`, itemFaultKind, ReasonSettleFailed).Scan(&settleFailedCount); err != nil {
				return err
			}
			if settleFailedCount != 0 {
				t.Fatalf("settle-failed event count = %d, want 0", settleFailedCount)
			}
			return nil
		})
	})
}

func TestAnswerLandingRefusalSkipsAlreadyAnsweredCalls(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	})
	ctx := context.Background()
	now := l.cfg.Now().UTC()

	t.Run("answers later open land call after earlier answered surface_work call on same run", func(t *testing.T) {
		runID := "run-item-a-a1-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-sw", landingCall{
				landingOffer: landingOffer{CallID: "call-sw", Tool: "surface_work", Base: "base"},
				ItemID:       "item-a",
				RunID:        runID,
				Tool:         "surface_work",
			}, now); err != nil {
				return err
			}
			if err := appendLandingCallEvent(tx, callAnswered, "call-sw", landingAnswer{
				CallID: "call-sw",
				Kind:   "surfaced",
				Text:   "outside-work recorded",
			}, now); err != nil {
				return err
			}
			if err := appendLandingCallEvent(tx, callOffered, "call-land", landingCall{
				landingOffer: landingOffer{CallID: "call-land", Tool: "land", Commit: "head", Base: "base"},
				ItemID:       "item-a",
				RunID:        runID,
				Tool:         "land",
			}, now); err != nil {
				return err
			}
			_, err := l.answerLandingRefusal(tx, Candidate{ItemID: "item-a", RunID: runID, BaseSHA: "base", HeadSHA: "head"}, refusalPayload{Step: RefusalGate, Detail: "gate failed"}, refusalEvidence{}, now)
			return err
		})

		fixtureRead(t, f, func(r *store.Reader) error {
			var answered int
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_type='call' AND object_id='call-land'`, callAnswered).Scan(&answered); err != nil {
				return err
			}
			if answered != 1 {
				t.Fatalf("call-land call.answered count = %d, want 1", answered)
			}
			return nil
		})

		call, ans, err := l.returnedLandingAnswer(ctx, Decision{
			ItemID: "item-a",
			Returned: &ReturnedEnding{
				RunID: runID,
			},
		})
		if err != nil {
			t.Fatalf("returnedLandingAnswer: %v", err)
		}
		if call.CallID != "call-land" || ans.CallID != "call-land" {
			t.Fatalf("returnedLandingAnswer = (%q, %q), want call-land", call.CallID, ans.CallID)
		}
	})

	t.Run("no-op when run only has already-answered call", func(t *testing.T) {
		runID := "run-item-a-a2-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-sw-only", landingCall{
				landingOffer: landingOffer{CallID: "call-sw-only", Tool: "surface_work", Base: "base"},
				ItemID:       "item-a",
				RunID:        runID,
				Tool:         "surface_work",
			}, now); err != nil {
				return err
			}
			if err := appendLandingCallEvent(tx, callAnswered, "call-sw-only", landingAnswer{
				CallID: "call-sw-only",
				Kind:   "surfaced",
				Text:   "outside-work recorded",
			}, now); err != nil {
				return err
			}
			_, err := l.answerLandingRefusal(tx, Candidate{ItemID: "item-a", RunID: runID, BaseSHA: "base", HeadSHA: "base"}, refusalPayload{Step: RefusalGate, Detail: "gate failed"}, refusalEvidence{}, now)
			return err
		})
	})
}

func TestCallAlreadyAnsweredSettleFaultClears(t *testing.T) {
	t.Parallel()
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-a1-n1", LaneID: "lane-1"}, ReasonSettleFailed, `settle: call "call_MHxMWmUxQ1VpQ21PUjE3NDY4aFo" already has a call.answered event`); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-item-b-a1-n1", LaneID: "lane-2"}, ReasonSettleFailed, "settle: some other failure"); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseCallAlreadyAnsweredSettleFaults(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("already-answered settle fault still active: %+v", faults["item-a"])
		}
		if _, ok := faults["item-b"]; !ok {
			t.Fatal("unrelated settle-failed fault was cleared")
		}
		return err
	})
}

func TestResumedGateRefusalReofferWithFlakeClaims(t *testing.T) {
	t.Parallel()

	t.Run("re-offer with flake claims proceeds to gate evaluation without no-op refusal", func(t *testing.T) {
		f, l, _, base := returnedSessionFixture(t, RefusalGate)
		p := mustPlan(t, l)[0]
		if !p.decision.RunRequest.SessionTurn || p.decision.WorkerSessionReason != "resumed-worker" {
			t.Fatalf("expected resumed-worker dispatch, got %+v", p.decision)
		}
		// Resumed worker verifies the intact candidate commit without making a new commit.
		p.decision.RunRequest.Command = []string{continuationShell(t), "-c", `test "$TILLR_SESSION_MODE" = resume || exit 71
echo 'RESULT: done'
`}
		d := applyReturnedTurn(t, l, p, base)
		target := l.laneTarget(d.LaneID)
		intactHead := runGit(t, target, "rev-parse", "HEAD")

		var sawCandidate Candidate
		steps := &returnedLandingSteps{continuationSteps: &continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: l.cfg.Now()}, root: f.root}
		gateSteps := &stepFunc{
			Steps: steps,
			gateFn: func(_ context.Context, c Candidate) (GateOutcome, error) {
				sawCandidate = c
				return GateOutcome{Outcome: GatePassed}, nil
			},
			landFn: steps.Land,
		}
		l.cfg.Steps = gateSteps
		rec, log, err := steps.Run(context.Background(), *d.RunRequest)
		if err != nil {
			t.Fatal(err)
		}
		stagedBase := l.laneFile(d.LaneID, BaseSHAFile)
		if err := writeLandingArtifact(run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID), landingOfferFile, landingOffer{
			CallID: "land-flake-reoffer",
			Tool:   "land",
			Commit: intactHead,
			Base:   stagedBase,
			FlakeClaims: []FlakeClaimEntry{{
				Selector: "tools/tillr-drain/drain:TestFlakyThing",
				Evidence: "unrelated test flake verified on clean base",
				Output:   "--- FAIL: TestFlakyThing",
			}},
		}); err != nil {
			t.Fatal(err)
		}
		var result LoopResult
		outcome := l.settle(context.Background(), d, rec, log, base, "tick", l.cfg.Now(), &result, nil, nil, false)
		if outcome.err != nil || outcome.stop != "" {
			t.Fatalf("settle resumed re-offer: stop=%q err=%v", outcome.stop, outcome.err)
		}
		if result.RefusedSteps[RefusalNoOp] != 0 {
			t.Fatalf("unexpected RefusalNoOp: %+v", result.RefusedSteps)
		}
		if sawCandidate.HeadSHA != intactHead && sawCandidate.RebasedFromHead != intactHead {
			t.Fatalf("gate did not examine intact candidate %s: got %+v", intactHead, sawCandidate)
		}
		if len(sawCandidate.FlakeClaims) != 1 || sawCandidate.FlakeClaims[0].Selector != "tools/tillr-drain/drain:TestFlakyThing" {
			t.Fatalf("gate candidate missing flake claims: %+v", sawCandidate.FlakeClaims)
		}
		if steps.landedHead != sawCandidate.HeadSHA {
			t.Fatalf("landedHead = %q, want %q", steps.landedHead, sawCandidate.HeadSHA)
		}
	})

	t.Run("re-offer without flake claims on already gate-judged head is still no-op", func(t *testing.T) {
		f, l, _, base := returnedSessionFixture(t, RefusalGate)
		p := mustPlan(t, l)[0]
		if !p.decision.RunRequest.SessionTurn || p.decision.WorkerSessionReason != "resumed-worker" {
			t.Fatalf("expected resumed-worker dispatch, got %+v", p.decision)
		}
		p.decision.RunRequest.Command = []string{continuationShell(t), "-c", `test "$TILLR_SESSION_MODE" = resume || exit 71
echo 'RESULT: done'
`}
		d := applyReturnedTurn(t, l, p, base)
		target := l.laneTarget(d.LaneID)
		intactHead := runGit(t, target, "rev-parse", "HEAD")

		gateCalled := false
		steps := &returnedLandingSteps{continuationSteps: &continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: l.cfg.Now()}, root: f.root}
		gateSteps := &stepFunc{
			Steps: steps,
			gateFn: func(_ context.Context, _ Candidate) (GateOutcome, error) {
				gateCalled = true
				return GateOutcome{Outcome: GatePassed}, nil
			},
			landFn: steps.Land,
		}
		l.cfg.Steps = gateSteps
		rec, log, err := steps.Run(context.Background(), *d.RunRequest)
		if err != nil {
			t.Fatal(err)
		}
		stagedBase := l.laneFile(d.LaneID, BaseSHAFile)
		if err := writeLandingArtifact(run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID), landingOfferFile, landingOffer{
			CallID: "land-no-claims",
			Tool:   "land",
			Commit: intactHead,
			Base:   stagedBase,
		}); err != nil {
			t.Fatal(err)
		}
		var result LoopResult
		outcome := l.settle(context.Background(), d, rec, log, base, "tick", l.cfg.Now(), &result, nil, nil, false)
		if outcome.err != nil {
			t.Fatalf("settle: %v", outcome.err)
		}
		if result.RefusedSteps[RefusalNoOp] != 1 {
			t.Fatalf("RefusedSteps[RefusalNoOp] = %d, want 1 (%+v)", result.RefusedSteps[RefusalNoOp], result.RefusedSteps)
		}
		if gateCalled {
			t.Fatal("gate was unexpectedly called for unchanged head without flake claims")
		}
	})
}

// TILLR-78: run.resume after lease-expired must not deliver a stale already-answered
// land call ID (which fails with call-not-held). It selects the latest still-held call
// ID (filtering out already-delivered/already-answered calls) or clears the stale answer
// when no held call remains.
func TestResumeReconcilesStaleAnsweredLandingCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	writePiTranscript := func(t *testing.T, dir string, lines ...string) string {
		t.Helper()
		p := filepath.Join(dir, "session.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("returnedLandingAnswer skips delivered and closed calls", func(t *testing.T) {
		f, l, _ := workflowLoopFixture(t, "")
		now := l.cfg.Now().UTC()
		runID := "run-item-a-a1-n1"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-delivered", landingCall{
				landingOffer: landingOffer{CallID: "call-delivered", Tool: "land", Commit: "c1", Base: "b0"},
				ItemID:       "item-a",
				RunID:        runID,
				Tool:         "land",
			}, now); err != nil {
				return err
			}
			if err := appendLandingCallEvent(tx, callAnswered, "call-delivered", landingAnswer{
				CallID: "call-delivered",
				Kind:   "refused",
				Text:   "older refusal",
			}, now); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callDelivered, "call-delivered", landingCallDelivery{
				Form:  "tool-result",
				RunID: runID,
			}, now)
		})

		call, ans, err := l.returnedLandingAnswer(ctx, Decision{
			ItemID:   "item-a",
			Returned: &ReturnedEnding{RunID: runID},
		})
		if err != nil {
			t.Fatalf("returnedLandingAnswer: %v", err)
		}
		if call.CallID != "" || ans.CallID != "" {
			t.Fatalf("returnedLandingAnswer = (%q, %q), want empty for already-delivered call", call.CallID, ans.CallID)
		}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-held", landingCall{
				landingOffer: landingOffer{CallID: "call-held", Tool: "land", Commit: "c2", Base: "b0"},
				ItemID:       "item-a",
				RunID:        runID,
				Tool:         "land",
			}, now); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callAnswered, "call-held", landingAnswer{
				CallID: "call-held",
				Kind:   "refused",
				Text:   "latest refusal",
			}, now)
		})

		call, ans, err = l.returnedLandingAnswer(ctx, Decision{
			ItemID:   "item-a",
			Returned: &ReturnedEnding{RunID: runID},
		})
		if err != nil {
			t.Fatalf("returnedLandingAnswer: %v", err)
		}
		if call.CallID != "call-held" || ans.CallID != "call-held" {
			t.Fatalf("returnedLandingAnswer = (%q, %q), want call-held", call.CallID, ans.CallID)
		}
	})

	t.Run("runContinuation replaces stale answered land call with latest held call", func(t *testing.T) {
		f, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		now := l.cfg.Now().UTC()
		req := *d.RunRequest
		req.SessionTurn = true
		req.FreshSession = false
		sessionID, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil || sessionID == "" {
			t.Fatalf("ReadSessionID = %q (%v)", sessionID, err)
		}
		durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
		// Pi transcript where call-old was already answered (and assistant continued),
		// while call-new is the latest unanswered held toolCall.
		transcript := writePiTranscript(t, t.TempDir(),
			`{"type":"session","id":"`+sessionID+`"}`,
			`{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-old","name":"land"}]}}`,
			`{"type":"message","id":"m2","parentId":"m1","message":{"role":"toolResult","toolCallId":"call-old","toolName":"land"}}`,
			`{"type":"message","id":"m3","parentId":"m2","message":{"role":"assistant","content":[{"type":"toolCall","id":"call-new","name":"land"}]}}`,
		)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-old", landingCall{
				landingOffer: landingOffer{CallID: "call-old", Tool: "land", Commit: "c1", Base: "b0", Transcript: transcript},
				ItemID:       req.ItemID,
				RunID:        req.RunID,
				SessionID:    sessionID,
				Tool:         "land",
			}, now); err != nil {
				return err
			}
			if err := appendLandingCallEvent(tx, callAnswered, "call-old", landingAnswer{
				CallID: "call-old",
				Kind:   "refused",
				Text:   "old refusal",
			}, now); err != nil {
				return err
			}
			if err := appendLandingCallEvent(tx, callOffered, "call-new", landingCall{
				landingOffer: landingOffer{CallID: "call-new", Tool: "land", Commit: "c2", Base: "b0", Transcript: transcript},
				ItemID:       req.ItemID,
				RunID:        req.RunID,
				SessionID:    sessionID,
				Tool:         "land",
			}, now); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callAnswered, "call-new", landingAnswer{
				CallID: "call-new",
				Kind:   "refused",
				Text:   "new refusal",
			}, now)
		})
		writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "call-old",
			Kind:   "refused",
			Text:   "old refusal",
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-transcript"), transcript+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-delivery"), "call-not-held\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-call-id"), "call-old\n")

		origSteps := l.cfg.Steps
		var gotAnswer landingAnswer
		var sawDeliverySidecar bool
		l.cfg.Steps = stepFunc{
			Steps: origSteps,
			runFn: func(ctx context.Context, r run.Request) (run.Record, string, error) {
				raw, err := os.ReadFile(filepath.Join(durableDir, landingAnswerFile))
				if err != nil {
					t.Errorf("reading landing-answer.json during resume: %v", err)
				} else if err := json.Unmarshal(raw, &gotAnswer); err != nil {
					t.Errorf("unmarshaling landing-answer.json: %v", err)
				}
				if _, err := os.Stat(filepath.Join(durableDir, "landing-delivery")); err == nil {
					sawDeliverySidecar = true
				}
				return run.Record{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Backend: r.Backend, State: run.StateExited}, "", nil
			},
		}

		_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), run.Record{RunID: req.RunID, State: run.StatePaused}, "tick", now, &LoopResult{}, nil, "lease-expired resume")
		if err != nil || stop != "" {
			t.Fatalf("runContinuation: stop=%q err=%v", stop, err)
		}
		if gotAnswer.CallID != "call-new" {
			t.Fatalf("staged landing-answer.json call_id = %q, want call-new", gotAnswer.CallID)
		}
		if sawDeliverySidecar {
			t.Fatal("stale landing-delivery sidecar was not removed before resume")
		}
	})

	t.Run("runContinuation removes stale answered land call when no held call remains", func(t *testing.T) {
		_, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		now := l.cfg.Now().UTC()
		req := *d.RunRequest
		req.SessionTurn = true
		req.FreshSession = false
		sessionID, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil || sessionID == "" {
			t.Fatalf("ReadSessionID = %q (%v)", sessionID, err)
		}
		durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
		transcript := writePiTranscript(t, t.TempDir(),
			`{"type":"session","id":"`+sessionID+`"}`,
			`{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-old","name":"land"}]}}`,
			`{"type":"message","id":"m2","parentId":"m1","message":{"role":"toolResult","toolCallId":"call-old","toolName":"land"}}`,
			`{"type":"message","id":"m3","parentId":"m2","message":{"role":"assistant","content":[{"type":"text","text":"fixing now"}]}}`,
		)
		writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "call-old",
			Kind:   "refused",
			Text:   "old refusal",
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-transcript"), transcript+"\n")

		origSteps := l.cfg.Steps
		var answerExists bool
		l.cfg.Steps = stepFunc{
			Steps: origSteps,
			runFn: func(ctx context.Context, r run.Request) (run.Record, string, error) {
				if _, err := os.Stat(filepath.Join(durableDir, landingAnswerFile)); err == nil {
					answerExists = true
				}
				return run.Record{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Backend: r.Backend, State: run.StateExited}, "", nil
			},
		}

		_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), run.Record{RunID: req.RunID, State: run.StatePaused}, "tick", now, &LoopResult{}, nil, "lease-expired resume")
		if err != nil || stop != "" {
			t.Fatalf("runContinuation: stop=%q err=%v", stop, err)
		}
		if answerExists {
			t.Fatal("stale landing-answer.json was not removed when no held call remained")
		}
	})

	// fakeAdapterPreflight stands in for the Pi adapter's landing-answer preflight: it refuses
	// call-not-held when the staged call is not held on the transcript's active branch, and
	// otherwise records the staged call it was handed.
	fakeAdapterPreflight := func(t *testing.T, l *Loop, durableDir string, refusals *int, staged *[]string) {
		origSteps := l.cfg.Steps
		l.cfg.Steps = stepFunc{
			Steps: origSteps,
			runFn: func(ctx context.Context, r run.Request) (run.Record, string, error) {
				rec := run.Record{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Backend: r.Backend, State: run.StateExited}
				raw, err := os.ReadFile(filepath.Join(durableDir, landingAnswerFile))
				if os.IsNotExist(err) {
					return rec, "", nil
				}
				if err != nil {
					t.Fatalf("reading landing-answer.json: %v", err)
				}
				var answer landingAnswer
				if err := json.Unmarshal(raw, &answer); err != nil {
					t.Fatalf("unmarshaling landing-answer.json: %v", err)
				}
				transcript, err := os.ReadFile(filepath.Join(durableDir, "landing-transcript"))
				if err != nil {
					t.Fatalf("reading landing-transcript: %v", err)
				}
				if !pihelper.LandingCallHeld(strings.TrimSpace(string(transcript)), answer.CallID) {
					*refusals++
					rec.ExitCode = new(int)
					*rec.ExitCode = 1
					return rec, "call-not-held: landing call " + answer.CallID + " is not held in transcript\n", nil
				}
				*staged = append(*staged, answer.CallID)
				return rec, "", nil
			},
		}
	}
	deliveredCount := func(t *testing.T, ctx context.Context, l *Loop, callID string) int {
		t.Helper()
		db, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var delivered int
		if err := db.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_type='call' AND object_id=? AND kind=?`, callID, callDelivered).Scan(&delivered)
		}); err != nil {
			t.Fatal(err)
		}
		return delivered
	}

	t.Run("delivered answer is recorded and never replayed across restarts", func(t *testing.T) {
		f, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		now := l.cfg.Now().UTC()
		req := *d.RunRequest
		req.SessionTurn = true
		req.FreshSession = false
		sessionID, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil || sessionID == "" {
			t.Fatalf("ReadSessionID = %q (%v)", sessionID, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-old", landingCall{
				landingOffer: landingOffer{CallID: "call-old", Tool: "obstacle", Commit: "c1", Base: "b0"},
				ItemID:       d.ItemID,
				RunID:        req.RunID,
				Tool:         "obstacle",
			}, now); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callAnswered, "call-old", landingAnswer{
				CallID: "call-old",
				Kind:   "refused",
				Text:   "delivered refusal",
			}, now)
		})
		durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
		// The active branch ends with the assistant's follow-up after the saved tool result.
		transcript := writePiTranscript(t, t.TempDir(),
			`{"type":"session","id":"`+sessionID+`"}`,
			`{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-old","name":"obstacle"}]}}`,
			`{"type":"message","id":"m2","parentId":"m1","message":{"role":"toolResult","toolCallId":"call-old","toolName":"obstacle"}}`,
			`{"type":"message","id":"m3","parentId":"m2","message":{"role":"assistant","content":[{"type":"text","text":"fixing now"}]}}`,
		)
		writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "call-old",
			Kind:   "refused",
			Text:   "delivered refusal",
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-transcript"), transcript+"\n")

		var refusals int
		var staged []string
		fakeAdapterPreflight(t, l, durableDir, &refusals, &staged)
		paused := run.Record{RunID: req.RunID, State: run.StatePaused}
		for restart := 1; restart <= 2; restart++ {
			_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), paused, "tick", now, &LoopResult{}, nil, "lease-expired resume")
			if err != nil || stop != "" {
				t.Fatalf("restart %d runContinuation: stop=%q err=%v", restart, stop, err)
			}
		}
		if refusals != 0 {
			t.Fatalf("restart refused %d times with call-not-held for an already-delivered answer", refusals)
		}
		if len(staged) != 0 {
			t.Fatalf("delivered answer was staged as an open call: %v", staged)
		}
		if _, err := os.Stat(filepath.Join(durableDir, landingAnswerFile)); err == nil {
			t.Fatal("delivered landing-answer.json was not removed")
		}
		if got := deliveredCount(t, ctx, l, "call-old"); got != 1 {
			t.Fatalf("delivered events for call-old = %d, want 1", got)
		}
	})

	t.Run("delivered answer followed by compaction is recorded and never replayed", func(t *testing.T) {
		f, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		now := l.cfg.Now().UTC()
		req := *d.RunRequest
		req.SessionTurn = true
		req.FreshSession = false
		sessionID, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil || sessionID == "" {
			t.Fatalf("ReadSessionID = %q (%v)", sessionID, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-old", landingCall{
				landingOffer: landingOffer{CallID: "call-old", Tool: "obstacle", Commit: "c1", Base: "b0"},
				ItemID:       d.ItemID,
				RunID:        req.RunID,
				Tool:         "obstacle",
			}, now); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callAnswered, "call-old", landingAnswer{
				CallID: "call-old",
				Kind:   "refused",
				Text:   "compacted refusal",
			}, now)
		})
		durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
		// The delivered result sits before a compaction on the active branch; the restarted
		// session continues from the compaction's kept entries.
		transcript := writePiTranscript(t, t.TempDir(),
			`{"type":"session","id":"`+sessionID+`"}`,
			`{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-old","name":"obstacle"}]}}`,
			`{"type":"message","id":"m2","parentId":"m1","message":{"role":"toolResult","toolCallId":"call-old","toolName":"obstacle"}}`,
			`{"type":"message","id":"m3","parentId":"m2","message":{"role":"assistant","content":[{"type":"text","text":"fixing now"}]}}`,
			`{"type":"compaction","id":"c1","parentId":"m3","firstKeptEntryId":"m3","summary":"earlier work"}`,
			`{"type":"message","id":"m5","parentId":"c1","message":{"role":"user","content":[{"type":"text","text":"continue"}]}}`,
		)
		writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "call-old",
			Kind:   "refused",
			Text:   "compacted refusal",
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-transcript"), transcript+"\n")

		var refusals int
		var staged []string
		fakeAdapterPreflight(t, l, durableDir, &refusals, &staged)
		paused := run.Record{RunID: req.RunID, State: run.StatePaused}
		for restart := 1; restart <= 2; restart++ {
			_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), paused, "tick", now, &LoopResult{}, nil, "lease-expired resume")
			if err != nil || stop != "" {
				t.Fatalf("restart %d runContinuation: stop=%q err=%v", restart, stop, err)
			}
		}
		if refusals != 0 || len(staged) != 0 {
			t.Fatalf("compacted delivered answer replayed: refusals=%d staged=%v", refusals, staged)
		}
		if got := deliveredCount(t, ctx, l, "call-old"); got != 1 {
			t.Fatalf("delivered events for call-old = %d, want 1", got)
		}
	})

	t.Run("result on an abandoned branch is not recorded as delivery", func(t *testing.T) {
		f, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		now := l.cfg.Now().UTC()
		req := *d.RunRequest
		req.SessionTurn = true
		req.FreshSession = false
		sessionID, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil || sessionID == "" {
			t.Fatalf("ReadSessionID = %q (%v)", sessionID, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := appendLandingCallEvent(tx, callOffered, "call-old", landingCall{
				landingOffer: landingOffer{CallID: "call-old", Tool: "obstacle", Commit: "c1", Base: "b0"},
				ItemID:       d.ItemID,
				RunID:        req.RunID,
				Tool:         "obstacle",
			}, now); err != nil {
				return err
			}
			return appendLandingCallEvent(tx, callAnswered, "call-old", landingAnswer{
				CallID: "call-old",
				Kind:   "refused",
				Text:   "off-branch refusal",
			}, now)
		})
		durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
		// The result sits on m2, which the active leaf m4 does not descend from: the resumed
		// branch never received the answer, so the call is still held there.
		transcript := writePiTranscript(t, t.TempDir(),
			`{"type":"session","id":"`+sessionID+`"}`,
			`{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-old","name":"obstacle"}]}}`,
			`{"type":"message","id":"m2","parentId":"m1","message":{"role":"toolResult","toolCallId":"call-old","toolName":"obstacle"}}`,
			`{"type":"message","id":"m4","parentId":"m1","message":{"role":"user","content":[{"type":"text","text":"new branch"}]}}`,
		)
		writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "call-old",
			Kind:   "refused",
			Text:   "off-branch refusal",
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-transcript"), transcript+"\n")

		var refusals int
		var staged []string
		fakeAdapterPreflight(t, l, durableDir, &refusals, &staged)
		_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), run.Record{RunID: req.RunID, State: run.StatePaused}, "tick", now, &LoopResult{}, nil, "lease-expired resume")
		if err != nil || stop != "" {
			t.Fatalf("runContinuation: stop=%q err=%v", stop, err)
		}
		if got := deliveredCount(t, ctx, l, "call-old"); got != 0 {
			t.Fatalf("off-branch result recorded as delivery (%d events)", got)
		}
		if refusals != 0 || len(staged) != 1 || staged[0] != "call-old" {
			t.Fatalf("held call was not handed to the adapter: refusals=%d staged=%v", refusals, staged)
		}
	})

	t.Run("runContinuation keeps landing-answer.json when staged call is still held", func(t *testing.T) {
		_, l, _, d := continuationDispatchFixture(t, "echo continuation\n", false)
		now := l.cfg.Now().UTC()
		req := *d.RunRequest
		req.SessionTurn = true
		req.FreshSession = false
		sessionID, err := ReadSessionID(l.laneDirPath(d.LaneID))
		if err != nil || sessionID == "" {
			t.Fatalf("ReadSessionID = %q (%v)", sessionID, err)
		}
		durableDir := run.DurableDir(l.laneDirPath(d.LaneID), req.RunID)
		transcript := writePiTranscript(t, t.TempDir(),
			`{"type":"session","id":"`+sessionID+`"}`,
			`{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-held","name":"land"}]}}`,
		)
		writeForkFile(t, filepath.Join(durableDir, landingAnswerFile), mustJSON(landingAnswer{
			CallID: "call-held",
			Kind:   "refused",
			Text:   "still held",
		})+"\n")
		writeForkFile(t, filepath.Join(durableDir, "landing-transcript"), transcript+"\n")

		origSteps := l.cfg.Steps
		var gotAnswer landingAnswer
		l.cfg.Steps = stepFunc{
			Steps: origSteps,
			runFn: func(ctx context.Context, r run.Request) (run.Record, string, error) {
				raw, err := os.ReadFile(filepath.Join(durableDir, landingAnswerFile))
				if err != nil {
					t.Errorf("reading landing-answer.json: %v", err)
				} else if err := json.Unmarshal(raw, &gotAnswer); err != nil {
					t.Errorf("unmarshaling landing-answer.json: %v", err)
				}
				return run.Record{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Backend: r.Backend, State: run.StateExited}, "", nil
			},
		}

		_, _, stop, err := l.runContinuation(ctx, d.LaneID, req, l.lanePath(d.LaneID), run.Record{RunID: req.RunID, State: run.StatePaused}, "tick", now, &LoopResult{}, nil, "lease-expired resume")
		if err != nil || stop != "" {
			t.Fatalf("runContinuation: stop=%q err=%v", stop, err)
		}
		if gotAnswer.CallID != "call-held" {
			t.Fatalf("staged landing-answer.json call_id = %q, want call-held", gotAnswer.CallID)
		}
	})
}

func TestLandingDeliveryIdentitySettleFaultClears(t *testing.T) {
	t.Parallel()
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	sessionOnly := `settle: landing delivery identity changed for run-item-a-a2-r1-n2: call=(session "aaea", worktree "/lane/wt", item "item-a"), returned=(session "4e08", worktree "/lane/wt", item "item-a")`
	crossWorktree := `settle: landing delivery identity changed for run-item-b-a2-r1-n2: call=(session "aaea", worktree "/lane/wt", item "item-b"), returned=(session "4e08", worktree "/other/wt", item "item-b")`
	crossItem := `settle: landing delivery identity changed for run-item-c-a2-r1-n2: call=(session "aaea", worktree "/lane/wt", item "item-c"), returned=(session "4e08", worktree "/lane/wt", item "item-d")`
	stagedMismatch := `settle: staged landing answer session mismatch for run-item-e-a2-r1-n2: call call-1 expected session "aaea", run staged session "4e08"`
	for id, detail := range map[string]string{"item-a": sessionOnly, "item-b": crossWorktree, "item-c": crossItem, "item-e": stagedMismatch} {
		if err := l.holdItemFault(ctx, Candidate{ItemID: id, RunID: "run-" + id + "-a2-r1-n2", LaneID: "lane-1"}, ReasonSettleFailed, detail); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.releaseLandingDeliveryIdentitySettleFaults(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("session-only identity hold still active: %+v", faults["item-a"])
		}
		for _, id := range []string{"item-b", "item-c", "item-e"} {
			if _, ok := faults[id]; !ok {
				t.Fatalf("%s hold was cleared but must stay held", id)
			}
		}
		return nil
	})
}

func TestLandingOfferSessionPrefersRunDirSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lane := t.TempDir()
	const runID = "run-item-a-a1-n1"
	if err := os.MkdirAll(RunDir(root, runID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(root, runID), run.SessionIDFile), []byte("9f1c2d3e-4a5b-4c6d-8e7f-001122334455\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, run.SessionIDFile), []byte("1a2b3c4d-5e6f-4a7b-8c9d-aabbccddeeff\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := landingOfferSession(root, runID, lane)
	if err != nil || got != "9f1c2d3e-4a5b-4c6d-8e7f-001122334455" {
		t.Fatalf("snapshot session = %q, %v; want the RunDir session", got, err)
	}
	got, err = landingOfferSession(root, "run-without-snapshot", lane)
	if err != nil || got != "1a2b3c4d-5e6f-4a7b-8c9d-aabbccddeeff" {
		t.Fatalf("fallback session = %q, %v; want the lane session", got, err)
	}
}

func TestLandingDeliverySessionOnlyDetail(t *testing.T) {
	t.Parallel()
	if !landingDeliverySessionOnlyDetail(`settle: landing delivery identity changed for r: call=(session "a", worktree "/w", item "i"), returned=(session "b", worktree "/w", item "i")`) {
		t.Fatal("session-only mismatch not matched")
	}
	for _, detail := range []string{
		`settle: landing delivery identity changed for r: call=(session "a", worktree "/w", item "i"), returned=(session "a", worktree "/w", item "i")`,
		`settle: landing delivery identity changed for r: call=(session "a", worktree "/w", item "i"), returned=(session "b", worktree "/x", item "i")`,
		`settle: staged landing answer session mismatch for r: call c expected session "a", run staged session "b"`,
	} {
		if landingDeliverySessionOnlyDetail(detail) {
			t.Fatalf("matched non-session-only detail: %s", detail)
		}
	}
}

// The fixture's exact format check requires both tracked copies to be clean;
// the pack check requires them to agree. Source-only validation is weaker.
type pilotOfferedChecks struct{ *continuationSteps }

func (s pilotOfferedChecks) results(c Candidate, rev string) map[string]string {
	s.t.Helper()
	source := runGit(s.t, c.Worktree, "show", rev+":candidate.txt")
	mirror := runGit(s.t, c.Worktree, "show", rev+":mirror.txt")
	out := map[string]string{"format": "fail", "pack-sync": "fail"}
	if source == "clean" && mirror == "clean" {
		out["format"] = "pass"
	}
	if source == mirror {
		out["pack-sync"] = "pass"
	}
	return out
}

func (s pilotOfferedChecks) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gates++
	return s.gateResult(c, s.results(c, c.HeadSHA)), nil
}

func (s pilotOfferedChecks) gateResult(c Candidate, checks map[string]string) GateOutcome {
	s.t.Helper()
	out := GateOutcome{Outcome: GatePassed, CheckWatches: map[string][]string{"format": {"candidate.txt", "mirror.txt"}, "pack-sync": {"candidate.txt", "mirror.txt"}}}
	var result []map[string]string
	for _, id := range []string{"format", "pack-sync", "source-only"} {
		if word := checks[id]; word != "" {
			result = append(result, map[string]string{"check_id": id, "result": word})
			if word == "fail" {
				out.Outcome = GateFailed
				out.FailingChecks = append(out.FailingChecks, id)
			}
		}
	}
	tree := runGit(s.t, c.Worktree, "rev-parse", c.HeadSHA+"^{tree}")
	raw, err := json.Marshal(map[string]any{"payload": map[string]any{"base_sha": c.BaseSHA, "tree_sha": tree, "checks": result}})
	if err != nil {
		s.t.Fatal(err)
	}
	dir := RunDir(s.process.Root, c.RunID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		s.t.Fatal(err)
	}
	writeForkFile(s.t, filepath.Join(dir, GateVerdictRecord), string(raw))
	return out
}

func (s pilotOfferedChecks) Replay(_ context.Context, c Candidate, rev string, ids []string) (ReplayOutcome, error) {
	out := ReplayOutcome{Known: true, Rev: rev}
	checks := s.results(c, rev)
	for _, id := range ids {
		if checks[id] == "fail" {
			out.Red = append(out.Red, id)
		}
	}
	return out, nil
}

func TestPilotOfferedFormatRepair(t *testing.T) {
	t.Parallel()
	f, l, steps := continuationSetup(t, continuationRunBin(t))
	target := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(f.root, "candidate.txt"), "dirty source\n")
	writeForkFile(t, filepath.Join(f.root, "mirror.txt"), "dirty mirror\n")
	runGit(t, f.root, "add", "candidate.txt", "mirror.txt")
	runGit(t, f.root, "commit", "-qm", "dirty base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, target, "reset", "--hard", base)
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), name), base+"\n")
	}
	for _, name := range []string{FenceFile, ItemFenceFile} {
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), name), "candidate.txt\nmirror.txt\n")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt","mirror.txt"]' WHERE item_id='item-a'`)
		return err
	})
	plan, ok := continuationPlan(mustPlan(t, l))
	if !ok {
		t.Fatal("no first offer plan")
	}
	d := dispatchContinuation(t.Context(), t, f, l, steps, plan, "set -- first\n"+standInLandingOffer, false, true)
	gate := pilotOfferedChecks{steps}
	l.cfg.Steps = gate
	result := &LoopResult{}
	settleContinuation(t, l, result)
	if steps.gates != 1 || result.RefusedSteps[RefusalGate] != 1 {
		t.Fatalf("gates=%d result=%+v", steps.gates, result)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=?`, RefusalKind, d.RunRequest.RunID).Scan(&raw); err != nil {
			return err
		}
		var p refusalPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if p.BaseSHA != base || p.HeadSHA == base || p.Step != RefusalGate || len(p.Checks) != 2 {
			t.Fatalf("first refusal: %+v", p)
		}
		for _, check := range p.Checks {
			if check.BaseResult != "fail" || !reflect.DeepEqual(check.Paths, []string{"candidate.txt", "mirror.txt"}) {
				t.Fatalf("missing exact evidence: %+v", check)
			}
		}
		if p.WorkerSession == nil {
			t.Fatal("first refusal did not offer its bounded return")
		}
		return nil
	})
	writeForkFile(t, filepath.Join(target, "candidate.txt"), "clean\n")
	runGit(t, target, "add", "candidate.txt")
	runGit(t, target, "commit", "-qm", "repair source only")
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID + "-repair", Worktree: target, BaseSHA: base, HeadSHA: runGit(t, target, "rev-parse", "HEAD")}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, "repair-offer", landingCall{landingOffer: landingOffer{CallID: "repair-offer", Commit: c.HeadSHA, Base: base}, ItemID: c.ItemID, RunID: c.RunID}, l.cfg.Now())
	})
	partial, err := gate.Gate(t.Context(), c)
	if err != nil || len(partial.FailingChecks) != 2 {
		t.Fatalf("partial repair: %+v / %v", partial, err)
	}
	weaker := gate.gateResult(c, map[string]string{"source-only": "pass"})
	if blocked, err := l.settleOfferedCheckProof(t.Context(), c, &weaker); !blocked || err != nil || weaker.Outcome != GateFailed {
		t.Fatalf("weaker check: %+v %t %v", weaker, blocked, err)
	}
	partial = gate.gateResult(c, map[string]string{"format": "pass", "pack-sync": "fail"})
	if blocked, err := l.settleOfferedCheckProof(t.Context(), c, &partial); !blocked || err != nil {
		t.Fatalf("partial proof: %t %v", blocked, err)
	}
	l.bindGateFailure(&c, partial)
	if err := l.refuse(t.Context(), c, result, RefusalFence); err != nil {
		t.Fatal(err)
	}
	for _, loop := range []*Loop{l, f.loop(t, gate, &itemContentStager{})} {
		if err := loop.reconcileRecoveryEpisodes(t.Context(), l.cfg.Now()); err != nil {
			t.Fatal(err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			for slot, want := range map[string]string{"format": "offered-check-passed", "pack-sync": "check-repair-unproved"} {
				var outcome string
				var actions int
				if err := r.QueryRow(`SELECT outcome,action_count FROM recovery_episodes WHERE slot=?`, offeredCheckSlot+slot).Scan(&outcome, &actions); err != nil {
					return err
				}
				if outcome != want || actions != 1 {
					t.Fatalf("%s outcome=%q actions=%d", slot, outcome, actions)
				}
			}
			var step string
			var session *string
			if err := r.QueryRow(`SELECT json_extract(payload,'$.step'),json_extract(payload,'$.worker_session.run_id') FROM events WHERE kind=? AND object_id=?`, RefusalKind, c.RunID).Scan(&step, &session); err != nil {
				return err
			}
			if step != RefusalGate || session != nil {
				t.Fatalf("unproved repair: step=%s session=%v", step, session)
			}
			return nil
		})
	}
	writeForkFile(t, filepath.Join(target, "outside.txt"), "escape\n")
	runGit(t, target, "add", "outside.txt")
	runGit(t, target, "commit", "-qm", "outside fence")
	c.HeadSHA = runGit(t, target, "rev-parse", "HEAD")
	detail, paths, err := l.changeFenceEscapeAt(t.Context(), c, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), false)
	if err != nil || !strings.Contains(detail, ScopeEscape) || !reflect.DeepEqual(paths, []string{"outside.txt"}) {
		t.Fatalf("scope escape: %q %v %v", detail, paths, err)
	}
}
