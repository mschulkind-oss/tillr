package policy

import (
	"context"
	"os"
	"testing"
	"time"
)

// QuotaPoolDue is the idle fallback's guard: it reports a pool that an unscoped refresh
// would probe, and stays quiet for a fresh reading or a pool in failure backoff.
func TestQuotaPoolDueFollowsFreshnessAndBackoff(t *testing.T) {
	saved := quotaBackoffJitter
	quotaBackoffJitter = zeroJitter
	t.Cleanup(func() { quotaBackoffJitter = saved })

	f := newBackoffFixture(t, "boom")
	due := func(at time.Time) bool {
		t.Helper()
		got, err := QuotaPoolDue(context.Background(), f.storePath, []*Policy{f.policy}, 0, func() time.Time { return at })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if !due(t0) {
		t.Fatal("a pool with no reading is not due")
	}
	f.refresh(t, t0)
	if due(t0.Add(time.Second)) {
		t.Fatal("a fresh reading is due")
	}
	stale := t0.Add(QuotaProbeInterval + time.Second)
	if !due(stale) {
		t.Fatal("a stale reading is not due")
	}
	f.refresh(t, stale)
	if due(stale.Add(time.Second)) {
		t.Fatal("a refreshed reading is still due")
	}
}

func TestQuotaPoolDueSkipsPoolInFailureBackoff(t *testing.T) {
	saved := quotaBackoffJitter
	quotaBackoffJitter = zeroJitter
	t.Cleanup(func() { quotaBackoffJitter = saved })

	f := newBackoffFixture(t, "boom")
	if err := os.WriteFile(f.failFlag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	f.refresh(t, t0)
	due := func(at time.Time) bool {
		t.Helper()
		got, err := QuotaPoolDue(context.Background(), f.storePath, []*Policy{f.policy}, 0, func() time.Time { return at })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if due(t0.Add(time.Minute - time.Second)) {
		t.Fatal("a pool inside its failure backoff is due")
	}
	if !due(t0.Add(time.Minute + time.Second)) {
		t.Fatal("a failed pool past its backoff is not due")
	}
}

// The idle guard and refreshQuotaPools share one selection (D-RQR3). With a
// shadowing inactive profile, QuotaPoolDue must agree with the pools that
// selectQuotaPools hands the refresh, and must never count the shadowed command.
func TestQuotaPoolDueMatchesRefreshSelectionWithShadowedProfile(t *testing.T) {
	saved := quotaBackoffJitter
	quotaBackoffJitter = zeroJitter
	t.Cleanup(func() { quotaBackoffJitter = saved })

	f := newBackoffFixture(t, "boom")
	shadow := &Policy{Backends: map[string]Backend{}}
	for name, b := range f.policy.Backends {
		shadow.Backends[name] = b
	}
	sb := shadow.Backends["sub-a"]
	sb.Quota = []string{"shadowed-command"}
	shadow.Backends["sub-a"] = sb
	policies := []*Policy{f.policy, shadow}

	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	check := func(at time.Time, wantDue bool) {
		t.Helper()
		ctx := context.Background()
		got, err := QuotaPoolDue(ctx, f.storePath, policies, 0, func() time.Time { return at })
		if err != nil {
			t.Fatal(err)
		}
		backends := firstBackends(orderedPolicies(policies, 0))
		st, err := readQuotaProbeState(ctx, f.storePath, backends)
		if err != nil {
			t.Fatal(err)
		}
		pending, _, _ := selectQuotaPools(backends, st, at, "", false)
		if got != (len(pending) > 0) || got != wantDue {
			t.Fatalf("at %v: QuotaPoolDue=%v, refresh selects %d pools, want due=%v", at, got, len(pending), wantDue)
		}
		for _, p := range pending {
			if p.quota[0] == "shadowed-command" {
				t.Fatalf("at %v: refresh selected the shadowed command", at)
			}
		}
	}
	check(t0, true)
	f.refresh(t, t0)
	check(t0.Add(time.Second), false)
	stale := t0.Add(QuotaProbeInterval + time.Second)
	check(stale, true)
}
