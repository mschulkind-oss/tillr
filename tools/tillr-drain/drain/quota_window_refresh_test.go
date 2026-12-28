package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// backendWindowQuotaFixture writes a quota command that prints whatever
// payload holds, so a test controls the reading each refresh sees.
type backendWindowQuotaFixture struct {
	command string
	payload string
	clock   func() time.Time
}

// newBackendWindowQuotaFixture takes the clock the reading is taken at, so a
// window's reset_at stays in the future of each reading the drain decodes.
func newBackendWindowQuotaFixture(t *testing.T, f refusalLoopFixture, clock func() time.Time) backendWindowQuotaFixture {
	t.Helper()
	q := backendWindowQuotaFixture{
		command: filepath.Join(f.root, "window-quota"),
		payload: filepath.Join(f.root, "window-quota.json"),
		clock:   clock,
	}
	if err := writeForkSafe(q.command, []byte(fmt.Sprintf("#!/bin/sh\ncat %q\n", q.payload)), 0700); err != nil {
		t.Fatal(err)
	}
	q.set(t, 0.95)
	return q
}

// set writes a single five-hour window at fraction.
func (q backendWindowQuotaFixture) set(t *testing.T, fraction float64) {
	t.Helper()
	reset := q.clock().Add(time.Hour).UTC().Format(time.RFC3339)
	body := fmt.Sprintf(`{"windows":[{"kind":"five_hour","fraction":%g,"reset_at":%q}]}`, fraction, reset)
	if err := os.WriteFile(q.payload, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// closeFixtureBackendWindow records a rejected terminal run so the fixture
// backend holds a closed backend_windows row that resets at reset.
func closeFixtureBackendWindow(t *testing.T, ctx context.Context, f refusalLoopFixture, l *Loop, at, reset time.Time) {
	t.Helper()
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	rec := run.Record{RunID: "refused-window", ItemID: "item-b", LaneID: "lane-1", Backend: "fixture", State: run.StateExited,
		ExitCode: code(1), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		t.Fatal(err)
	}
}

// backendWindowState reports the closure_state of the fixture backend's row,
// or "" when no row exists.
func backendWindowState(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		err := r.QueryRow(`SELECT closure_state FROM backend_windows WHERE backend='fixture'`).Scan(&state)
		if err != nil && err.Error() == "sql: no rows in result set" {
			return nil
		}
		return err
	})
	return state
}

// quotaUpdatedSince counts drain.quota-updated events with seq above after.
func quotaUpdatedSince(t *testing.T, f refusalLoopFixture, after int64) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.quota-updated' AND seq>?`, after).Scan(&n)
	})
	return n
}

