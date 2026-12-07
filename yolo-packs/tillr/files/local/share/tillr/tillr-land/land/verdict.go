package land

import "github.com/mschulkind-oss/tillr-gate/gate"

// The four verdict results design §5.7 and §8.2 give a gate.verdict.
const (
	// VerdictPass is a verdict that ran every planned check and all of them passed.
	VerdictPass = gate.ResultPass
	// VerdictPassInherited is a second passing verdict (design §8.2, OQ-GP7): the
	// candidate's only failing checks also fail on the trunk tip, each recorded in
	// InheritedFailures with its output.
	VerdictPassInherited = gate.ResultPassInherited
	// VerdictFail is a completed negative verdict: a check ran and failed.
	VerdictFail = gate.ResultFail
	// VerdictError is a verdict that could not be completed. §5.7 is explicit that it
	// is "never to be read as a failure of the candidate", which is why land refuses
	// it rather than isolating the candidate on it.
	VerdictError = gate.ResultError
)

// InheritedFailure records one check that failed on both the candidate and the trunk tip,
// with the tip commit and output that acquitted the candidate.
type InheritedFailure = gate.InheritedFailure

// Verdict is the gate.verdict payload: design §5.7's field list, plus §8.2's
// inherited_failures when Result is pass-inherited.
type Verdict = gate.VerdictPayload

// VerdictCheck is one check's outcome as the verdict carries it.
type VerdictCheck = gate.VerdictCheck

// DecodeVerdict reads a gate.verdict record and answers its payload. A record of
// another kind, or one whose payload this utility cannot describe, is malformed input:
// exit 2, no decision, nothing written.
func DecodeVerdict(raw []byte) (Verdict, error) {
	_, v, err := gate.DecodeVerdict(raw)
	if err != nil {
		return Verdict{}, Usagef("%v", err)
	}
	if err := checkVerdict(v); err != nil {
		return Verdict{}, err
	}
	return v, nil
}

// checkVerdict refuses a verdict the evaluation cannot reason about. It checks the
// fields the evaluation reads, not the whole §5.7 list: a verdict that binds the
// candidate and states a result is one land can decide on, and refusing it for a field
// land never reads would make land the arbiter of a shape it does not own.
func checkVerdict(v Verdict) error {
	if v.VerdictID == "" {
		return Usagef("a %s needs a verdict_id", VerdictKind)
	}
	if v.TreeSHA == "" || v.BaseSHA == "" {
		return Usagef("a %s needs a tree_sha and a base_sha: a verdict that binds no tree binds no candidate", VerdictKind)
	}
	switch v.Result {
	case VerdictPass, VerdictPassInherited, VerdictFail, VerdictError:
	default:
		return Usagef("%q is not a verdict result: want one of %s, %s, %s, %s",
			v.Result, VerdictPass, VerdictPassInherited, VerdictFail, VerdictError)
	}
	return nil
}
