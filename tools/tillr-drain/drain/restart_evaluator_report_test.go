package drain_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/readystephold"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyAfterRestartOverLiveEvaluator(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Run("first segment", func(t *testing.T) { whyAfterRestartOverLiveEvaluator(t, false) })
	t.Run("resumed segment", func(t *testing.T) { whyAfterRestartOverLiveEvaluator(t, true) })
}

func whyAfterRestartOverLiveEvaluator(t *testing.T, resume bool) {
	t.Setenv("TILLR_SQLITE_TRACE", "1")
	harness := `[ "${1:-}" != --features ] || exit 2
` + harnessCount + `
if [ "${TILLR_NODE_ID:-}" = evaluate ]; then
    echo "$$ $TILLR_RUN_ID" >> "$STUB_PIDS"
    sleep 600 & child=$!
    trap 'kill "$child" 2>/dev/null; wait "$child" 2>/dev/null; exit 143' TERM
    wait "$child"
else
    cat >/dev/null
` + committingAdapterBody + `    printf '%s\n' '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"RESULT: done"}]}]}'
fi
`
	s := startConfiguredRoll(t, 1, run.PauseWhereItStands, func(f loopFixture) {
		const workflow = `{"name":"evaluate","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"]}],"edges":[{"from_node":"work","to_node":"evaluate"}],"exit":{"requires_nodes":["work","evaluate"],"evaluator_slot":"evaluate"}}`
		dir := filepath.Join(f.root, "config/tillr/workflows")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "evaluate@v1.json"), workflow)
		git(t, f.root, "add", "config")
		git(t, f.root, "commit", "-m", "evaluator workflow")
		f.policy.Seats = map[string]string{"build": "pi", "review": "pi"}
		ctx := context.Background()
		st, err := store.Open(ctx, f.store, true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET workflow='evaluate@v1' WHERE item_id='item_041'`); err != nil {
				return err
			}
			id := "item_041"
			payload, err := json.Marshal(readystephold.EventPayload{
				ItemID: id, Node: "evaluate", Seat: "review", Reason: drain.ReasonNoLane, PassID: "before-launch",
			})
			if err != nil {
				return err
			}
			_, err = tx.Append(event.Event{
				Kind: storelog.ReadyStepHeldKind, ObjectType: "item", ObjectID: &id, Payload: payload, At: time.Now(),
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}, harness)
	t.Setenv("TILLR_SQLITE_TRACE", "")
	s.waitFor(t, "the first-segment evaluator", func() bool { return len(lines(t, s.pids)) == 1 })
	fields := strings.Fields(lines(t, s.pids)[0])
	pid, err := strconv.Atoi(fields[0])
	if err != nil || !alive(pid) {
		t.Fatalf("evaluator not alive: %v", fields)
	}
	id := fields[1]
	segments := 1
	if resume {
		// First replace the loop to detach its in-memory evaluator waiter.
		// Pause that inherited segment and explicitly continue it before
		// letting the replacement observe the paused finish.
		s.replaceBinary(t)
		if answer := s.restart(t); !strings.Contains(answer, "restarted") {
			t.Fatalf("first restart: %s", answer)
		}
		s.waitForSuccessorPass(t)
		ctx := context.Background()
		st, err := store.Open(ctx, s.f.store, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.cmd.Process.Signal(syscall.SIGCONT) })
		// Freeze the loop while holding both locks, in the reaper's lock order.
		// The SQLite writer alone would still let us stop the loop holding the
		// run-start lock, which the explicit resume needs to start its run face.
		freezeCtx, cancelFreeze := context.WithTimeout(ctx, hangGuard)
		defer cancelFreeze()
		if err := drain.WithRunStartLockForTest(freezeCtx, s.f.store, func() error {
			return st.WriteTx(freezeCtx, func(*store.Tx) error {
				if err := s.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
					return err
				}
				s.waitFor(t, "loop to stop before pausing the evaluator", func() bool {
					return strings.HasPrefix(procStatus(t, s.cmd.Process.Pid, "State"), "T")
				})
				return nil
			})
		}); err != nil {
			st.Close()
			t.Fatal(err)
		}
		err = run.RequestPause(ctx, st, id, 2*time.Second, time.Now())
		st.Close()
		if err != nil {
			t.Fatal(err)
		}
		s.waitFor(t, "the paused evaluator finish", func() bool {
			for _, e := range eventsOf(t, s.f.store) {
				if e.Kind == run.FinishKind && e.ObjectID != nil && *e.ObjectID == id {
					return strings.Contains(string(e.Payload), `"state":"paused"`)
				}
			}
			return false
		})
		resumeCmd := exec.Command(s.exe, "resume", "--root", s.f.root, "--store", s.f.store, "--lane-root", s.f.laneRoot, "--run", id, "--run-bin", sibling(t, "run"))
		resumeCmd.Env = s.cmd.Env
		var output bytes.Buffer
		resumeCmd.Stdout, resumeCmd.Stderr = &output, &output
		if err := resumeCmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		resumeDone := make(chan struct{})
		go func() {
			done <- resumeCmd.Wait()
			close(resumeDone)
		}()
		t.Cleanup(func() {
			_ = resumeCmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-resumeDone:
			case <-time.After(hangGuard):
				_ = resumeCmd.Process.Kill()
				<-resumeDone
			}
		})
		segments++
		s.waitFor(t, "the resumed evaluator", func() bool {
			select {
			case err := <-done:
				t.Fatalf("resume quit: %v: %s", err, output.String())
			default:
			}
			return len(lines(t, s.pids)) == segments
		})
		if err := s.cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		fields = strings.Fields(lines(t, s.pids)[1])
		pid, err = strconv.Atoi(fields[0])
		if err != nil || !alive(pid) || fields[1] != id {
			t.Fatalf("same evaluator did not resume: %v", fields)
		}
	}
	before := eventsOf(t, s.f.store)
	s.assertLiveEvaluatorWhy(t, id, resume, false)
	assertMovingWorkerView(t, s, id)
	for _, build := range []string{"\n# first report replacement\n", "\n# second report replacement\n"} {
		s.replaceBinaryWith(t, build)
		if answer := s.restart(t); !strings.Contains(answer, "restarted") {
			t.Fatalf("restart: %s", answer)
		}
		s.waitForSuccessorPass(t)
		s.assertLiveEvaluatorWhy(t, id, resume, true)
		assertWorkerView(t, s, id)
	}
	assertWhyAcrossProcessDomains(t, s, id, resume)
	if !alive(pid) || len(lines(t, s.pids)) != segments {
		t.Errorf("successor ended or duplicated the evaluator: %v", lines(t, s.pids))
	}
	for _, e := range eventsOf(t, s.f.store)[len(before):] {
		if e.Kind == run.AllocateKind || (e.ObjectID != nil && *e.ObjectID == id && (e.Kind == run.FinishKind || e.Kind == run.ResumeKind)) {
			t.Errorf("successor changed the live evaluator: %s %s", e.Kind, e.Payload)
		}
	}
}

func assertWhyAcrossProcessDomains(t *testing.T, s *rollScenario, id string, resumed bool) {
	t.Helper()
	// Keep the real replacement and evaluator alive. The snapshot has a
	// different store identity (no local run face), and labels the dispatch
	// owner as outside the reporter's process domain.
	foreign := *s
	foreign.f.store = filepath.Join(t.TempDir(), "foreign.sqlite3")
	snapshotForeignWorker(t, s.f.store, foreign.f.store, id)
	const unobservable = "worker process is not observable here"
	const ownerWait = "next dispatch waits on owner: await approval"
	foreign.assertLiveEvaluatorWhy(t, id, resumed, true, unobservable)
	assertWorkerView(t, &foreign, id, unobservable)
	blockNextEvaluatorDispatch(t, foreign.f.store)
	foreign.assertLiveEvaluatorWhy(t, id, resumed, true, unobservable, ownerWait)
	assertWorkerView(t, &foreign, id, unobservable, ownerWait)
	blockNextEvaluatorDispatch(t, s.f.store)
	s.assertLiveEvaluatorWhy(t, id, resumed, true, ownerWait)
	assertWorkerView(t, s, id, ownerWait, "the worker continues executing; the replacement loop does not take over that execution")
}

func blockNextEvaluatorDispatch(t *testing.T, storePath string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, "item_041", drain.StateBlocked, time.Now(), item.WaitingOn{Waiter: "owner", Reason: "await approval"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *rollScenario) assertLiveEvaluatorWhy(t *testing.T, id string, resumed, survived bool, details ...string) {
	t.Helper()
	policy := filepath.Join(scratch(t, "evaluator-why"), "policy.json")
	raw, err := json.Marshal(s.f.policy)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, policy, string(raw))
	args := []string{"--root", s.f.root, "--store", s.f.store, "--policy", policy, "--lanes", "1"}
	code, out := invoke(t, append([]string{"why", "--json"}, args...)...)
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); code != 0 || err != nil || len(answer.Rows) != 1 {
		t.Fatalf("why JSON: %d %v\n%s", code, err, out)
	}
	if answer.Summary.LanesWorkers != 1 || answer.Summary.LanesExamining != 0 {
		t.Errorf("why counts a live evaluator as an examination: %+v", answer.Summary)
	}
	code, out = invoke(t, append([]string{"why", "item_041", "--json"}, args...)...)
	var itemRow drain.WhyRow
	if err := json.Unmarshal(out, &itemRow); code != 0 || err != nil {
		t.Fatalf("why item_041 JSON: %d %v\n%s", code, err, out)
	}
	for _, row := range []drain.WhyRow{answer.Rows[0], itemRow} {
		if row.ItemID != "item_041" || row.Position != "running" || row.Reason != drain.ReasonRunLive || row.Decision.RunRequest == nil || row.Decision.RunRequest.RunID != id || row.Decision.LaneID != "item_041" || !strings.HasPrefix(row.Mover, "worker "+id+" on item_041") {
			t.Errorf("why does not identify the live evaluator: %+v", row)
		}
		if row.ReadyStepHold != nil || len(row.WaitingOn) != 0 || row.Decision.Reason == drain.ReasonNoLane {
			t.Errorf("why reports a current lane hold for the live evaluator: %+v", row)
		}
		if strings.Contains(row.Why, "(resumed)") != resumed {
			t.Errorf("resumed=%t: %s", resumed, row.Why)
		}
		if !slices.ContainsFunc(row.ReadyStepTransitions, func(tr readystephold.Transition) bool {
			return tr.Node == "evaluate" && tr.Reason == drain.ReasonNoLane && tr.PassID == "before-launch"
		}) {
			t.Errorf("why is missing the pre-launch evaluator pass-over: %+v", row.ReadyStepTransitions)
		}
	}
	code, text := invoke(t, append([]string{"why"}, args...)...)
	if code != 0 || !strings.Contains(string(text), "item_041") || !strings.Contains(string(text), "running") || !strings.Contains(string(text), id) {
		t.Errorf("why text does not show the live evaluator: %d\n%s", code, text)
	}
	foreign := slices.Contains(details, "worker process is not observable here")
	for _, report := range []string{string(text), answer.Rows[0].Why, itemRow.Why} {
		if strings.Contains(report, drain.ReasonNoLane) || strings.Contains(report, "waiting for a lane") || strings.Contains(report, "lane kept") {
			t.Errorf("why mixes historical pass-overs into the live evaluator status: %s", report)
		}
		if strings.Contains(report, "waits for its recorded finish") != survived ||
			strings.Contains(report, "timing does not establish takeover") != (survived && foreign) ||
			strings.Contains(report, "the worker continues executing; the replacement loop does not take over that execution") != (survived && !foreign) {
			t.Errorf("why misreports the evaluator segment (resumed=%t survived=%t foreign=%t): %s", resumed, survived, foreign, report)
		}
		for _, want := range details {
			if !strings.Contains(report, want) {
				t.Errorf("why misses %q: %s", want, report)
			}
		}
	}
}

func assertWorkerView(t *testing.T, s *rollScenario, id string, details ...string) {
	t.Helper()
	assertMovingWorkerView(t, s, id, append(details, "waits for its recorded finish")...)
}

func assertMovingWorkerView(t *testing.T, s *rollScenario, id string, details ...string) {
	t.Helper()
	raw, err := exec.Command(sibling(t, "view"), "waiting", "--store", s.f.store, "--root", s.f.root).CombinedOutput()
	out := string(raw)
	if err != nil || strings.Contains(out, "no-lane") {
		t.Errorf("view waiting: %v\n%s", err, out)
	}
	for _, want := range append(details, "moving (running)", "worker "+id+" on item_041") {
		if !strings.Contains(out, want) {
			t.Errorf("view waiting misses %q:\n%s", want, out)
		}
	}
}

func snapshotForeignWorker(t *testing.T, source, dest, runID string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+source+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, dest); err != nil {
		t.Fatal(err)
	}
	copyDB, err := sql.Open("sqlite", dest)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	if _, err := copyDB.Exec(`DROP TRIGGER events_no_update`); err != nil {
		t.Fatal(err)
	}
	res, err := copyDB.Exec(`UPDATE events SET payload=json_set(payload, '$.loop_owner.domain', 'different-process-domain')
		WHERE seq=(SELECT MAX(seq) FROM events WHERE kind='drain.started' AND object_type='run' AND object_id=?)`, runID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("foreign dispatch fixture: %d rows, %v", n, err)
	}
	// Why reads pending dispatches from this projection rather than the log.
	res, err = copyDB.Exec(`UPDATE active_item_pending_events AS p
		SET payload=(SELECT e.payload FROM events e WHERE e.seq=p.seq)
		WHERE seq=(SELECT MAX(seq) FROM events WHERE kind='drain.started' AND object_type='run' AND object_id=?)`, runID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("foreign dispatch projection: %d rows, %v", n, err)
	}
}
