package stager

import (
	"errors"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
)

const CandidateLaneKind = "drain.candidate-lane"

const CandidateReleaseStartedKind = "drain.candidate-release-started"

const CandidateAssignedKind = "drain.candidate-assigned"

const CandidateStagedKind = "drain.candidate-staged"

const WorkflowReleasedKind = "drain.workflow-released"

// laneKeptKind records a lane kept for a finished candidate instead of released:
// its object is the lane, and its payload is laneKept.
const LaneKeptKind = "drain.lane-kept"

type LaneKept struct {
	LaneID string `json:"lane_id"`
	ItemID string `json:"item_id"`
	RunID  string `json:"run_id"`
	Reason string `json:"reason"`
}

// The stage-local fence is separate from the whole-item fence. Workflow
// artifacts and reports already live in immutable run directories, not here.
type HeldLaneStage struct {
	SourceLane string          `json:"source_lane"`
	NodeFence  string          `json:"node_fence"`
	NodeBase   string          `json:"node_base"`
	Fork       *HeldForkInputs `json:"fork,omitempty"`
}

func init() {
	for _, kind := range []string{CandidateReleaseStartedKind, CandidateLaneKind, CandidateAssignedKind, CandidateStagedKind, LaneKeptKind, WorkflowReleasedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

var ErrCandidateLaneReleased = errors.New("candidate lane released during gate-failure replay")

var ErrTrunkAcquittedHeld = errors.New("candidate held behind trunk fixer")

// retiredHeadKeep keeps a lane whose HEAD is the loop's own document-retirement commit.
// That commit is recorded but not pinned: the pin and a restaging carry the worker head
// only, so releasing the lane would discard the retirement and leave the retry a
// candidate-record mismatch. Kept, the retry examines the lane in place and gates the
// retired head (TestRestartGatesAndLandsTheRetiredHead).
const RetiredHeadKeep = "lane holds the loop's retirement commit; the retry gates it in place"
