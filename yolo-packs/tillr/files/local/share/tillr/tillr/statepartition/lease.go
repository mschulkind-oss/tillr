package statepartition

import "fmt"

// LeaseState identifies a lane lease state in the lane-lease lifecycle.
type LeaseState string

const (
	LeaseStateFree               LeaseState = "free"
	LeaseStateLeased             LeaseState = "leased"
	LeaseStateRetainingCandidate LeaseState = "retaining-candidate"
	LeaseStateExamining          LeaseState = "examining"
	LeaseStateReadOnlyGroup      LeaseState = "read-only-group"
	LeaseStatePreserved          LeaseState = "preserved"
	LeaseStateReclaiming         LeaseState = "reclaiming"
	LeaseStateReclaimed          LeaseState = "reclaimed"
)

// Valid reports whether s is a declared lane lease state.
func (s LeaseState) Valid() bool {
	switch s {
	case LeaseStateFree, LeaseStateLeased, LeaseStateRetainingCandidate, LeaseStateExamining, LeaseStateReadOnlyGroup, LeaseStatePreserved, LeaseStateReclaiming, LeaseStateReclaimed:
		return true
	default:
		return false
	}
}

// LeaseStateVisitor forces compile-time handling of every declared lane lease state.
type LeaseStateVisitor[T any] interface {
	OnFree() T
	OnLeased() T
	OnRetainingCandidate() T
	OnExamining() T
	OnReadOnlyGroup() T
	OnPreserved() T
	OnReclaiming() T
	OnReclaimed() T
}

// VisitLeaseState dispatches s to the corresponding LeaseStateVisitor method.
func VisitLeaseState[T any](s LeaseState, v LeaseStateVisitor[T]) (T, error) {
	var zero T
	if v == nil {
		return zero, fmt.Errorf("statepartition: nil LeaseStateVisitor")
	}
	switch s {
	case LeaseStateFree:
		return v.OnFree(), nil
	case LeaseStateLeased:
		return v.OnLeased(), nil
	case LeaseStateRetainingCandidate:
		return v.OnRetainingCandidate(), nil
	case LeaseStateExamining:
		return v.OnExamining(), nil
	case LeaseStateReadOnlyGroup:
		return v.OnReadOnlyGroup(), nil
	case LeaseStatePreserved:
		return v.OnPreserved(), nil
	case LeaseStateReclaiming:
		return v.OnReclaiming(), nil
	case LeaseStateReclaimed:
		return v.OnReclaimed(), nil
	default:
		return zero, fmt.Errorf("statepartition: unknown lease state %q", s)
	}
}

// LeaseStateFromLaneRow maps a lanes table row (retention_state + legacy state +
// lease expiry + read-only group membership) onto the canonical LeaseState vocabulary.
func LeaseStateFromLaneRow(retentionState, legacyState string, hasExpiry, isReadOnlyGroup bool) LeaseState {
	if isReadOnlyGroup {
		return LeaseStateReadOnlyGroup
	}
	switch LeaseState(retentionState) {
	case LeaseStateRetainingCandidate:
		return LeaseStateRetainingCandidate
	case LeaseStateExamining:
		return LeaseStateExamining
	case LeaseStateReadOnlyGroup:
		return LeaseStateReadOnlyGroup
	case LeaseStatePreserved:
		return LeaseStatePreserved
	case LeaseStateReclaiming:
		return LeaseStateReclaiming
	case LeaseStateReclaimed:
		return LeaseStateReclaimed
	case LeaseStateLeased:
		if !hasExpiry && legacyState == "leased" {
			return LeaseStateExamining
		}
		return LeaseStateLeased
	case LeaseStateFree, "":
		if legacyState == "leased" {
			if !hasExpiry {
				return LeaseStateExamining
			}
			return LeaseStateLeased
		}
		return LeaseStateFree
	default:
		if legacyState == "leased" {
			if !hasExpiry {
				return LeaseStateExamining
			}
			return LeaseStateLeased
		}
		return LeaseStateFree
	}
}
