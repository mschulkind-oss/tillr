package holdrules

// FactKind is what ends a fault, declared per reason (design §5.4): the named check is
// green at a commit containing the named commit, the named item has landed, or nothing
// is known when the fault is raised and the design seat diagnoses it.
type FactKind string

// The three clearing-fact kinds.
const (
	CheckAndCommit FactKind = "check-and-commit"
	ItemLanded     FactKind = "item"
	NoFact         FactKind = "none"
)

// checkAndCommit and itemKind list the reasons whose clearing fact is not "none".
// Every other reason in Rules declares none: its cause is not known when raised.
var checkAndCommit = map[string]bool{
	"gate-failed": true, "red-cap": true, "trunk-broken": true, "trunk-unproved": true, "obstacle-trunk": true,
}
var itemKind = map[string]bool{"tooling-defect": true, "obstacle-tooling": true}

// ClearingFacts maps every reason in Rules to its declared kind.
var ClearingFacts = func() map[string]FactKind {
	m := make(map[string]FactKind, len(Rules))
	for reason := range Rules {
		switch {
		case checkAndCommit[reason]:
			m[reason] = CheckAndCommit
		case itemKind[reason]:
			m[reason] = ItemLanded
		default:
			m[reason] = NoFact
		}
	}
	return m
}()

// ClearingFactFor resolves a recorded reason (with any detail suffix) to its kind. An
// unrecognized reason declares none.
func ClearingFactFor(reason string) FactKind {
	for known := range Rules {
		if reason == known {
			return ClearingFacts[known]
		}
	}
	for known, kind := range ClearingFacts {
		if len(reason) > len(known)+1 && reason[:len(known)+1] == known+":" {
			return kind
		}
	}
	return NoFact
}
