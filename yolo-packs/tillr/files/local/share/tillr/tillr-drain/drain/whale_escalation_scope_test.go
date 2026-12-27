package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/store"
)

// A breaker hold on an item outside the active dispatch scope is parked intake, not
// a run the whale must resolve, so it opens no whale escalation. An item the scope
// admits still opens one. A run-live hold opens none even when it carries the breaker
// generation of a retry-circuit-breaker item whose mechanic run is still executing.
func TestWhaleEscalationDoesNotFullScanInsideWriteTransaction(t *testing.T) {
	f, l := passFixture(t, "breaker-item")
	ctx := t.Context()
	const id = "breaker-item"
	var p plannedApplication
	fixtureWrite(t, f, func(tx *store.Tx) error {
		r := tx.Reader()
		states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
		if err != nil {
			return err
		}
		d := Decision{ItemID: id, Action: ActionHold, Reason: ReasonRetryCircuitBreaker}
		generation := states[id].Reset
		d.BreakerGeneration = &generation
		p.decision = d
		p.version, err = inputVersion(r, d)
		return err
	})
	// Warm the read-only eligibility snapshot before measuring the reconciliation.
	fixtureRead(t, f, func(r *store.Reader) error {
		_, err := readPendingHistoryStateCached(r)
		return err
	})
	cache := pausedJudgeEligibleCacheFor(f.storePath)
	before := cache.fullScans.Load()
	if err := l.reconcileWhaleEscalations(ctx, []plannedApplication{p}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	if got := cache.fullScans.Load() - before; got != 0 {
		t.Fatalf("reconciliation performed %d paused-judge full scans after warming read-only cache, want 0", got)
	}
}

func TestWhaleEscalationOpensOnlyForItemsInsideDispatchScope(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sources []string
		reason  string
		want    int
	}{
		{name: "item outside the active scope opens nothing", sources: []string{"request"}, reason: ReasonRetryCircuitBreaker + ": retry ceiling", want: 0},
		{name: "item inside the active scope opens one", sources: []string{"alert-triage"}, reason: ReasonRetryCircuitBreaker + ": retry ceiling", want: 1},
		{name: "run-live hold with an active mechanic run opens nothing", sources: []string{"alert-triage"}, reason: ReasonRunLive, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "breaker-item")
			ctx := t.Context()
			at := l.cfg.Now()
			const id = "breaker-item"
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = ?`, "alert-triage", id)
				return err
			})
			if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, tc.sources, "whale", at, false); err != nil {
				t.Fatal(err)
			}
			var plans []plannedApplication
			fixtureWrite(t, f, func(tx *store.Tx) error {
				r := tx.Reader()
				states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
				if err != nil {
					return err
				}
				d := Decision{ItemID: id, Action: ActionHold, Reason: tc.reason, Attempt: 4}
				generation := states[id].Reset
				d.BreakerGeneration = &generation
				p := plannedApplication{decision: d}
				p.version, err = inputVersion(r, p.decision)
				plans = append(plans, p)
				return err
			})
			if err := l.reconcileWhaleEscalations(ctx, plans, at); err != nil {
				t.Fatal(err)
			}
			var got int
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return tx.Reader().QueryRow(`SELECT count(*) FROM whale_escalations WHERE item_id = ?`, id).Scan(&got)
			})
			if got != tc.want {
				t.Fatalf("whale escalations opened for %s = %d, want %d", id, got, tc.want)
			}
		})
	}
}
