package lanelease

import "fmt"

// AllStates lists every declared state in lane-lease.sm.
var AllStates = []State{
	StateFree,
	StateLeased,
	StateRetainingCandidate,
	StateExamining,
	StateReadOnlyGroup,
	StatePreserved,
	StateReclaiming,
	StateReclaimed,
}

// StateVisitor forces compile-time handling of every declared lane lease state.
// Adding a new state to lane-lease.sm requires adding its method here and
// updating every consumer across drain/ and statepartition/.
type StateVisitor[T any] interface {
	OnFree() T
	OnLeased() T
	OnRetainingCandidate() T
	OnExamining() T
	OnReadOnlyGroup() T
	OnPreserved() T
	OnReclaiming() T
	OnReclaimed() T
}

// Visit dispatches s to the corresponding StateVisitor method.
func Visit[T any](s State, v StateVisitor[T]) (T, error) {
	var zero T
	if v == nil {
		return zero, fmt.Errorf("lanelease: nil StateVisitor")
	}
	switch s {
	case StateFree:
		return v.OnFree(), nil
	case StateLeased:
		return v.OnLeased(), nil
	case StateRetainingCandidate:
		return v.OnRetainingCandidate(), nil
	case StateExamining:
		return v.OnExamining(), nil
	case StateReadOnlyGroup:
		return v.OnReadOnlyGroup(), nil
	case StatePreserved:
		return v.OnPreserved(), nil
	case StateReclaiming:
		return v.OnReclaiming(), nil
	case StateReclaimed:
		return v.OnReclaimed(), nil
	default:
		return zero, fmt.Errorf("lanelease: unknown state %q", s)
	}
}

// StateFromLaneRow maps a lanes table row (retention_state + legacy state +
// lease expiry + read-only group membership) onto the canonical lanelease.State
// vocabulary shared by drain/ and statepartition/.
func StateFromLaneRow(retentionState, legacyState string, hasExpiry, isReadOnlyGroup bool) State {
	if isReadOnlyGroup {
		return StateReadOnlyGroup
	}
	switch State(retentionState) {
	case StateRetainingCandidate:
		return StateRetainingCandidate
	case StateExamining:
		return StateExamining
	case StateReadOnlyGroup:
		return StateReadOnlyGroup
	case StatePreserved:
		return StatePreserved
	case StateReclaiming:
		return StateReclaiming
	case StateReclaimed:
		return StateReclaimed
	case StateLeased:
		if !hasExpiry && legacyState == "leased" {
			return StateExamining
		}
		return StateLeased
	case StateFree, "":
		if legacyState == "leased" {
			if !hasExpiry {
				return StateExamining
			}
			return StateLeased
		}
		return StateFree
	default:
		if legacyState == "leased" {
			if !hasExpiry {
				return StateExamining
			}
			return StateLeased
		}
		return StateFree
	}
}
