package escalation

import (
	"slices"

	tillrescalation "github.com/mschulkind-oss/tillr/escalation"
)

// LadderPath returns the rungs an escalation walks, in order, from a compiled
// [ladder]. An obstacle kind listed in direct_to_owner goes straight to owner.
// Any other escalation skips optional rungs that are not active and always ends
// at owner, even if the compiled ladder somehow omitted it.
func LadderPath(ladder tillrescalation.CompiledLadder, obstacleKind string, active map[string]bool) []string {
	if obstacleKind != "" && slices.Contains(ladder.DirectToOwner, obstacleKind) {
		return []string{Owner}
	}
	path := make([]string, 0, len(ladder.Rungs)+1)
	for _, rung := range ladder.Rungs {
		if slices.Contains(ladder.OptionalRungs, rung) && !active[rung] {
			continue
		}
		path = append(path, rung)
	}
	if len(path) == 0 || path[len(path)-1] != Owner {
		path = append(path, Owner)
	}
	return path
}
