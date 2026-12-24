package main_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/domainpolicy"
)

const cliEscalationPolicy = `schema = 1
domain = "chart"

[ladder.default]
rungs = ["worker", "designer", "whale", "owner"]
optional_rungs = ["whale"]
direct_to_owner = ["access", "owner"]

[[holds]]
id = "trunk-broken"
class = "waits on work"
where = "trunk"
mover = "recover trunk"
handler_kind = "drain"
handler_id = "drain:proveTrunkOrFileFixer"
sm_state = "held"
timeout = "30m"
on_timeout = "escalate:whale"
`

func writeCLIEscalationTopology(t *testing.T, root, timeoutEdge string) {
	t.Helper()
	writePolicyFile(t, root+"/pack.toml", "[pack]\nname = \"chart\"\nschema = 1\n")
	writePolicyFile(t, root+"/escalation/default.toml", cliEscalationPolicy)
	writePolicyFile(t, root+"/routing.sm", `machine routing
  package routing
state held initial wait owner=drain timeout=30m escalate=whale_held
state whale_held wait owner=drain timeout=30m escalate=routed
state owner_wait human_wait owner=owner
state stranded wait owner=drain timeout=30m escalate=routed
state routed terminal
event timeout

subsystem routing
`+timeoutEdge+`
  from whale_held on timeout -> routed
`)
}

func TestEscalationCheckJSONBindsLiveHandlersAndStatemap(t *testing.T) {
	root := t.TempDir()
	writeCLIEscalationTopology(t, root, "  from held on timeout -> whale_held\n")
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "escalation", "check", "--json", "--dir", root)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var snap domainpolicy.Snapshot
	if err := json.Unmarshal([]byte(stdout), &snap); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout)
	}
	if len(snap.StateMachineChecks) != 1 || snap.StateMachineChecks[0].Handler != "drain:proveTrunkOrFileFixer" {
		t.Fatalf("checks = %+v", snap.StateMachineChecks)
	}
}

func TestEscalationCheckRefusesUnroutedTimeout(t *testing.T) {
	root := t.TempDir()
	writeCLIEscalationTopology(t, root, "")
	writePolicyFile(t, root+"/escalation/default.toml", strings.Replace(cliEscalationPolicy, `sm_state = "held"`, `sm_state = "stranded"`, 1))
	code, stdout, stderr := runWrapper(t, t.TempDir(), "", "escalation", "check", "--dir", root)
	if code != 2 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "no outgoing statemap route") && !strings.Contains(stderr, "no statemap edge held -> whale_held") {
		t.Fatalf("stderr = %q", stderr)
	}
}
