// Package run is the run utility's contract: its tables, its event kinds and its one
// record→row mapping. It is a package rather than part of main because a main package
// cannot be imported, and a materializer registered only from main would be
// unreachable from any test process — which is the whole of OQ-L2's one-mapping claim.
package run

import (
	_ "github.com/mschulkind-oss/tillr-run/schema"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// The record and event kinds this utility owns.
const (
	// RequestKind is the input record exec consumes.
	RequestKind = "run.request"
	// RecordKind is the terminal record exec emits and the seed materializer consumes.
	RecordKind = "run.record"
	// AllocateKind is the event appended in the transaction that allocates the lane and
	// records the run's start: the claim, and the record of the lease it took.
	AllocateKind = "run.allocate"
	// FinishKind is the event appended in the transaction that writes the terminal
	// state.
	FinishKind = "run.finish"
	// UsageKind records the first non-paused finish's usage for an attributable run.
	// Later continuations refresh the run row, not the initial accounting event.
	UsageKind = "run.usage"
	// CopiedUsageKind preserves the old tokens, cost, source run and operator reason
	// when a correction removes usage copied from an earlier run.
	CopiedUsageKind = "run.usage.copied"
	// ReleaseKind is the event a lane release appends, and the record `run release`
	// answers with: a lane freed, by its run finishing (no event of its own) or by the
	// reaper and the operator (this one), and the reason recorded either way.
	ReleaseKind = "run.release"
	// ResumeKind is the event one resume appends to the run it continues. A resume is one
	// attempt continued, not a second attempt: the run id is unchanged, so the store gains a
	// span on the same run and never a second runs row.
	ResumeKind = "run.resume"
	// ModelTimeoutKind is the event appended whenever a worker's model request ends in a
	// request timeout or body timeout, naming the run, the error and the cumulative count.
	ModelTimeoutKind = "run.model-timeout"
	// AdapterFaultKind is the event appended once when a run's adapter writes its fault
	// record and the runner ends the run for it. It carries the record's fields.
	AdapterFaultKind = "run.adapter-fault"
	// RepromptKind is the event appended whenever a worker is re-prompted to end
	// (e.g. "You ended without calling land or obstacle"), naming the run and count.
	RepromptKind = "run.reprompt"
	// EndingCallFailedKind is the event appended whenever a land or obstacle call in a
	// run returns an error other than a gate answer ("ANSWER: ..."), naming the run, the tool, and
	// the error's first line.
	EndingCallFailedKind = "run.ending-call-failed"
	OfferCheckKind       = "run.offer-check"
	SideDutyFailedKind   = "run.side-duty-failed"
	SideDutyClearedKind  = "run.side-duty-cleared"
	// ToolCallStallKind is the event appended when the runner's harness-agnostic
	// stream detector stops a worker stuck in a repeated or cyclic tool-call loop.
	ToolCallStallKind = "run.tool-call-stall"
	// WorkerStartedKind is the event appended once a worker process has started cleanly
	// on its lane. It names the run that held the lane straight before this one, when the
	// hand-off was clean, so a drain refusal about the previous run can clear.
	WorkerStartedKind = "run.worker-started"
)

// workerStarted is the run.worker-started payload. EndedRunID is absent when the lane had no
// clean predecessor.
type workerStarted struct {
	RunID      string `json:"run_id"`
	ItemID     string `json:"item_id,omitempty"`
	LaneID     string `json:"lane_id"`
	EndedRunID string `json:"ended_run_id,omitempty"`
}

// Utility is the producer name every record this utility emits carries.
const Utility = "run"

// Version is this utility's producer version. The version set is released together
// (design §11), so this moves with the set rather than on its own.
const Version = "0.1.0"

// Run's tables and columns are registered by the leaf schema package, which this package
// links so every process that links run has them.
//
// init registers run's event kinds and its one record→row mapping.
//
// run.record is registered as an event kind as well as a record kind because
// store.Seed appends a record's event through event.Append, which refuses an
// unregistered kind: without it the seed path fails with `kind "run.record" is not
// registered`. run.request is deliberately NOT registered: it is an input record kind,
// never an event, and registering it would claim a state transition that does not
// exist.
// UsageObservation captures what was measured at finish. Nil usage or a nil
// measurement means unknown, not zero. The runs projection carries current totals.
type UsageObservation struct {
	RunID   string `json:"run_id"`
	Backend string `json:"backend"`
	Usage   *Usage `json:"usage"`
	Error   string `json:"error,omitempty"`
}

func init() {
	for _, kind := range []string{RecordKind, AllocateKind, FinishKind, UsageKind, CopiedUsageKind, ReleaseKind, ResumeKind, PauseRequestKind, ModelTimeoutKind, AdapterFaultKind, RepromptKind, EndingCallFailedKind, OfferCheckKind, SideDutyFailedKind, SideDutyClearedKind, ToolCallStallKind, WorkerStartedKind, ActivityKind, "run.progress", "run.child-session", "run.children-recorded", "run.observation-error"} {
		if err := event.Register(kind, "run"); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterMaterializer(RecordKind, "run", Apply); err != nil {
		panic(err)
	}
}
