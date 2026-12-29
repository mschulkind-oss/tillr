package drain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyPrintsBackendAlarmBeforeDefinitionAndRows(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecord("ready", "in-queue"))
	ref := policyDoc(t, map[string]any{
		"default_backend": "fixture",
		"backends":        map[string]any{"fixture": map[string]any{"adapter": "true", "model": "fixture", "timeout_seconds": 60, "quota": []string{"quota-fixture"}}},
	})
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1")
	if code != 0 || !strings.HasPrefix(string(out), "ALARM backend-window (fixture)") || !strings.Contains(string(out), "no quota reading recorded") {
		t.Fatalf("why: %d %s", code, out)
	}
	code, out = invoke(t, "why", "ready", "--store", path, "--policy", ref, "--json")
	if code != 0 || !strings.HasPrefix(string(out), "{\n  \"alarms\":") || !strings.Contains(string(out), `"item_id": "ready"`) {
		t.Fatalf("named why: %d %s", code, out)
	}
}

func TestWhyAlarmsWhenInstalledBuildIsNewerThanLiveLoop(t *testing.T) {
	s := startRoll(t, 0, "")
	t.Cleanup(func() {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	})
	ctx := context.Background()
	db, err := store.OpenRead(ctx, s.f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var started int64
	s.waitFor(t, "the idle loop's session", func() bool {
		return db.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT started_at FROM drain_sessions WHERE ended_at IS NULL`).Scan(&started)
		}) == nil
	})
	why := func() string {
		t.Helper()
		out, err := exec.Command(s.exe, "why", "--root", s.f.root, "--store", s.f.store, "--lanes", "0").CombinedOutput()
		if err != nil {
			t.Fatalf("why: %v\n%s", err, out)
		}
		return string(out)
	}
	setBuildTime := func(at time.Time) {
		t.Helper()
		if err := os.Chtimes(s.exe, at, at); err != nil {
			t.Fatal(err)
		}
	}
	const alarm = "ALARM stale-loop-build"
	loopStart := time.UnixMilli(started).UTC()
	built := loopStart.Add(171 * time.Millisecond)
	setBuildTime(built)
	if out := why(); strings.Contains(out, alarm) {
		t.Fatalf("why alarmed with the current loop image:\n%s", out)
	}
	identical := s.exe + ".identical"
	if err := copyFileStreamForkSafe(s.exe, identical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(identical, s.exe); err != nil {
		t.Fatal(err)
	}
	setBuildTime(built)
	if out := why(); strings.Contains(out, alarm) {
		t.Fatalf("why alarmed with a byte-identical replacement image:\n%s", out)
	}
	s.replaceBinary(t)
	setBuildTime(loopStart.Add(-time.Second))
	if out := why(); strings.Contains(out, alarm) {
		t.Fatalf("why alarmed with an older installed build:\n%s", out)
	}
	setBuildTime(built)
	out := why()
	wantCmd := "tillr drain restart --store " + s.f.store
	if strings.Count(out, alarm) != 1 || !strings.Contains(out, "loop started at "+loopStart.Format(time.RFC3339Nano)) ||
		!strings.Contains(out, "installed tillr-drain was built at "+built.Format(time.RFC3339Nano)) ||
		!strings.Contains(out, "no restart requested") || strings.Contains(out, "starved") ||
		!strings.Contains(out, wantCmd) {
		t.Fatalf("why did not report one alarm with both times and restart command:\n%s", out)
	}
	jsonOut, err := exec.Command(s.exe, "why", "--root", s.f.root, "--store", s.f.store, "--lanes", "0", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("why --json: %v\n%s", err, jsonOut)
	}
	var ans drain.WhyAnswer
	if err := json.Unmarshal(jsonOut, &ans); err != nil {
		t.Fatalf("decode why --json: %v", err)
	}
	if len(ans.Alarms) != 1 || ans.Alarms[0].Command != wantCmd ||
		!strings.Contains(ans.Alarms[0].Cause, "no restart requested") || strings.Contains(ans.Alarms[0].Cause, "starved") {
		t.Fatalf("json why for stale build without restart request: alarms=%+v", ans.Alarms)
	}
	if image, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", s.cmd.Process.Pid)); err != nil || image != s.exe+" (deleted)" {
		t.Fatalf("why changed the running loop: exe=%q err=%v", image, err)
	}
}

func TestWhyStaleLoopBuildDistinguishesNormalWaitFromStarvation(t *testing.T) {
	s := startRoll(t, 0, "")
	t.Cleanup(func() {
		_ = s.cmd.Process.Signal(syscall.SIGCONT)
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	})
	ctx := context.Background()
	var started int64
	var ownerRaw string
	s.waitFor(t, "the idle loop's session", func() bool {
		db, err := store.OpenRead(ctx, s.f.store)
		if err != nil {
			return false
		}
		defer db.Close()
		return db.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT started_at, loop_owner FROM drain_sessions WHERE ended_at IS NULL`).Scan(&started, &ownerRaw)
		}) == nil && ownerRaw != ""
	})
	s.replaceBinary(t)
	// Stop the loop while the test holds the writer lock, so the loop cannot
	// freeze in the middle of its own write and block the fixture updates.
	db, err := store.Open(ctx, s.f.store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(*store.Tx) error {
		if err := s.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			return err
		}
		s.waitFor(t, "the loop to stop", func() bool {
			var status syscall.WaitStatus
			pid, err := syscall.Wait4(s.cmd.Process.Pid, &status, syscall.WNOHANG|syscall.WUNTRACED, nil)
			if err == syscall.EINTR {
				return false
			}
			if err != nil {
				t.Fatalf("waiting for loop stop: %v", err)
			}
			if pid != 0 && !status.Stopped() {
				t.Fatalf("loop exited before stopping: %v\n%s", status, s.output(t))
			}
			return pid != 0
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loopStart := time.UnixMilli(started).UTC()
	setBuildTime := func(at time.Time) {
		t.Helper()
		if err := os.Chtimes(s.exe, at, at); err != nil {
			t.Fatal(err)
		}
	}
	why := func(extra ...string) string {
		t.Helper()
		args := append([]string{"why", "--root", s.f.root, "--store", s.f.store, "--lanes", "0"}, extra...)
		out, err := exec.Command(s.exe, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("why %v: %v\n%s", extra, err, out)
		}
		return string(out)
	}
	appendEvent := func(kind, objType, objID string, at time.Time, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(ctx, s.f.store, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		id := objID
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: objType, ObjectID: &id, At: at, Payload: raw})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	seedItem := func(itemID string) {
		t.Helper()
		db, err := store.Open(ctx, s.f.store, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat) VALUES(?, ?, 'in-queue', ?, '')`, itemID, itemID, started)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	const alarm = "ALARM stale-loop-build"
	var owner json.RawMessage = json.RawMessage(ownerRaw)
	livePID, liveTicks, err := heavyrun.HeavySupervisorIdentity()
	if err != nil {
		t.Fatal(err)
	}
	writeGateFace := func(runID, itemID, laneID string, startedAt time.Time) {
		t.Helper()
		dir := drain.RunDir(s.f.root, runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]any{
			"pid":           livePID,
			"start_ticks":   liveTicks,
			"run_id":        runID,
			"item_id":       itemID,
			"lane_id":       laneID,
			"started_at_ms": startedAt.UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, drain.GateFaceFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeGateFace := func(runID string) {
		t.Helper()
		_ = os.Remove(filepath.Join(drain.RunDir(s.f.root, runID), drain.GateFaceFile))
	}
	var prevReqID string
	setRestartRequest := func(reqID string, at time.Time) {
		t.Helper()
		db, err := store.Open(ctx, s.f.store, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			if prevReqID != "" {
				ansRaw, err := json.Marshal(restart.Answer{RequestID: prevReqID, Role: restart.RoleDrain, Answer: restart.AnswerSuperseded, At: at})
				if err != nil {
					return err
				}
				prevID := prevReqID
				if _, err := tx.Append(event.Event{Kind: restart.AnswerKind, ObjectType: "restart", ObjectID: &prevID, At: at, Payload: ansRaw}); err != nil {
					return err
				}
				prevReqID = ""
			}
			if reqID == "" {
				return nil
			}
			raw, err := json.Marshal(restart.Request{ID: reqID, Role: restart.RoleDrain, At: at})
			if err != nil {
				return err
			}
			id := reqID
			if _, err := tx.Append(event.Event{Kind: restart.RequestKind, ObjectType: "restart", ObjectID: &id, At: at, Payload: raw}); err != nil {
				return err
			}
			prevReqID = reqID
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 0. No restart request pending, even with a gate running after install -> alarm with restart command, not starved.
	seedItem("item-pre")
	gateAt := loopStart.Add(2 * time.Second)
	gatePayload := map[string]any{
		"decision": map[string]any{
			"item_id":     "item-pre",
			"lane_id":     "lane-1",
			"run_request": map[string]any{"run_id": "run-pre", "item_id": "item-pre", "lane_id": "lane-1"},
		},
		"base_sha": "base",
	}
	appendEvent("drain.started", "run", "run-pre", gateAt, gatePayload)
	appendEvent("drain.examination.owner", "run", "run-pre", gateAt, owner)
	writeGateFace("run-pre", "item-pre", "lane-1", gateAt)

	wantCmd := "tillr drain restart --store " + s.f.store
	setBuildTime(gateAt.Add(-time.Second))
	out := why()
	if strings.Count(out, alarm) != 1 || !strings.Contains(out, "no restart requested") ||
		strings.Contains(out, "starved") || !strings.Contains(out, wantCmd) {
		t.Fatalf("why without pending restart request:\n%s", out)
	}
	var ans drain.WhyAnswer
	if err := json.Unmarshal([]byte(why("--json")), &ans); err != nil {
		t.Fatalf("decode why --json: %v", err)
	}
	if len(ans.Alarms) != 1 || ans.Alarms[0].Command != wantCmd ||
		!strings.Contains(ans.Alarms[0].Cause, "no restart requested") || strings.Contains(ans.Alarms[0].Cause, "starved") {
		t.Fatalf("json why without pending restart request: alarms=%+v", ans.Alarms)
	}

	// 1. Candidate gate already running when the restart was requested -> status line, no alarm.
	setBuildTime(gateAt.Add(time.Second))
	setRestartRequest("req-1", gateAt.Add(time.Second))
	out = why()
	if strings.Contains(out, alarm) {
		t.Fatalf("why alarmed while waiting behind a pre-request gate:\n%s", out)
	}
	if !strings.Contains(out, "loop restart: waiting for gate item-pre on lane-1 (run-pre)") {
		t.Fatalf("why did not show waiting status line naming the gate:\n%s", out)
	}
	ans = drain.WhyAnswer{}
	if err := json.Unmarshal([]byte(why("--json")), &ans); err != nil {
		t.Fatalf("decode why --json: %v", err)
	}
	if len(ans.Alarms) != 0 || !strings.Contains(ans.LoopRestartLine, "gate item-pre on lane-1 (run-pre)") {
		t.Fatalf("json why for pre-request gate: alarms=%+v restart=%q", ans.Alarms, ans.LoopRestartLine)
	}

	// 2. Candidate gate started after the restart was requested -> stale-loop-build alarm naming it.
	setBuildTime(gateAt.Add(-time.Second))
	setRestartRequest("req-2", gateAt.Add(-time.Second))
	out = why()
	if strings.Count(out, alarm) != 1 || !strings.Contains(out, "restart starved by gate item-pre on lane-1 (run-pre)") {
		t.Fatalf("why did not alarm naming the starving gate:\n%s", out)
	}
	if strings.Contains(out, "loop restart: waiting for") {
		t.Fatalf("why printed waiting status line alongside starvation alarm:\n%s", out)
	}
	ans = drain.WhyAnswer{}
	if err := json.Unmarshal([]byte(why("--json")), &ans); err != nil {
		t.Fatalf("decode why --json: %v", err)
	}
	if len(ans.Alarms) != 1 || !strings.Contains(ans.Alarms[0].Cause, "restart starved by gate item-pre on lane-1 (run-pre)") || ans.Alarms[0].Command != "no automatic restart" {
		t.Fatalf("json why for post-request gate: alarms=%+v", ans.Alarms)
	}

	// 3. Mixed: pre-request gate + post-request gate -> alarm stands and names the post-request gate.
	seedItem("item-post")
	postGateAt := gateAt.Add(4 * time.Second)
	postGatePayload := map[string]any{
		"decision": map[string]any{
			"item_id":     "item-post",
			"lane_id":     "lane-2",
			"run_request": map[string]any{"run_id": "run-post", "item_id": "item-post", "lane_id": "lane-2"},
		},
		"base_sha": "base",
	}
	appendEvent("drain.started", "run", "run-post", postGateAt, postGatePayload)
	appendEvent("drain.examination-claimed", "run", "run-post", postGateAt, owner)
	writeGateFace("run-post", "item-post", "lane-2", postGateAt)

	setBuildTime(gateAt.Add(2 * time.Second))
	setRestartRequest("req-3", gateAt.Add(2*time.Second))
	out = why()
	if strings.Count(out, alarm) != 1 || !strings.Contains(out, "gate item-post on lane-2 (run-post)") {
		t.Fatalf("why did not alarm naming the post-request gate when both pre- and post-request gates run:\n%s", out)
	}

	// Finish both candidate gates so only the trunk proof cases remain.
	removeGateFace("run-pre")
	removeGateFace("run-post")
	appendEvent("drain.examined", "run", "run-pre", postGateAt.Add(time.Second), map[string]any{})
	appendEvent("drain.examined", "run", "run-post", postGateAt.Add(time.Second), map[string]any{})

	// 4. Trunk proof already running when the restart was requested -> status line, no alarm.
	proofAt := postGateAt.Add(2 * time.Second)
	appendEvent(drain.HeavyProgressKind, "trunk", "main", proofAt, drain.HeavyProgressFact{
		TipSHA: "abcdef1234567890",
		Phase:  "started",
	})
	setBuildTime(proofAt.Add(time.Second))
	setRestartRequest("req-4", proofAt.Add(time.Second))
	out = why()
	if strings.Contains(out, alarm) {
		t.Fatalf("why alarmed while waiting behind a pre-request trunk proof:\n%s", out)
	}
	if !strings.Contains(out, "loop restart: waiting for trunk proof at abcdef123456") {
		t.Fatalf("why did not show waiting status line naming the trunk proof:\n%s", out)
	}

	// 4b. Pre-install trunk proof running + finished candidates whose gates have not started
	// (examination claimed/owned after install, no live gate face) -> waiting status line, no alarm.
	seedItem("item-unstarted-a")
	seedItem("item-unstarted-b")
	unstartedAt := proofAt.Add(2 * time.Second)
	appendEvent("drain.started", "run", "run-unstarted-a", unstartedAt, map[string]any{
		"decision": map[string]any{
			"item_id":     "item-unstarted-a",
			"lane_id":     "lane-2",
			"run_request": map[string]any{"run_id": "run-unstarted-a", "item_id": "item-unstarted-a", "lane_id": "lane-2"},
		},
		"base_sha": "base",
	})
	appendEvent("drain.examination.owner", "run", "run-unstarted-a", unstartedAt, owner)
	appendEvent("drain.started", "run", "run-unstarted-b", unstartedAt, map[string]any{
		"decision": map[string]any{
			"item_id":     "item-unstarted-b",
			"lane_id":     "express-1",
			"run_request": map[string]any{"run_id": "run-unstarted-b", "item_id": "item-unstarted-b", "lane_id": "express-1"},
		},
		"base_sha": "base",
	})
	appendEvent("drain.examination-claimed", "run", "run-unstarted-b", unstartedAt, owner)

	out = why()
	if strings.Contains(out, alarm) {
		t.Fatalf("why alarmed for candidates whose gates have not started while waiting behind a pre-install proof:\n%s", out)
	}
	if !strings.Contains(out, "loop restart: waiting for trunk proof at abcdef123456") {
		t.Fatalf("why did not show waiting status line for pre-install proof with unstarted candidates:\n%s", out)
	}
	ans = drain.WhyAnswer{}
	if err := json.Unmarshal([]byte(why("--json")), &ans); err != nil {
		t.Fatalf("decode why --json: %v", err)
	}
	if len(ans.Alarms) != 0 || !strings.Contains(ans.LoopRestartLine, "trunk proof at abcdef123456") {
		t.Fatalf("json why for pre-install proof + unstarted candidates: alarms=%+v restart=%q", ans.Alarms, ans.LoopRestartLine)
	}

	// 4c. Once one of those candidates actually starts a gate after the install and it is still running,
	// stale-loop-build alarms and names that gate (and not the other unstarted candidate).
	writeGateFace("run-unstarted-a", "item-unstarted-a", "lane-2", unstartedAt)
	out = why()
	if strings.Count(out, alarm) != 1 || !strings.Contains(out, "gate item-unstarted-a on lane-2 (run-unstarted-a)") {
		t.Fatalf("why did not alarm naming the post-install running gate:\n%s", out)
	}
	ans = drain.WhyAnswer{}
	if err := json.Unmarshal([]byte(why("--json")), &ans); err != nil {
		t.Fatalf("decode why --json: %v", err)
	}
	if len(ans.Alarms) != 1 || !strings.Contains(ans.Alarms[0].Cause, "gate item-unstarted-a on lane-2 (run-unstarted-a)") || strings.Contains(ans.Alarms[0].Cause, "item-unstarted-b") {
		t.Fatalf("json why alarm cause for post-install running gate: alarms=%+v", ans.Alarms)
	}

	// Once that gate writes gate.done.json, it is no longer running and no longer named as starving.
	doneRaw, err := json.Marshal(map[string]any{"run_id": "run-unstarted-a", "exit_code": 0})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(drain.RunDir(s.f.root, "run-unstarted-a"), drain.GateDoneFile), doneRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	out = why()
	if strings.Contains(out, alarm) {
		t.Fatalf("why alarmed after gate wrote gate.done.json:\n%s", out)
	}
	if !strings.Contains(out, "loop restart: waiting for trunk proof at abcdef123456") {
		t.Fatalf("why did not return to waiting status line after gate wrote gate.done.json:\n%s", out)
	}
	removeGateFace("run-unstarted-a")
	_ = os.Remove(filepath.Join(drain.RunDir(s.f.root, "run-unstarted-a"), drain.GateDoneFile))
	appendEvent("drain.examined", "run", "run-unstarted-a", unstartedAt.Add(time.Second), map[string]any{})
	appendEvent("drain.examined", "run", "run-unstarted-b", unstartedAt.Add(time.Second), map[string]any{})

	// 5. Trunk proof started after the restart was requested -> stale-loop-build alarm naming it.
	setBuildTime(proofAt.Add(-time.Second))
	setRestartRequest("req-5", proofAt.Add(-time.Second))
	out = why()
	if strings.Count(out, alarm) != 1 || !strings.Contains(out, "trunk proof at abcdef123456") {
		t.Fatalf("why did not alarm naming the starving trunk proof:\n%s", out)
	}
	if strings.Contains(out, "loop restart: waiting for") {
		t.Fatalf("why printed waiting status line alongside trunk proof starvation alarm:\n%s", out)
	}

	// 6. Once the trunk proof ends, it is no longer named as a waiting blocker.
	appendEvent(drain.HeavyProgressKind, "trunk", "main", proofAt.Add(2*time.Second), drain.HeavyProgressFact{
		TipSHA:  "abcdef1234567890",
		Phase:   "ended",
		Outcome: "green",
	})
	setBuildTime(proofAt.Add(time.Second))
	setRestartRequest("req-6", proofAt.Add(time.Second))
	out = why()
	if strings.Contains(out, "loop restart: waiting for") || strings.Contains(out, "trunk proof at abcdef123456") {
		t.Fatalf("ended trunk proof still appeared in why output:\n%s", out)
	}
}

func TestWhyRaisesAndClearsUnsettledWatchAlertsAlarm(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecord("ready", "in-queue"))
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 16, 0, 0, 0, time.UTC)

	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS alert_episodes (
			alert_id TEXT PRIMARY KEY,
			rule_id TEXT NOT NULL,
			subject_key TEXT NOT NULL,
			episode_num INTEGER NOT NULL,
			state TEXT NOT NULL,
			severity TEXT NOT NULL,
			condition_fingerprint TEXT NOT NULL,
			opened_seq INTEGER NOT NULL,
			opened_at INTEGER NOT NULL,
			last_observed_seq INTEGER NOT NULL,
			last_observed_at INTEGER NOT NULL,
			bundle_json TEXT NOT NULL,
			settlement_state TEXT NOT NULL DEFAULT 'uninvestigated',
			active_triage_run_id TEXT,
			escalated_to TEXT
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json,
			settlement_state, active_triage_run_id, escalated_to
		) VALUES
			('alrt-unsettled', 'fast-gate-run-slow', 'go-build', 1, 'open', 'warning', 'fp1', 1, ?, 1, ?, '{}', 'uninvestigated', NULL, NULL),
			('alrt-triage', 'fast-gate-run-slow', 'go-vet', 1, 'open', 'warning', 'fp2', 2, ?, 2, ?, '{}', 'uninvestigated', 'triage-1', NULL),
			('alrt-owner', 'fast-gate-run-slow', 'go-lint', 1, 'open', 'warning', 'fp3', 3, ?, 3, ?, '{}', 'investigated', NULL, 'owner')`,
			now.Add(-18*time.Minute).UnixMilli(), now.Add(-18*time.Minute).UnixMilli(),
			now.Add(-30*time.Minute).UnixMilli(), now.Add(-30*time.Minute).UnixMilli(),
			now.Add(-40*time.Minute).UnixMilli(), now.Add(-40*time.Minute).UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	nowFlag := now.Format(time.RFC3339)
	code, out := invoke(t, "why", "--store", path, "--lanes", "lane-1", "--now", nowFlag)
	if code != 0 {
		t.Fatalf("why: %d %s", code, out)
	}
	text := string(out)
	if !strings.Contains(text, "ALARM unsettled-watch-alerts (watch)") ||
		!strings.Contains(text, "1 unsettled watch alert(s), oldest 18m [alrt-unsettled]") {
		t.Fatalf("why did not surface unsettled-watch-alerts alarm:\n%s", text)
	}
	if strings.Contains(text, "alrt-triage") || strings.Contains(text, "alrt-owner") {
		t.Fatalf("why included excluded alerts:\n%s", text)
	}

	code, jsonOut := invoke(t, "why", "--store", path, "--lanes", "lane-1", "--now", nowFlag, "--json")
	if code != 0 || !strings.Contains(string(jsonOut), `"kind": "unsettled-watch-alerts"`) {
		t.Fatalf("why --json: %d %s", code, jsonOut)
	}

	// Settle the alert -> alarm clears.
	s, err = store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state='settled' WHERE alert_id='alrt-unsettled'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out = invoke(t, "why", "--store", path, "--lanes", "lane-1", "--now", nowFlag)
	if code != 0 || strings.Contains(string(out), "unsettled-watch-alerts") {
		t.Fatalf("why still alarmed after settlement: %d\n%s", code, out)
	}
}
