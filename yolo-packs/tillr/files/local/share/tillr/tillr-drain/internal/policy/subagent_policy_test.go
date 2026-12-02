package policy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func subagentTestPolicy(t *testing.T) *Policy {
	t.Helper()
	var p Policy
	doc := `{"default_backend":"b","seats":{"design":"d","build":"b","scout":["s1","s2"]},
	"backends":{"b":{"adapter":"run-pi","model":"v/build","effort":"high"},
	"d":{"adapter":"run-pi","model":"v/frontier","effort":"high"},
	"s1":{"adapter":"tools/tillr-run/backends/pi/run-pi","model":"v/small","effort":"low"},
	"s2":{"adapter":"run-claude","model":"tiny","effort":"low"}}}`
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func TestSubagentPolicyDesignPinsScoutSeat(t *testing.T) {
	t.Parallel()
	p := subagentTestPolicy(t)
	s, ok := CompileSubagentPolicy(p, "design", "write")
	if !ok {
		t.Fatal("design run staged no policy")
	}
	if !reflect.DeepEqual(s.AllowedAgents, []string{"scout", "researcher", "evidence-auditor"}) {
		t.Fatalf("allowed agents %v", s.AllowedAgents)
	}
	if s.MaxConcurrency != 4 || s.TimeoutMS != 300000 {
		t.Fatalf("defaults %d %d", s.MaxConcurrency, s.TimeoutMS)
	}
	scout := s.Agents["scout"]
	if scout.Model != "v/small" || scout.Effort != "low" || scout.Adapter != "pi" {
		t.Fatalf("scout %+v", scout)
	}
	if len(scout.Fallbacks) != 1 || scout.Fallbacks[0].Model != "tiny" || scout.Fallbacks[0].Adapter != "claude" {
		t.Fatalf("fallbacks %+v", scout.Fallbacks)
	}
	for _, banned := range []string{"worker", "delegate", "designer", "oracle"} {
		if _, in := s.Agents[banned]; in {
			t.Fatalf("%s must not be allowed", banned)
		}
	}
	if !bytes.Equal(SubagentPolicyJSON(s), SubagentPolicyJSON(s)) {
		t.Fatal("not deterministic")
	}
}

func TestSubagentPolicyOnlyDesignAndReadOnlyPlan(t *testing.T) {
	t.Parallel()
	p := subagentTestPolicy(t)
	cases := []struct {
		seat, access string
		want         bool
	}{{"design", "write", true}, {"plan", "read_only", true}, {"plan", "write", false}, {"build", "write", false}}
	for _, c := range cases {
		if _, ok := CompileSubagentPolicy(p, c.seat, c.access); ok != c.want {
			t.Errorf("%s/%s: got %v", c.seat, c.access, ok)
		}
	}
	p.SeatLists, p.Seats = nil, map[string]string{"design": "d"}
	if _, ok := CompileSubagentPolicy(p, "design", "write"); ok {
		t.Error("no scout seat must stage nothing")
	}
}
