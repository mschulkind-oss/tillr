package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/store"
)

type recordedBuildFields struct {
	restartVal, restartType   sql.NullString
	stopVal, stopType         sql.NullString
	initialVal, initialType   sql.NullString
	sessionVal, sessionType   sql.NullString
	ownerVal, ownerType       sql.NullString
	relaunchVal, relaunchType sql.NullString
	priorVal, priorType       sql.NullString
	operatorVal, operatorType sql.NullString
}

func readLatestDrainBuildFields(t *testing.T, storePath string) recordedBuildFields {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	var got recordedBuildFields
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT
			json_extract(payload, '$.restart_request'), json_type(payload, '$.restart_request'),
			json_extract(payload, '$.stop_request'), json_type(payload, '$.stop_request'),
			json_extract(payload, '$.initial'), json_type(payload, '$.initial'),
			json_extract(payload, '$.session_id'), json_type(payload, '$.session_id'),
			json_extract(payload, '$.loop_owner'), json_type(payload, '$.loop_owner'),
			json_extract(payload, '$.session_relaunch'), json_type(payload, '$.session_relaunch'),
			json_extract(payload, '$.prior_domain'), json_type(payload, '$.prior_domain'),
			json_extract(payload, '$.prior_operator_stop'), json_type(payload, '$.prior_operator_stop')
			FROM events WHERE kind=? AND json_extract(payload, '$.role')=? ORDER BY seq DESC LIMIT 1`,
			restart.BuildKind, restart.RoleDrain).Scan(
			&got.restartVal, &got.restartType,
			&got.stopVal, &got.stopType,
			&got.initialVal, &got.initialType,
			&got.sessionVal, &got.sessionType,
			&got.ownerVal, &got.ownerType,
			&got.relaunchVal, &got.relaunchType,
			&got.priorVal, &got.priorType,
			&got.operatorVal, &got.operatorType,
		)
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestDrainBuildStartedRecordsCarriedRestartRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
	adopt := func() recordedBuildFields {
		t.Helper()
		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		if h.l.stopInheritedReaper != nil {
			t.Cleanup(h.l.stopInheritedReaper)
		}
		return readLatestDrainBuildFields(t, h.f.storePath)
	}

	first := adopt()
	if first.restartType.Valid {
		t.Fatalf("initial build-started must omit restart_request, got %s %q", first.restartType.String, first.restartVal.String)
	}
	if first.stopType.Valid {
		t.Fatalf("initial build-started must omit stop_request, got %s %q", first.stopType.String, first.stopVal.String)
	}
	if first.initialType.String != "true" {
		t.Fatalf("initial build-started initial = %s %q, want true", first.initialType.String, first.initialVal.String)
	}

	req := h.request(t, 1)[0]
	h.l.cfg.GetEnv = mapEnv(map[string]string{restart.RequestEnv: req.ID})
	carried := adopt()
	if carried.restartType.String != "text" || carried.restartVal.String != req.ID {
		t.Fatalf("replacement build-started restart_request = %s %q, want %q", carried.restartType.String, carried.restartVal.String, req.ID)
	}
	if carried.stopType.Valid || carried.initialType.Valid {
		t.Fatalf("replacement build-started must omit stop_request and initial, got stop=%v initial=%v", carried.stopType, carried.initialType)
	}
}

func TestDrainBuildStartedStopProvenanceLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })

	publishView := func() {
		t.Helper()
		if err := restart.PublishBuild(ctx, h.f.storePath, restart.BuildFact{
			Role: restart.RoleView, Revision: "view-rev", Digest: "view-digest",
			Executable: "/bin/tillr-view", PID: 4242, At: stopClock,
		}); err != nil {
			t.Fatal(err)
		}
	}
	adopt := func() recordedBuildFields {
		t.Helper()
		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		if h.l.stopInheritedReaper != nil {
			t.Cleanup(h.l.stopInheritedReaper)
		}
		return readLatestDrainBuildFields(t, h.f.storePath)
	}
	countStopEvents := func() int {
		t.Helper()
		s := openFixture(t, h.f.storePath)
		defer s.Close()
		var n int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, StopRequestedKind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A view build on an otherwise empty store must not hide the drain's initial start.
	publishView()
	initial := adopt()
	if initial.initialType.String != "true" || initial.restartType.Valid || initial.stopType.Valid {
		t.Fatalf("initial drain start = %+v, want initial=true only", initial)
	}

	// Next start after an exit without drain.Stop (even before refreshSession writes drain_sessions) is unrequested.
	unrequested := adopt()
	if unrequested.initialType.Valid || unrequested.restartType.Valid || unrequested.stopType.Valid {
		t.Fatalf("unrequested start after fault before refreshSession = %+v, want all provenance omitted", unrequested)
	}

	// Stop when no live local loop is running (only a foreign live loop or nothing) appends no drain.stop-requested.
	if _, err := Stop(ctx, StopConfig{Store: h.f.storePath, Now: func() time.Time { return stopClock }}); err == nil {
		t.Fatal("Stop with no live session unexpectedly succeeded")
	}
	insertSession(t, h.f, "foreign-live", foreignOwner(t), stopClock.Add(time.Minute))
	if _, err := Stop(ctx, StopConfig{Store: h.f.storePath, Now: func() time.Time { return stopClock }}); err == nil {
		t.Fatal("Stop with only foreign session unexpectedly succeeded")
	}
	if n := countStopEvents(); n != 0 {
		t.Fatalf("Stop without live local session appended %d %s events, want 0", n, StopRequestedKind)
	}
	fixtureWrite(t, h.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE drain_sessions SET ended_at = ? WHERE session_id = 'foreign-live'`, stopClock.UnixMilli())
		return err
	})
	stillUnrequested := adopt()
	if stillUnrequested.initialType.Valid || stillUnrequested.restartType.Valid || stillUnrequested.stopType.Valid {
		t.Fatalf("start after no-op Stop = %+v, want all provenance omitted", stillUnrequested)
	}

	// Live local session stopped through drain.Stop appends drain.stop-requested and the next start consumes it once.
	owner, exited := localLoop(t)
	insertSession(t, h.f, "local-live", owner, stopClock.Add(time.Minute))
	if _, err := Stop(ctx, StopConfig{Store: h.f.storePath, EndRuns: true, Now: func() time.Time { return stopClock }}); err != nil {
		t.Fatalf("Stop live local session: %v", err)
	}
	<-exited
	if n := countStopEvents(); n != 1 {
		t.Fatalf("Stop live local session appended %d %s events, want 1", n, StopRequestedKind)
	}

	var objType, objID string
	var payloadRaw []byte
	s := openFixture(t, h.f.storePath)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT object_type, object_id, payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, StopRequestedKind).Scan(&objType, &objID, &payloadRaw)
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	var stopPayload struct {
		ID         string    `json:"id"`
		SessionIDs []string  `json:"session_ids"`
		EndRuns    bool      `json:"end_runs"`
		At         time.Time `json:"at"`
	}
	if err := json.Unmarshal(payloadRaw, &stopPayload); err != nil {
		t.Fatal(err)
	}
	if objType != "session" || objID != stopPayload.ID || !strings.HasPrefix(stopPayload.ID, "stop-drain-") {
		t.Fatalf("stop-requested identity = (%q, %q, %+v)", objType, objID, stopPayload)
	}
	if len(stopPayload.SessionIDs) != 1 || stopPayload.SessionIDs[0] != "local-live" || !stopPayload.EndRuns || !stopPayload.At.Equal(stopClock) {
		t.Fatalf("stop-requested payload = %+v", stopPayload)
	}

	// View build between stop and loop start must not consume or mask drain.stop-requested.
	publishView()
	afterStop := adopt()
	if afterStop.stopType.String != "text" || afterStop.stopVal.String != stopPayload.ID || afterStop.restartType.Valid || afterStop.initialType.Valid {
		t.Fatalf("start after drain.Stop = %+v, want stop_request=%q only", afterStop, stopPayload.ID)
	}

	// The stop was consumed: if that restarted loop exits without another drain.Stop, the next start has no stop_request.
	afterCrash := adopt()
	if afterCrash.stopType.Valid || afterCrash.restartType.Valid || afterCrash.initialType.Valid {
		t.Fatalf("start after subsequent unrequested exit = %+v, want all provenance omitted", afterCrash)
	}
}

func TestDrainBuildStartedPreEventSessionFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		stopFlag int
		wantStop string
	}{
		{"stopped pre-event session", 1, "drain_sessions"},
		{"unstopped pre-event session", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
			fixtureWrite(t, h.f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, stop_requested, ended_at) VALUES ('legacy', 10, 20, 30, ?, 40)`, tc.stopFlag)
				return err
			})
			if err := h.l.adoptRestart(ctx); err != nil {
				t.Fatal(err)
			}
			got := readLatestDrainBuildFields(t, h.f.storePath)
			if got.initialType.Valid || got.restartType.Valid {
				t.Fatalf("pre-event session fallback = %+v, want initial and restart_request omitted", got)
			}
			if tc.wantStop == "" {
				if got.stopType.Valid {
					t.Fatalf("unstopped pre-event session set stop_request = %+v", got)
				}
			} else if got.stopType.String != "text" || got.stopVal.String != tc.wantStop {
				t.Fatalf("stopped pre-event session stop_request = %+v, want %q", got, tc.wantStop)
			}
		})
	}
}

func TestDrainBuildStartedRecordsSessionIDAndLoopOwnerBeforeRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })

	if err := h.l.adoptRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if h.l.sessionID == "" {
		t.Fatal("adoptRestart did not mint Loop.sessionID")
	}
	got := readLatestDrainBuildFields(t, h.f.storePath)
	if got.sessionType.String != "text" || got.sessionVal.String != h.l.sessionID {
		t.Fatalf("build-started session_id = %s %q, want %q", got.sessionType.String, got.sessionVal.String, h.l.sessionID)
	}
	if got.ownerType.String != "object" {
		t.Fatalf("build-started loop_owner type = %q, want object", got.ownerType.String)
	}
	var recordedOwner presence.Owner
	if err := json.Unmarshal([]byte(got.ownerVal.String), &recordedOwner); err != nil {
		t.Fatal(err)
	}
	here, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	if recordedOwner != *here {
		t.Fatalf("build-started loop_owner = %+v, want %+v", recordedOwner, *here)
	}
	identity, err := processStoreIdentity(h.f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if state, err := openForWriting(loopPresencePath(identity, *here)); err != nil || state != streamWritten {
		t.Fatalf("presence file before refreshSession = (%v, %v), want (%v, nil)", state, err, streamWritten)
	}

	firstID := h.l.sessionID
	if err := h.l.refreshSession(ctx, h.l.cfg.Now().Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	if h.l.sessionID != firstID {
		t.Fatalf("refreshSession changed sessionID from %q to %q", firstID, h.l.sessionID)
	}
}

func TestDrainBuildStartedSessionRelaunchProvenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	publishPrior := func(t *testing.T, f refusalLoopFixture, sessionID string, owner *presence.Owner) {
		t.Helper()
		if err := restart.PublishBuild(ctx, f.storePath, restart.BuildFact{
			Role: restart.RoleDrain, Revision: "prior-rev", Digest: "prior-digest",
			Executable: "/bin/tillr-drain", PID: 12345, At: stopClock.Add(-time.Minute),
			SessionID: sessionID, LoopOwner: owner,
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("dead foreign domain with unwritten presence file", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
		prev := foreignOwner(t)
		identity, err := processStoreIdentity(h.f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		pf, err := openLoopPresence(identity, prev)
		if err != nil {
			t.Fatal(err)
		}
		if err := pf.Close(); err != nil {
			t.Fatal(err)
		}
		publishPrior(t, h.f, "prior-foreign-dead", &prev)

		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		got := readLatestDrainBuildFields(t, h.f.storePath)
		if got.relaunchType.String != "true" || got.priorVal.String != prev.Domain {
			t.Fatalf("dead foreign domain provenance = %+v, want session_relaunch=true prior_domain=%q", got, prev.Domain)
		}
	})

	t.Run("dead foreign domain with pending restart request", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
		prev := foreignOwner(t)
		identity, err := processStoreIdentity(h.f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		pf, err := openLoopPresence(identity, prev)
		if err != nil {
			t.Fatal(err)
		}
		if err := pf.Close(); err != nil {
			t.Fatal(err)
		}
		publishPrior(t, h.f, "prior-foreign-keep-start", &prev)
		req, err := restart.FileWithReason(ctx, h.f.storePath, restart.RoleDrain, "operator", "operator start (tillr-drain keep)", stopClock)
		if err != nil {
			t.Fatal(err)
		}

		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		got := readLatestDrainBuildFields(t, h.f.storePath)
		if got.restartType.String != "text" || got.restartVal.String != req.ID {
			t.Fatalf("restart_request = %+v, want %q", got, req.ID)
		}
		if got.relaunchType.String != "true" || got.priorVal.String != prev.Domain {
			t.Fatalf("dead foreign domain with pending restart request = %+v, want session_relaunch=true prior_domain=%q", got, prev.Domain)
		}
		if got.stopType.Valid || got.initialType.Valid {
			t.Fatalf("dead foreign domain with pending restart request must omit stop/initial, got %+v", got)
		}
	})

	t.Run("dead foreign domain across reboot", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
		prev := foreignOwner(t)
		prev.Domain = "other-boot:pid:[1]"
		publishPrior(t, h.f, "prior-reboot", &prev)

		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		got := readLatestDrainBuildFields(t, h.f.storePath)
		if got.relaunchType.String != "true" || got.priorVal.String != prev.Domain {
			t.Fatalf("reboot provenance = %+v, want session_relaunch=true prior_domain=%q", got, prev.Domain)
		}
	})

	t.Run("dead foreign domain with ended_at set", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
		prev := foreignOwner(t)
		publishPrior(t, h.f, "prior-ended", &prev)
		insertSession(t, h.f, "prior-ended", prev, stopClock.Add(time.Minute))
		fixtureWrite(t, h.f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE drain_sessions SET ended_at = ? WHERE session_id = 'prior-ended'`, stopClock.Add(-time.Second).UnixMilli())
			return err
		})

		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		got := readLatestDrainBuildFields(t, h.f.storePath)
		if got.relaunchType.String != "true" || got.priorVal.String != prev.Domain {
			t.Fatalf("ended foreign session provenance = %+v, want session_relaunch=true prior_domain=%q", got, prev.Domain)
		}
	})

	t.Run("pre-upgrade drain_sessions stale heartbeat fallback", func(t *testing.T) {
		for _, withBuildEvent := range []bool{true, false} {
			name := "pre-event store"
			if withBuildEvent {
				name = "pre-loop_owner build event"
			}
			t.Run(name, func(t *testing.T) {
				h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
				h.l.cfg.Now = func() time.Time { return stopClock }
				prev := foreignOwner(t)
				if withBuildEvent {
					publishPrior(t, h.f, "", nil)
				}
				staleNextPass := stopClock.Add(-SessionGrace - time.Millisecond)
				insertSession(t, h.f, "legacy-foreign", prev, staleNextPass)

				if err := h.l.adoptRestart(ctx); err != nil {
					t.Fatal(err)
				}
				got := readLatestDrainBuildFields(t, h.f.storePath)
				if got.relaunchType.String != "true" || got.priorVal.String != prev.Domain {
					t.Fatalf("stale fallback provenance = %+v, want session_relaunch=true prior_domain=%q", got, prev.Domain)
				}
			})
		}
	})

	t.Run("same domain unstopped restart stays unrequested", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
		here, err := currentLoopOwner()
		if err != nil {
			t.Fatal(err)
		}
		publishPrior(t, h.f, "prior-same-domain", here)

		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		got := readLatestDrainBuildFields(t, h.f.storePath)
		if got.relaunchType.Valid || got.priorType.Valid {
			t.Fatalf("same-domain unstopped restart = %+v, want session_relaunch and prior_domain omitted", got)
		}
	})

	t.Run("prior fault in dead foreign domain stays unrequested", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
		prev := foreignOwner(t)
		identity, err := processStoreIdentity(h.f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		pf, err := openLoopPresence(identity, prev)
		if err != nil {
			t.Fatal(err)
		}
		if err := pf.Close(); err != nil {
			t.Fatal(err)
		}
		publishPrior(t, h.f, "prior-faulted", &prev)
		storelog.RecordLoopEnded(h.f.storePath, true, "prior-faulted", "fault", "boom", 1, "", "", stopClock.Add(-time.Second), nil)

		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		got := readLatestDrainBuildFields(t, h.f.storePath)
		if got.relaunchType.Valid || got.priorType.Valid {
			t.Fatalf("prior faulted foreign domain = %+v, want session_relaunch and prior_domain omitted", got)
		}
	})

	t.Run("live foreign loop collision stays unrequested", func(t *testing.T) {
		t.Run("streamWritten", func(t *testing.T) {
			h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
			prev := foreignOwner(t)
			identity, err := processStoreIdentity(h.f.storePath)
			if err != nil {
				t.Fatal(err)
			}
			pf, err := openLoopPresence(identity, prev)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { pf.Close() })
			publishPrior(t, h.f, "prior-live-written", &prev)

			if err := h.l.adoptRestart(ctx); err != nil {
				t.Fatal(err)
			}
			got := readLatestDrainBuildFields(t, h.f.storePath)
			if got.relaunchType.Valid || got.priorType.Valid {
				t.Fatalf("live foreign loop (streamWritten) = %+v, want session_relaunch and prior_domain omitted", got)
			}
		})

		t.Run("streamAbsent with current heartbeat", func(t *testing.T) {
			h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })
			h.l.cfg.Now = func() time.Time { return stopClock }
			prev := foreignOwner(t)
			publishPrior(t, h.f, "prior-live-heartbeat", &prev)
			insertSession(t, h.f, "prior-live-heartbeat", prev, stopClock.Add(-SessionGrace))

			if err := h.l.adoptRestart(ctx); err != nil {
				t.Fatal(err)
			}
			got := readLatestDrainBuildFields(t, h.f.storePath)
			if got.relaunchType.Valid || got.priorType.Valid {
				t.Fatalf("live foreign loop (current heartbeat) = %+v, want session_relaunch and prior_domain omitted", got)
			}
		})
	})
}

func TestDrainBuildStartedPendingRestartRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newRestartHarness(t, []byte("drain build"), func(context.Context, string) error { return nil })

	adopt := func() recordedBuildFields {
		t.Helper()
		if err := h.l.adoptRestart(ctx); err != nil {
			t.Fatal(err)
		}
		if h.l.stopInheritedReaper != nil {
			t.Cleanup(h.l.stopInheritedReaper)
		}
		return readLatestDrainBuildFields(t, h.f.storePath)
	}

	// Initial start establishes a prior drain.build-started in the same domain.
	initial := adopt()
	if initial.initialType.String != "true" {
		t.Fatalf("initial = %+v, want initial=true", initial)
	}

	// A pending drain.restart-request filed after the last drain.build-started is recorded
	// on the next cold start's drain.build-started (even without TILLR_RESTART_REQUEST).
	req, err := restart.FileWithReason(ctx, h.f.storePath, restart.RoleDrain, "operator", "operator restart (tillr-drain keep --restart)", stopClock)
	if err != nil {
		t.Fatal(err)
	}
	if req.By != "operator" || req.Why != "operator restart (tillr-drain keep --restart)" {
		t.Fatalf("request metadata = (by=%q, why=%q), want operator and restart reason", req.By, req.Why)
	}

	afterRestart := adopt()
	if afterRestart.restartType.String != "text" || afterRestart.restartVal.String != req.ID {
		t.Fatalf("cold start after pending restart request = %+v, want restart_request=%q", afterRestart, req.ID)
	}
	if afterRestart.stopType.Valid || afterRestart.initialType.Valid || afterRestart.relaunchType.Valid {
		t.Fatalf("cold start after pending restart request must omit stop/initial/relaunch, got %+v", afterRestart)
	}

	// Even if that loop exits before answering the request, a subsequent start must not
	// reuse the older request (its seq is before the latest drain.build-started).
	unrequestedAfterCrash := adopt()
	if unrequestedAfterCrash.restartType.Valid || unrequestedAfterCrash.stopType.Valid || unrequestedAfterCrash.initialType.Valid || unrequestedAfterCrash.relaunchType.Valid {
		t.Fatalf("start after crash without a new request = %+v, want all provenance omitted", unrequestedAfterCrash)
	}

	// An already-answered restart request must not quiet a subsequent cold start.
	answeredReq, err := restart.FileWithReason(ctx, h.f.storePath, restart.RoleDrain, "operator", "already settled", stopClock.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.l.restarter().Record(ctx, restart.Answer{
		RequestID: answeredReq.ID,
		Answer:    restart.AnswerAlreadyCurrent,
		FromBuild: "b1",
		ToBuild:   "b1",
	}); err != nil {
		t.Fatal(err)
	}
	unrequestedAfterAnswered := adopt()
	if unrequestedAfterAnswered.restartType.Valid || unrequestedAfterAnswered.stopType.Valid || unrequestedAfterAnswered.initialType.Valid || unrequestedAfterAnswered.relaunchType.Valid {
		t.Fatalf("start after already-answered request = %+v, want all provenance omitted", unrequestedAfterAnswered)
	}
}

