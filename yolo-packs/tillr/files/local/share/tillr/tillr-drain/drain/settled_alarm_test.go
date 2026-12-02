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

func TestPiSettledIdleAlarmLifecycleInSettle(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Policy.DefaultBackend = "pi-build"
	l.cfg.Policy.Backends["pi-build"] = l.cfg.Policy.Backends["fixture"]
	l.cfg.Policy.Backends["claude"] = l.cfg.Policy.Backends["fixture"]

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	ok, w, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	d := w.Decision
	target := l.laneTarget(d.LaneID)
	runGit(t, target, "reset", "--hard", base)
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), BaseSHAFile), base)
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), ItemBaseSHAFile), base)

	readAlarms := func() []alarms.Alarm {
		t.Helper()
		s, err := store.Open(context.Background(), l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var got []alarms.Alarm
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			got, err = alarms.Read(r, l.cfg.Now(), nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	settleRun := func(runID, backend, endCause, endingException string, exitCode int) {
		t.Helper()
		stepDecision := d
		req := *d.RunRequest
		req.RunID = runID
		req.Backend = backend
		stepDecision.RunRequest = &req
		if err := os.MkdirAll(RunDir(f.root, runID), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(RunDir(f.root, runID), "session-id"), "12345678-1234-1234-1234-123456789abc\n")
		rec := run.Record{
			RunID:           runID,
			ItemID:          d.ItemID,
			LaneID:          d.LaneID,
			Backend:         backend,
			State:           run.StateExited,
			ExitCode:        countPtr(exitCode),
			StartedAt:       l.cfg.Now().Format(time.RFC3339),
			FinishedAt:      l.cfg.Now().Format(time.RFC3339),
			EndCause:        endCause,
			EndingException: endingException,
			ArtifactRefs:    []run.ArtifactRef{},
		}
		if endCause == run.EndSettledIdle {
			rec.SettledAt = "2026-12-02T11:59:55Z"
			rec.HarnessEndedAt = "2026-12-02T12:00:00Z"
		}
		if class := ClassifyAttempt(rec, "RESULT: done\n"); class != AttemptAnswered {
			t.Fatalf("ClassifyAttempt(%s) = %s, want %s", runID, class, AttemptAnswered)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		out := l.settle(context.Background(), stepDecision, rec, "RESULT: done\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if out.err != nil || out.stop != "" {
			t.Fatalf("settle %s: err=%v stop=%q", runID, out.err, out.stop)
		}
	}

	// 1. EndSettled: pi settled but failed to exit -> alarm raised, work counted.
	settleRun("run-settled", "pi-build", run.EndNormalExit, "ended at agent_settled; pi did not exit after its session settled with no background work owed", 0)
	got := readAlarms()
	if len(got) != 1 || got[0].Kind != alarms.PiSettledIdle || !strings.Contains(got[0].Cause, "agent_settled") {
		t.Fatalf("alarms after EndSettled = %+v, want one %s naming agent_settled", got, alarms.PiSettledIdle)
	}

	// 2. Clean non-pi run does not clear the pi exit defect alarm.
	settleRun("run-claude", "claude", run.EndNormalExit, "", 0)
	got = readAlarms()
	if len(got) != 1 || got[0].Kind != alarms.PiSettledIdle {
		t.Fatalf("alarms after claude clean exit = %+v, want %s still active", got, alarms.PiSettledIdle)
	}

	// 3. Clean pi run clears the pi exit defect alarm.
	settleRun("run-pi-clean", "pi-build", run.EndNormalExit, "", 0)
	got = readAlarms()
	if len(got) != 0 {
		t.Fatalf("alarms after pi clean exit = %+v, want cleared", got)
	}
}

func TestPiSettledIdleAlarmOnParkedAndSettledIdle(t *testing.T) {
	for _, tc := range []struct {
		name            string
		endCause        string
		endingException string
		wantSubstr      string
	}{
		{
			name:            "EndParked",
			endCause:        run.EndNormalExit,
			endingException: "ended at parked; pi did not exit after parking",
			wantSubstr:      "ended at parked",
		},
		{
			name:       "EndSettledIdle",
			endCause:   run.EndSettledIdle,
			wantSubstr: "settled-idle",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			l.cfg.Policy.DefaultBackend = "pi"
			l.cfg.Policy.Backends["pi"] = l.cfg.Policy.Backends["fixture"]

			base := runGit(t, f.root, "rev-parse", TrunkRef)
			p := mustPlan(t, l)[0]
			ok, w, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
			if err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
			d := w.Decision
			d.RunRequest.Backend = "pi"
			target := l.laneTarget(d.LaneID)
			runGit(t, target, "reset", "--hard", base)
			writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), BaseSHAFile), base)
			writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), ItemBaseSHAFile), base)
			if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), "session-id"), "12345678-1234-1234-1234-123456789abc\n")
			rec := run.Record{
				RunID:           d.RunRequest.RunID,
				ItemID:          d.ItemID,
				LaneID:          d.LaneID,
				Backend:         "pi",
				State:           run.StateExited,
				ExitCode:        countPtr(0),
				StartedAt:       l.cfg.Now().Format(time.RFC3339),
				FinishedAt:      l.cfg.Now().Format(time.RFC3339),
				EndCause:        tc.endCause,
				EndingException: tc.endingException,
				ArtifactRefs:    []run.ArtifactRef{},
			}
			if tc.endCause == run.EndSettledIdle {
				rec.SettledAt = "2026-12-02T11:59:55Z"
				rec.HarnessEndedAt = "2026-12-02T12:00:00Z"
			}
			if class := ClassifyAttempt(rec, "RESULT: done\n"); class != AttemptAnswered {
				t.Fatalf("ClassifyAttempt(%s) = %s, want %s", tc.name, class, AttemptAnswered)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			out := l.settle(context.Background(), d, rec, "RESULT: done\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
			if out.err != nil || out.stop != "" {
				t.Fatalf("settle: err=%v stop=%q", out.err, out.stop)
			}

			s, err := store.Open(context.Background(), l.cfg.Store, true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var got []alarms.Alarm
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				got, err = alarms.Read(r, l.cfg.Now(), nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Kind != alarms.PiSettledIdle || !strings.Contains(got[0].Cause, tc.wantSubstr) {
				t.Fatalf("alarms = %+v, want one %s containing %q", got, alarms.PiSettledIdle, tc.wantSubstr)
			}
		})
	}
}
