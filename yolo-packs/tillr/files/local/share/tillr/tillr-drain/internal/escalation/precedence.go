package escalation

// Signal names one escalation signal that can hold on a refusal
// (shortening-verify-rounds D-VRS3).
type Signal int

const (
	// SignalNone means no escalation signal holds.
	SignalNone Signal = iota
	// SignalC is a post-settlement reading (distinct failing causes or
	// non-converging refusals).
	SignalC
	// SignalA is a repeated unfixed criterion.
	SignalA
	// SignalB is a first candidate over the size limit (S1).
	SignalB
)

// Precedence returns the one signal that selects the next seat when several
// hold on the same refusal: Signal B, then Signal A, then Signal C. Only the
// returned signal routes; the rest are not double-routed.
func Precedence(b, a, c bool) Signal {
	switch {
	case b:
		return SignalB
	case a:
		return SignalA
	case c:
		return SignalC
	}
	return SignalNone
}