func maxEventSeq(t *testing.T, f refusalLoopFixture) int64 {
	t.Helper()
	var seq int64
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events`).Scan(&seq)
	})
	return seq
}

// An idle loop with 0 running lanes, a held backend-window item and a closed
// row must wake once the quota interval passes and reopen on open windows.
func TestIdleBackendWindowHoldWakesPastRetryAndReopensOnOpenWindows(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	l.cfg.Lanes = []string{"lane-1"}
	at := time.Now().UTC().Truncate(time.Second)
	clock := at
	l.cfg.Now = func() time.Time { return clock }
	reset := at.Add(time.Hour)
	closeFixtureBackendWindow(t, ctx, f, l, at, reset)
	q := newBackendWindowQuotaFixture(t, f, func() time.Time { return clock })
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Quota, backend.Reserve = []string{q.command}, 0.2
	l.cfg.Policy.Backends["fixture"] = backend
	q.set(t, 0.95)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	if got := backendWindowState(t, f); got != "closed" {
		t.Fatalf("setup: row state %q, want closed while reading is above reserve", got)
	}

	holds := []Decision{{ItemID: "item-a", Action: ActionHold, Reason: ReasonBackendWindow}}
	l.setIdleState(l.captureIdleState(ctx, holds, at))
	// Advance past the stored retry deadline (the row's reset_at), not merely the poll interval.
	clock = reset.Add(time.Second)
	q.set(t, 0.1)
	before := maxEventSeq(t, f)
	// The idle sync fallback runs runSyncStep with no external wake; drive that step directly.
	var result LoopResult
	if err := l.runSyncStep(ctx, &result, false); err != nil {
		t.Fatalf("idle sync step: %v", err)
	}
	if n := quotaUpdatedSince(t, f, before); n == 0 {
		t.Fatal("idle backend-window hold past retry did not poll quota (no drain.quota-updated)")
	}
	// The fresh healthy reading clears the persisted closure even after its reset has passed.
	if got := backendWindowState(t, f); got != "open" {
		t.Fatalf("expired row state after healthy reading = %q, want open", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var status string
		if err := r.QueryRow(`SELECT status FROM backend_windows WHERE backend='fixture'`).Scan(&status); err != nil {
			return err
		}
		if status != "open" {
			t.Fatalf("expired row status after healthy reading = %q, want open", status)
		}

		windows, err := policy.ReadBackendWindows(r, clock)
		if err != nil {
			return err
		}
		if _, held := windows["fixture"]; held {
			t.Fatal("backend-window hold still derived after retry deadline and open-window poll")
		}
		shut, err := policy.ReadQuotaOnlyShut(r, clock, l.cfg.Policy)
		if err != nil {
			return err
		}
		if shut["fixture"] {
			t.Fatal("fixture still shut by quota after open-window poll past retry deadline")
		}
		return nil
	})
}

// Startup refresh (seedActorCaches calls refreshQuotas) clears a persisted
// closed row only when every window is below the reserve line.
func TestStartupQuotaRefreshReopensOnlyBelowReserveLine(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fraction float64
		want     string
	}{
		{"open windows reopen", 0.1, "open"},
		{"window at reserve line stays closed", 0.8, "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			at := time.Now().UTC().Truncate(time.Second)
			l.cfg.Now = func() time.Time { return at }
			reset := at.Add(time.Hour)
			closeFixtureBackendWindow(t, ctx, f, l, at, reset)
			q := newBackendWindowQuotaFixture(t, f, func() time.Time { return at })
			q.set(t, tc.fraction)
			backend := l.cfg.Policy.Backends["fixture"]
			backend.Quota, backend.Reserve = []string{q.command}, 0.2
			l.cfg.Policy.Backends["fixture"] = backend
			// Startup runs seedActorCaches, which refreshes quota first.
			var result LoopResult
			if err := l.seedActorCaches(ctx, &result); err != nil {
				t.Fatal(err)
			}
			if got := backendWindowState(t, f); got != tc.want {
				t.Fatalf("row state %q, want %q", got, tc.want)
			}
			if tc.want == "open" {
				fixtureRead(t, f, func(r *store.Reader) error {
					var status string
					if err := r.QueryRow(`SELECT status FROM backend_windows WHERE backend='fixture'`).Scan(&status); err != nil {
						return err
					}
					if status != "open" {
						t.Fatalf("row status %q, want open", status)
					}
					return nil
				})
				fixtureRead(t, f, func(r *store.Reader) error {
					var n int
					err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.backend-quota-reopened' AND object_id='fixture'`).Scan(&n)
					if err == nil && n != 1 {
						t.Fatalf("drain.backend-quota-reopened count=%d, want 1", n)
					}
					return err
				})
			}
		})
	}
}

// probe-backend must refresh the probed backend's quota reading, so the
// backend is no longer shut by a stale reading after a recovered probe.
func TestProbeBackendRefreshesQuotaAndClearsRecoveredWindow(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	at := time.Now().UTC().Truncate(time.Second)
	clock := at
	l.cfg.Now = func() time.Time { return clock }
	reset := at.Add(time.Hour)
	closeFixtureBackendWindow(t, ctx, f, l, at, reset)
	q := newBackendWindowQuotaFixture(t, f, func() time.Time { return time.Now() })
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Adapter, backend.Model = "/bin/true", "fixture-model"
	backend.Quota, backend.Reserve = []string{q.command}, 0.2
	l.cfg.Policy.Backends["fixture"] = backend
	q.set(t, 0.95)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	clock = at.Add(QuotaProbeInterval + time.Second)
	q.set(t, 0.1)

	if err := ProbeBackendDerived(ctx, f.storePath, f.root, "fixture", "", l.cfg.Policy); err != nil {
		t.Fatalf("probe-backend: %v", err)
	}
	if got := backendWindowState(t, f); got != "open" {
		t.Fatalf("row state %q after probe, want open", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		// The probe face reads the clock itself, so judge the fresh reading at real time.
		shut, err := readQuotaOnlyShut(r, time.Now(), l.cfg.Policy)
		if err != nil {
			return err
		}
		if shut["fixture"] {
			t.Fatal("probe-backend left the recovered backend shut by a stale quota reading")
		}
		return nil
	})
}

// A successful smoke check must not reopen a quota-configured backend on its own:
// a fresh reading at the reserve line leaves the row closed.
func TestProbeBackendSmokeSuccessDoesNotReopenOnNonRecoveringQuota(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	at := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return at }
	reset := at.Add(time.Hour)
	closeFixtureBackendWindow(t, ctx, f, l, at, reset)
	q := newBackendWindowQuotaFixture(t, f, time.Now)
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Adapter, backend.Model = "/bin/true", "fixture-model"
	backend.Quota, backend.Reserve = []string{q.command}, 0.2
	l.cfg.Policy.Backends["fixture"] = backend
	q.set(t, 0.95)

	if err := ProbeBackendDerived(ctx, f.storePath, f.root, "fixture", "", l.cfg.Policy); err != nil {
		t.Fatalf("probe-backend: %v", err)
	}
	if got := backendWindowState(t, f); got != "closed" {
		t.Fatalf("row state %q after smoke success with non-recovering quota, want closed", got)
	}
}

