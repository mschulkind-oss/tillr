package heavyrun

import "context"

type heavyDisablingKey struct{}

// WithHeavyDisabling marks a context as the trunk proof's: a test that fails there is
// disabled at once and the rest of the suite decides the check. No other run (a lane
// gate, a repair candidate's check, a mechanic's run) carries it.
func WithHeavyDisabling(ctx context.Context) context.Context {
	return context.WithValue(ctx, heavyDisablingKey{}, true)
}

// HeavyDisabling reports whether ctx is the trunk proof's.
func HeavyDisabling(ctx context.Context) bool {
	on, _ := ctx.Value(heavyDisablingKey{}).(bool)
	return on
}
