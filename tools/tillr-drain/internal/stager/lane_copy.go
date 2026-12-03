package stager

import (
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
)

// laneCopyClearedKind records a lane staging reset although it held a commit neither the
// base nor trunk contains, because a run pin (refs/tillr/runs/<run_id>) already retains that
// commit or a recorded landing names it as the landed head. Its object is the lane, and its payload is laneCopyCleared.
const LaneCopyClearedKind = "drain.lane-copy-cleared"

func init() {
	if err := event.Register(LaneCopyClearedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// laneCopyCleared is drain.lane-copy-cleared's payload. Landed says whether a recorded landing
// (a land.landing event whose result is "landed") names the commit or one of the retaining
// runs, and RunID is that run, else the first retaining one: a landed copy's change is on the
// trunk under its squash commit, and an unlanded one stays with its item, which restages it
// from the pin.
type LaneCopyCleared struct {
	LaneID     string   `json:"lane_id"`
	SHA        string   `json:"sha"`
	Refs       []string `json:"refs"`
	Landed     bool     `json:"landed"`
	Closed     bool     `json:"closed,omitempty"`
	Superseded bool     `json:"superseded,omitempty"`
	ItemID     string   `json:"item_id,omitempty"`
	RunID      string   `json:"run_id,omitempty"`
	Reauthored bool     `json:"reauthored,omitempty"`
	// PreservedRef is the refs/tillr/preserved ref kept for a cleared tip that no recorded
	// candidate contains, so the reset names where the only copy of the work went.
	PreservedRef string `json:"preserved_ref,omitempty"`
}
