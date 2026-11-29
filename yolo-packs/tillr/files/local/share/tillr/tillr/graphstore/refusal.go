package graphstore

import "fmt"

// Reason is the stable name of a refusal.
type Reason string

// The ten refusals of tillr-graph-is-the-path.md Section 4.3 carry Rule 1 to 10. The
// rest are the refusals Section 6 of tillr-storage.md names for calls that are not a
// transformation, and carry Rule 0.
const (
	ReasonFixedField      Reason = "fixed-field"       // 1
	ReasonEdgeTargetFixed Reason = "edge-target-fixed" // 2
	ReasonPremiseHeld     Reason = "premise-held"      // 3
	ReasonCycle           Reason = "cycle"             // 4
	ReasonStale           Reason = "stale-revision"    // 5
	ReasonDanglingInput   Reason = "dangling-input"    // 6
	ReasonClaim           Reason = "claim-refused"     // 7
	ReasonEnding          Reason = "ending-refused"    // 8
	ReasonReadOnlyParent  Reason = "read-only-parent"  // 9
	ReasonUndeclared      Reason = "undeclared"        // 10

	ReasonNoSuchItem     Reason = "no-such-item"
	ReasonItemExists     Reason = "item-exists"
	ReasonNotRunning     Reason = "not-running"
	ReasonLaneInUse      Reason = "lane-in-use"
	ReasonEdgeConstrains Reason = "edge-constrains-claimed-node"
	ReasonFactKind       Reason = "fact-kind-undeclared"
	ReasonMalformed      Reason = "malformed"
)

var ruleOf = map[Reason]int{
	ReasonFixedField: 1, ReasonEdgeTargetFixed: 2, ReasonPremiseHeld: 3, ReasonCycle: 4,
	ReasonStale: 5, ReasonDanglingInput: 6, ReasonClaim: 7, ReasonEnding: 8,
	ReasonReadOnlyParent: 9, ReasonUndeclared: 10,
}

// Refusal is a write the store did not apply, with the reason.
type Refusal struct {
	Rule   int    `json:"rule"`
	Reason Reason `json:"reason"`
	Detail string `json:"detail,omitempty"`
	// Holder is who holds a node a claim lost, when someone does.
	Holder *NodeRef `json:"holder,omitempty"`
	// Revision is the stored revision the refusal was made against.
	Revision int64 `json:"revision"`
}

// Error lets a Refusal travel as an error where a caller wants one.
func (r *Refusal) Error() string {
	return fmt.Sprintf("refused (%s): %s", r.Reason, r.Detail)
}

func refuse(reason Reason, format string, args ...any) *Refusal {
	return &Refusal{Rule: ruleOf[reason], Reason: reason, Detail: fmt.Sprintf(format, args...)}
}
