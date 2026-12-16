package policy

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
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
	if s.ParentLimits == nil {
		t.Fatal("design policy missing parent_limits")
	}
	if !reflect.DeepEqual(s.ParentLimits.StrippedTools, []string{"grep", "find", "ls", "codemode", "background_task"}) {
		t.Fatalf("stripped_tools %v", s.ParentLimits.StrippedTools)
	}
	if s.ParentLimits.ShellWarnAt != 6 || s.ParentLimits.ShellCap != 10 ||
		s.ParentLimits.ReadWarnAt != 15 || s.ParentLimits.ReadCap != 30 ||
		s.ParentLimits.ReadBonusPerBatch != 15 || !s.ParentLimits.ScoutUnlockOnFail {
		t.Fatalf("unexpected parent_limits %+v", s.ParentLimits)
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
		s, ok := CompileSubagentPolicy(p, c.seat, c.access)
		if ok != c.want {
			t.Errorf("%s/%s: got %v", c.seat, c.access, ok)
		}
		if ok && c.seat == "plan" && s.ParentLimits != nil {
			t.Errorf("read-only plan run unexpectedly got design parent_limits: %+v", s.ParentLimits)
		}
	}
	p.SeatLists, p.Seats = nil, map[string]string{"design": "d"}
	if _, ok := CompileSubagentPolicy(p, "design", "write"); ok {
		t.Error("no scout seat must stage nothing")
	}
}

func TestSubagentPolicyDesignUncappedCommandsAllowWorktreeIntegration(t *testing.T) {
	t.Parallel()
	p := subagentTestPolicy(t)
	s, ok := CompileSubagentPolicy(p, "design", "write")
	if !ok || s.ParentLimits == nil {
		t.Fatal("design run staged no parent_limits")
	}
	for _, prefix := range []string{"git merge", "git rebase", "git rev-parse", "git cherry-pick"} {
		if !slices.Contains(s.ParentLimits.UncappedCommands, prefix) {
			t.Errorf("uncapped_commands %v missing %q", s.ParentLimits.UncappedCommands, prefix)
		}
	}
}
