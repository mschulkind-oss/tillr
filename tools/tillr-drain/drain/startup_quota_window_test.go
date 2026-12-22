package drain

import (
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// A loop restart during an active backend-window closure must start directly on
// the fallback profile: the persisted closure is read by NewLoop before the
// profile index is chosen, so the exhausted primary holds no items for even one
// pass. The closure is persisted first, then a fresh loop is constructed from the
// same config and only its constructor's answer is checked.
func TestLoopRestartDuringBackendWindowStartsOnFallbackProfile(t *testing.T) {
	sf := newSwitchFixture(t)

	reset := sf.at.Add(3 * time.Hour)
	fixtureWrite(t, sf.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES('pref','weekly',1,'rejected',?,'closing-run')`, reset.UnixMilli())
		return err
	})

	// The restarted loop is built from the same config; NewLoop itself must put the
	// fallback in force before returning.
	restarted, err := NewLoop(sf.l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	restarted.policyMu.RLock()
	index, profile := restarted.policyState.ProfileIndex, restarted.policyState.Profile
	restarted.policyMu.RUnlock()
	if index == 0 || profile != "fall" {
		t.Fatalf("restart during backend-window closure: index %d profile %q, want the fallback (index > 0, fall)", index, profile)
	}
	if n := len(sf.switches(t)); n != 0 {
		t.Fatalf("startup recorded %d drain.profile-switched events, want none", n)
	}
}
