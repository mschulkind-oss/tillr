package steps

import (
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr-land/land"
)

type Regeneration = land.Regeneration

type LandObservation struct {
	RunID  string          `json:"run_id"`
	Events []LandLockEvent `json:"events"`
}

type LandLockEvent struct {
	Kind string `json:"kind"`
	AtNS int64  `json:"at_ns"`
}

func (o *LandObservation) HoldNS() (int64, bool) {
	if o == nil || len(o.Events) < 2 {
		return 0, false
	}
	first, last := o.Events[0], o.Events[len(o.Events)-1]
	return last.AtNS - first.AtNS, first.Kind == "acquired" && last.Kind == "released" && last.AtNS >= first.AtNS
}

// LandOutcome is the result of running the land program on a candidate.
//
// ConflictPaths is the lander's `conflict_paths` field, which carries the CONFLICT lines
// git reported rather than a list of bare paths. A conflict-fix run's brief names both the
// paths that can be parsed out of those lines and the lines themselves.
type LandOutcome struct {
	TrunkAfter      string
	RebaseTargetSHA string
	LockObservation *LandObservation
	RedCap          *redcap.Hold
	Result          string
	Reason          string
	ConflictPaths   []string
	// Regeneration is present when the lander needs an exact regenerated commit gated
	// before the landing can be retried.
	Regeneration *Regeneration
	// TrunkBefore is the trunk commit a squash conflict was read against.
	TrunkBefore string
}
