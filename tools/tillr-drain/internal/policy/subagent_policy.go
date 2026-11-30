package policy

import (
	"encoding/json"
	"path"
	"strings"
)

// SubagentPolicyFile is the run-scoped file staging writes beside the brief when a run
// may spawn read-only children. Adapters read it; nothing else does.
const SubagentPolicyFile = "subagent-policy.json"

// Defaults the design (docs/design/tillr-designer-scouts.md section 4.3) fixes: scouts launch in
// one parallel call of at most four, and each subagent call carries a 300-second timeout.
const (
	SubagentMaxConcurrency = 4
	SubagentTimeoutMS      = 300000
)

// ReadOnlySubagentRoles are the only children a design or read-only plan run may spawn.
// Writing roles (worker, delegate) and Tier-3 roles (designer, oracle) are never listed.
var ReadOnlySubagentRoles = []string{"scout", "researcher", "evidence-auditor"}

// SubagentRoute is one backend a child role may run on. Every value is read from the
// policy; no model id is spelled in this package.
type SubagentRoute struct {
	Backend string `json:"backend"`
	Adapter string `json:"adapter"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
}

// SubagentRole is one allowed child role: its pinned route and the fallbacks, in order.
type SubagentRole struct {
	SubagentRoute
	Fallbacks []SubagentRoute `json:"fallbacks,omitempty"`
}

// SubagentPolicy is the compiled, run-scoped subagent policy.
type SubagentPolicy struct {
	Version        int                     `json:"version"`
	Seat           string                  `json:"seat"`
	AllowedAgents  []string                `json:"allowed_agents"`
	MaxConcurrency int                     `json:"max_concurrency"`
	TimeoutMS      int                     `json:"timeout_ms"`
	Agents         map[string]SubagentRole `json:"agents"`
}

// adapterKind answers the harness an adapter path names: `run-pi` is "pi".
func adapterKind(adapter string) string {
	return strings.TrimPrefix(path.Base(adapter), "run-")
}

// CompileSubagentPolicy answers the subagent policy a run on seat with the given
// worktree access stages, or false when the run spawns no policed children: only the
// design seat and read-only plan runs get one, and only when the policy maps a scout
// seat (Tier 1) whose backends it declares. The first scout backend pins every allowed
// role; the rest of the scout seat list are its fallbacks.
func CompileSubagentPolicy(p *Policy, seat, access string) (SubagentPolicy, bool) {
	if p == nil || !(seat == "design" || (seat == "plan" && access == "read_only")) {
		return SubagentPolicy{}, false
	}
	var routes []SubagentRoute
	for _, name := range p.SeatList("scout") {
		b, ok := p.Backends[name]
		if !ok || b.Model == "" {
			continue
		}
		routes = append(routes, SubagentRoute{Backend: name, Adapter: adapterKind(b.Adapter), Model: b.Model, Effort: b.Effort})
	}
	if len(routes) == 0 {
		return SubagentPolicy{}, false
	}
	out := SubagentPolicy{
		Version:        1,
		Seat:           seat,
		AllowedAgents:  append([]string(nil), ReadOnlySubagentRoles...),
		MaxConcurrency: SubagentMaxConcurrency,
		TimeoutMS:      SubagentTimeoutMS,
		Agents:         map[string]SubagentRole{},
	}
	for _, role := range out.AllowedAgents {
		out.Agents[role] = SubagentRole{SubagentRoute: routes[0], Fallbacks: append([]SubagentRoute(nil), routes[1:]...)}
	}
	return out, true
}

// SubagentPolicyJSON is the deterministic file body: map keys sort, lists keep order.
func SubagentPolicyJSON(s SubagentPolicy) []byte {
	raw, _ := json.MarshalIndent(s, "", "  ")
	return append(raw, '\n')
}
