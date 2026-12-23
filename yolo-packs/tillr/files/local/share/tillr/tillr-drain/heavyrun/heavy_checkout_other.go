//go:build !linux

package heavyrun

// checkoutHolders cannot attribute processes by owner token or working directory off
// Linux, so it reports none; the supervisor-liveness check remains the only confirmation
// there.
func checkoutHolders(HeavyCleanupMarker) ([]int, error) { return nil, nil }
