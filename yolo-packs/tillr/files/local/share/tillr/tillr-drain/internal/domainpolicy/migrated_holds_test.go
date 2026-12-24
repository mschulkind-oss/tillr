package domainpolicy

import (
	"path/filepath"
	"strings"
	"testing"

	tillrpolicy "github.com/mschulkind-oss/tillr/domainpolicy"
)

var migratedHoldBindings = map[string]struct {
	state   string
	handler string
	prefix  bool
}{
	"retry-circuit-breaker": {state: "retry_breaker_held", handler: "rung:whale", prefix: true},
	"run-link-missing":      {state: "run_link_missing_held", handler: "drain:recoverOrFileDefect", prefix: true},
	"run-unjudged":          {state: "run_unjudged_held", handler: "rung:whale"},
	"repeating-call":        {state: "repeating_call_held", handler: "drain:restartFreshOrFileDefect"},
	"stale-base":            {state: "stale_base_fault_held", handler: "seat:designer"},
	"adapter-refused":       {state: "triage_fault_held", handler: "rung:whale", prefix: true},
}

func migratedHoldRegistries() (map[string]bool, map[string]bool) {
	return map[string]bool{
		"drain:proveTrunkOrFileFixer":    true,
		"drain:recoverOrFileDefect":      true,
		"drain:restartFreshOrFileDefect": true,
		"drain:whaleBoundPromote":        true,
	}, map[string]bool{
		"seat:worker":   true,
		"seat:designer": true,
	}
}

func TestMigratedHoldsBindGeneratedStatesAndExecutableHandlers(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", "..", "..", ".."))
	loop, seats := migratedHoldRegistries()
	policy, err := CompileVerified(root, loop, seats)
	if err != nil {
		t.Fatalf("CompileVerified: %v", err)
	}

	found := map[string]bool{}
	for _, hold := range policy.EscalationHandlers() {
		want, ok := migratedHoldBindings[hold.ID]
		if !ok {
			continue
		}
		if found[hold.ID] {
			t.Fatalf("migrated hold %q compiled more than once", hold.ID)
		}
		found[hold.ID] = true
		if hold.SMState != want.state || hold.HandlerID != want.handler || hold.MatchPrefix != want.prefix {
			t.Errorf("hold %q = state %q handler %q prefix %v; want state %q handler %q prefix %v",
				hold.ID, hold.SMState, hold.HandlerID, hold.MatchPrefix, want.state, want.handler, want.prefix)
		}
	}
	for reason := range migratedHoldBindings {
		if !found[reason] {
			t.Errorf("migrated hold %q was not compiled", reason)
		}
	}

	checks := map[string]bool{}
	for _, check := range policy.StateMachineChecks() {
		checks[check.Target] = check.Status == "ok"
	}
	for reason := range migratedHoldBindings {
		if !checks["hold:"+reason] {
			t.Errorf("migrated hold %q has no successful state-machine contract", reason)
		}
	}
}

func TestMigratedHoldPolicyRejectsBrokenContracts(t *testing.T) {
	t.Run("unknown state", func(t *testing.T) {
		root := t.TempDir()
		writeVerifiedFixture(t, root, strings.Replace(verifiedFixturePolicy, `sm_state = "held"`, `sm_state = "missing-held"`, 1), `  from held on timeout -> whale_held
`)
		_, err := Compile(root, tillrpolicy.WithKnownSMStates("held", "whale_held", "owner_wait", "routed"))
		if err == nil || !strings.Contains(err.Error(), "unknown sm_state") {
			t.Fatalf("error = %v, want unknown sm_state", err)
		}
	})

	t.Run("duplicate reason", func(t *testing.T) {
		root := t.TempDir()
		duplicate := verifiedFixturePolicy + `
[[holds]]
id = "api-down"
class = "alarm"
where = "external"
mover = "recover the API"
handler_kind = "drain"
handler_id = "drain:recover-api"
sm_state = "held"
`
		writeVerifiedFixture(t, root, duplicate, `  from held on timeout -> whale_held
`)
		_, err := Compile(root)
		if err == nil || !strings.Contains(err.Error(), "duplicate hold id") {
			t.Fatalf("error = %v, want duplicate hold", err)
		}
	})

	t.Run("nil handler", func(t *testing.T) {
		root := filepath.Clean(filepath.Join("..", "..", "..", ".."))
		loop, seats := migratedHoldRegistries()
		loop["drain:restartFreshOrFileDefect"] = false
		_, err := CompileVerified(root, loop, seats)
		if err == nil || !strings.Contains(err.Error(), "missing or nil function") {
			t.Fatalf("error = %v, want nil handler refusal", err)
		}
	})

	t.Run("duplicate match prefix", func(t *testing.T) {
		root := t.TempDir()
		policy := strings.Replace(verifiedFixturePolicy, `id = "api-down"`, "id = \"api\"\nmatch_prefix = true", 1)
		policy += `
[[holds]]
id = "api-down"
match_prefix = true
class = "alarm"
where = "external"
mover = "recover the API"
handler_kind = "drain"
handler_id = "drain:recover-api"
sm_state = "held"
`
		writeVerifiedFixture(t, root, policy, `  from held on timeout -> whale_held
`)
		_, err := Compile(root)
		if err == nil || !strings.Contains(err.Error(), "match_prefix overlaps") {
			t.Fatalf("error = %v, want overlapping match_prefix", err)
		}
	})
}
