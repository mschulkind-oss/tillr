package domainpolicy

import (
	"path/filepath"
	"strings"
	"testing"
)

func writeVerifiedFixture(t *testing.T, root, policy, transitions string) {
	t.Helper()
	writeFixtureFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
	writeFixtureFile(t, filepath.Join(root, "escalation", "default.toml"), policy)
	writeFixtureFile(t, filepath.Join(root, "routing.sm"), `machine routing
  package routing
state held initial wait owner=drain timeout=30m escalate=whale_held
state whale_held wait owner=drain
state owner_wait human_wait owner=owner
state stranded wait owner=drain timeout=30m escalate=routed
state routed terminal
event timeout
event finish

subsystem routing
`+transitions+`
  from held on finish -> routed
  from owner_wait on finish -> routed
`)
}

const verifiedFixturePolicy = `schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "designer", "whale", "owner"]
optional_rungs = ["whale"]
direct_to_owner = ["access", "owner"]

[retry.transient]
on_exhausted = "escalate:whale"

[[holds]]
id = "api-down"
class = "waits on work"
where = "external"
mover = "recover the API"
handler_kind = "drain"
handler_id = "drain:recover-api"
sm_state = "held"
timeout = "30m"
on_timeout = "escalate:whale"
`

func TestCompileVerifiedBindsStartupRegistryAndStatemap(t *testing.T) {
	root := t.TempDir()
	writeVerifiedFixture(t, root, verifiedFixturePolicy, `  from held on timeout -> whale_held
`)
	policy, err := CompileVerified(root,
		map[string]bool{"drain:recover-api": true, "drain:whaleBoundPromote": true},
		map[string]bool{"seat:worker": true, "seat:designer": true},
	)
	if err != nil {
		t.Fatalf("CompileVerified: %v", err)
	}
	checks := policy.StateMachineChecks()
	if len(checks) != 1 || checks[0].SMState != "held" || checks[0].Handler != "drain:recover-api" {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestCompileVerifiedRejectsUnroutedStartupHold(t *testing.T) {
	root := t.TempDir()
	writeVerifiedFixture(t, root, strings.Replace(verifiedFixturePolicy, `sm_state = "held"`, `sm_state = "stranded"`, 1), "")
	_, err := CompileVerified(root,
		map[string]bool{"drain:recover-api": true, "drain:whaleBoundPromote": true},
		map[string]bool{"seat:worker": true, "seat:designer": true},
	)
	if err == nil || !strings.Contains(err.Error(), "no outgoing statemap route") {
		t.Fatalf("error = %v, want missing timeout route", err)
	}
}

func TestCompileVerifiedRejectsNilStartupRegistryFunction(t *testing.T) {
	root := t.TempDir()
	writeVerifiedFixture(t, root, verifiedFixturePolicy, "")
	_, err := CompileVerified(root,
		map[string]bool{"drain:recover-api": false, "drain:whaleBoundPromote": true},
		map[string]bool{"seat:worker": true, "seat:designer": true},
	)
	if err == nil || !strings.Contains(err.Error(), "missing or nil function") {
		t.Fatalf("error = %v, want nil registry refusal", err)
	}
}