// startProvenanceLoop starts one drain loop through the production start path
// (adoptRestart publishes drain.build-started). Each start begins with no session
// identity, as a fresh process does, and then holds its session as initialized.
func startProvenanceLoop(t *testing.T, h *restartHarness) recordedBuildFields {
	t.Helper()
	h.l.mu.Lock()
	h.l.sessionID, h.l.sessionInitialized = "", false
	h.l.mu.Unlock()
	if err := h.l.adoptRestart(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.l.mu.Lock()
	h.l.sessionInitialized = true
	h.l.mu.Unlock()
	return readLatestDrainBuildFields(t, h.f.storePath)
}

// endProvenanceLoop ends the current loop through the production end path
// (Loop.recordLoopEnded), which decides what drain.loop-ended records.
func endProvenanceLoop(h *restartHarness, stop, detail string) {
	h.l.recordLoopEnded(LoopResult{Stop: stop, Detail: detail})
}

func countLoopEnded(t *testing.T, storePath, stop string) (n int, latestSession string) {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload, '$.stop')=?`,
			storelog.LoopEndedKind, stop).Scan(&n); err != nil {
			return err
		}
		err := r.QueryRow(`SELECT COALESCE(json_extract(payload, '$.session_id'), '') FROM events
			WHERE kind=? AND json_extract(payload, '$.stop')=? ORDER BY seq DESC LIMIT 1`,
			storelog.LoopEndedKind, stop).Scan(&latestSession)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n, latestSession
}

// TestDrainBuildStartedPriorOperatorStopProvenance covers D-TW-OS1 through the
// production stop and start paths: a started operator stop quiets the next start,
// a stop before any session records nothing, a fault or an abrupt end does not
// quiet it, and a stale clean stop is not inherited across a later abrupt end.
func TestDrainBuildStartedPriorOperatorStopProvenance(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, string) error { return nil }

	t.Run("started operator stop then fresh start is quiet", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), noop)
		first := startProvenanceLoop(t, h)
		endProvenanceLoop(h, StopOperatorStop, "asked to stop")
		n, session := countLoopEnded(t, h.f.storePath, StopOperatorStop)
		if n != 1 || session != first.sessionVal.String || session == "" {
			t.Fatalf("operator-stop events = %d session %q, want 1 with session %q", n, session, first.sessionVal.String)
		}
		got := startProvenanceLoop(t, h)
		if got.operatorType.String != "true" {
			t.Fatalf("prior_operator_stop = %s %q, want true", got.operatorType.String, got.operatorVal.String)
		}
		if got.relaunchType.Valid || got.restartType.Valid || got.stopType.Valid {
			t.Fatalf("clean stop must not set session_relaunch, restart_request or stop_request: %+v", got)
		}
	})

	t.Run("operator stop before a session starts records nothing", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), noop)
		startProvenanceLoop(t, h)
		h.l.mu.Lock()
		h.l.sessionID, h.l.sessionInitialized = "", false
		h.l.mu.Unlock()
		endProvenanceLoop(h, StopOperatorStop, "asked to stop before a session")
		if n, _ := countLoopEnded(t, h.f.storePath, StopOperatorStop); n != 0 {
			t.Fatalf("operator-stop events = %d, want 0 for a loop with no session", n)
		}
		if got := startProvenanceLoop(t, h); got.operatorType.Valid {
			t.Fatalf("prior_operator_stop = %s %q, want omitted", got.operatorType.String, got.operatorVal.String)
		}
	})

	t.Run("fault exit is recorded and does not quiet the next start", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), noop)
		startProvenanceLoop(t, h)
		h.l.recordLoopEnded(LoopResult{Stop: StopFault, Detail: "tillr-run exec failed", ExitCode: 5})
		if n, _ := countLoopEnded(t, h.f.storePath, StopFault); n != 1 {
			t.Fatalf("fault events = %d, want 1", n)
		}
		if got := startProvenanceLoop(t, h); got.operatorType.Valid {
			t.Fatalf("prior_operator_stop after fault = %s %q, want omitted", got.operatorType.String, got.operatorVal.String)
		}
	})

	t.Run("abrupt termination without a recorded end is not quiet", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), noop)
		startProvenanceLoop(t, h)
		if got := startProvenanceLoop(t, h); got.operatorType.Valid {
			t.Fatalf("prior_operator_stop after abrupt exit = %s %q, want omitted", got.operatorType.String, got.operatorVal.String)
		}
	})

	for _, cleanStop := range []string{StopQueueDrained, StopQueueStalled} {
		t.Run("clean "+cleanStop+" exit then fresh start sets prior_operator_stop", func(t *testing.T) {
			h := newRestartHarness(t, []byte("drain build"), noop)
			startProvenanceLoop(t, h)
			endProvenanceLoop(h, cleanStop, "clean exit: "+cleanStop)
			got := startProvenanceLoop(t, h)
			if got.operatorType.String != "true" {
				t.Fatalf("prior_operator_stop after %s = %s %q, want true", cleanStop, got.operatorType.String, got.operatorVal.String)
			}
		})
	}

	t.Run("stale clean stop is not inherited past a later abrupt end", func(t *testing.T) {
		h := newRestartHarness(t, []byte("drain build"), noop)
		startProvenanceLoop(t, h)
		endProvenanceLoop(h, StopOperatorStop, "asked to stop")
		if got := startProvenanceLoop(t, h); got.operatorType.String != "true" {
			t.Fatalf("second start prior_operator_stop = %s %q, want true", got.operatorType.String, got.operatorVal.String)
		}
		// The second loop now exits abruptly in the same process domain: no end is recorded.
		if got := startProvenanceLoop(t, h); got.operatorType.Valid {
			t.Fatalf("third start inherited prior_operator_stop = %s %q, want omitted", got.operatorType.String, got.operatorVal.String)
		}
	})
}
