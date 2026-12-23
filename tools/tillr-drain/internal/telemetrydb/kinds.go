package telemetrydb

import "sort"

// Tier-2 kinds: the twelve D-TS6 sample kinds that live in telemetry.db. Every
// production writer of these kinds goes through AppendSample or a typed wrapper
// rooted there. Tier-1 domain-state kinds (drain.backend-probe, drain.ci-probe-*,
// drain.live-env-*, drain.heavy-progress) stay on state.db and are not listed here.
var tier2Kinds = map[string]struct{}{
	"drain.process-cpu":       {},
	"drain.system-cpu":        {},
	"drain.read-face-timing":  {},
	"drain.lane-cpu":          {},
	"drain.loop-pass":         {},
	"drain.fast-gate-timing":  {},
	"drain.capacity":          {},
	"drain.cgroup-pids":       {},
	"drain.tmp-usage":         {},
	"drain.slot-idle":         {},
	"drain.slot-idle-cleared": {},
	"drain.store-busy":        {},
}

// IsTier2Kind reports whether kind is one of the D-TS6 Tier-2 sample kinds.
func IsTier2Kind(kind string) bool {
	_, ok := tier2Kinds[kind]
	return ok
}

// Tier2Kinds returns the D-TS6 Tier-2 kinds in sorted order.
func Tier2Kinds() []string {
	out := make([]string, 0, len(tier2Kinds))
	for kind := range tier2Kinds {
		out = append(out, kind)
	}
	sort.Strings(out)
	return out
}