// Loop startup re-reads a pool even when a fresh reading is cached. A healthy
// reading taken before a refusal does not show the backend recovered, so the
// refusal must not hide the reopen (D-QPS4).
func TestStartupRefreshPollsPastFreshReadingAndReopensRecoveredRow(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	at := time.Now().UTC().Truncate(time.Second)
	clock := at
	l.cfg.Now = func() time.Time { return clock }
	q := newBackendWindowQuotaFixture(t, f, func() time.Time { return clock })
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Quota, backend.Reserve = []string{q.command}, 0.2
	l.cfg.Policy.Backends["fixture"] = backend
	q.set(t, 0.1)
	if err := l.refreshQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	clock = at.Add(time.Minute)
	closeFixtureBackendWindow(t, ctx, f, l, clock, clock.Add(time.Hour))
	if got := backendWindowState(t, f); got != "closed" {
		t.Fatalf("setup: row state %q, want closed after refusal", got)
	}
	before := maxEventSeq(t, f)
	var result LoopResult
	if err := l.seedActorCaches(ctx, &result); err != nil {
		t.Fatal(err)
	}
	if n := quotaUpdatedSince(t, f, before); n == 0 {
		t.Fatal("startup did not re-read the pool past a fresh cached reading")
	}
	if got := backendWindowState(t, f); got != "open" {
		t.Fatalf("row state %q after startup with healthy reading, want open", got)
	}
}

// An explicit -- <smoke check> probe of a quota-configured backend is decided by
// the quota reading: a smoke success alone leaves a non-recovering row closed.
func TestExplicitProbeQuotaDecidesReopen(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fraction float64
		want     string
	}{
		{"non-recovering reading stays closed", 0.95, "closed"},
		{"recovered reading reopens", 0.1, "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			at := time.Now().UTC().Truncate(time.Second)
			l.cfg.Now = func() time.Time { return at }
			closeFixtureBackendWindow(t, ctx, f, l, at, at.Add(time.Hour))
			q := newBackendWindowQuotaFixture(t, f, time.Now)
			backend := l.cfg.Policy.Backends["fixture"]
			backend.Quota, backend.Reserve = []string{q.command}, 0.2
			l.cfg.Policy.Backends["fixture"] = backend
			q.set(t, tc.fraction)
			if err := ProbeBackendExplicit(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}, l.cfg.Policy); err != nil {
				t.Fatalf("explicit probe: %v", err)
			}
			if got := backendWindowState(t, f); got != tc.want {
				t.Fatalf("row state %q after explicit smoke success, want %q", got, tc.want)
			}
		})
	}
}

func TestIdleSkipsSteadyQuotaProbesAndWakesOnAvailabilityChange(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := t.Context()
	l.cfg.ExitWhenDrained = false
	at := l.cfg.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	q := newBackendWindowQuotaFixture(t, f, l.cfg.Now)
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Quota, backend.Reserve = []string{q.command}, 0.2
	l.cfg.Policy.Backends["fixture"] = backend
	probe := func(fraction float64) {
		t.Helper()
		q.set(t, fraction)
		before := maxEventSeq(t, f)
		if err := l.refreshQuotasForced(ctx); err != nil {
			t.Fatal(err)
		}
		if got := quotaUpdatedSince(t, f, before); got != 1 {
			t.Fatalf("quota events after probe at fraction %g = %d, want 1", fraction, got)
		}
	}
	capture := func() {
		t.Helper()
		l.setIdleState(l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, at))
		if l.idleState == nil {
			t.Fatal("could not capture idle state")
		}
	}
	probe(0.1)
	for i, tc := range []struct {
		fraction float64
		wantSkip bool
	}{
		{0.2, true}, {0.95, false}, {0.9, true}, {0.1, false},
	} {
		capture()
		at = at.Add(QuotaProbeInterval + time.Second)
		probe(tc.fraction)
		checkPass := func() {
			if skip, reason := l.idleUnchangedReason(ctx, at); skip != tc.wantSkip || (!tc.wantSkip && reason != "actionable-event:"+quotaUpdatedKind) {
				t.Errorf("fraction %g: pass skip = %v (%s), want %v with a named quota veto on change", tc.fraction, skip, reason, tc.wantSkip)
			}
		}
		// Exercise each path as the first reader after a steady quota write.
		if i == 0 {
			checkPass()
		}
		if skip := l.idleFallbackUnchanged(ctx, false); skip != tc.wantSkip {
			t.Errorf("fraction %g: fallback skip = %v, want %v", tc.fraction, skip, tc.wantSkip)
		}
		if i != 0 {
			checkPass()
		}
	}
}
