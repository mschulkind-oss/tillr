package run

import (
	"context"
	"database/sql"
	"encoding/json"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The three terminal states design §5.6 gives a run, plus the in-flight and
// process-lost status states.
const (
	StateExited        = "exited"
	StateFailedToStart = "failed-to-start"
	StateTimedOut      = "timed-out"
	StatePaused        = "paused"
	StateRunning       = "running"
	StateInterrupted   = "interrupted"
)

// End causes describe the observed termination, separately from the existing state.
// A normal exit includes nonzero exit codes; lease reclamation means the process
// left no terminal record, not that the runner observed its time limit.
const (
	EndSettledIdle    = "settled-idle"
	EndNormalExit     = "normal-exit"
	EndRestart        = "restart"
	EndTimeLimit      = "time-limit"
	EndLeaseReclaimed = "lease-reclaimed"
	EndInterrupted    = "interrupted"
	EndSignal         = "signal"
	EndFailedToStart  = "failed-to-start"
	EndNotRecorded    = "end cause not recorded"
	// EndRepeatingCall is a session the harness itself ended because the model kept
	// repeating one identical tool call (pi's `loop_detected` event). The process exits
	// like any ended run; the cause is what says the run is neither an answer nor a
	// harness failure. The record's RepeatingCall names the call.
	EndRepeatingCall = "repeating-call"
	// EndProviderError is a Pi session whose last assistant turn ended with a provider
	// error (stopReason "error"): the provider refused or failed the model request, so the
	// run has no answer however the process exited. The record's ProviderError carries the
	// provider's message, and the run's exit code is never 0.
	EndProviderError = "provider-error"
	// EndAdapterFault is a session the runner ended because its adapter wrote an
	// adapter-fault record into the run's scratch directory (AdapterFaultFile): the adapter
	// itself failed, and the worker is not at fault. The run ended as an infrastructure
	// failure, and its exit code is never 0.
	EndAdapterFault = "adapter-fault"
	// AdapterFaultFile is the record's name in the run's scratch directory. Any adapter that
	// parks ending calls may write it; the runner reads only this file.
	AdapterFaultFile = "adapter-fault.json"
	// EndStreamSilence is a session the runner ended because the parent output stream
	// (run.log) remained silent past the silence watchdog threshold.
	EndStreamSilence = "stream-silence"
	// EndBudgetExhausted is a session that stopped because it hit its configured wall,
	// turn, or token ceiling.
	EndBudgetExhausted = "budget-exhausted"
)

// LoopDetectedEvent is the stream event pi emits, in `--mode json`, when it ends a
// session whose model kept repeating one identical tool call:
// `{"type":"loop_detected","toolName":…,"args":{…},"streak":n}`.
const LoopDetectedEvent = "loop_detected"

// RepeatingCall is the call a session repeated, as the run record carries it. Args is
// the arguments' JSON with sorted keys and no insignificant whitespace, cut to
// RepeatingCallArgsLimit bytes; ArgsDigest is the SHA-256 of that whole uncut text, so two
// records name the same arguments exactly when their digests match. Streak is the number
// of identical calls in a row that pi reported.
type RepeatingCall struct {
	Tool       string `json:"tool"`
	Args       string `json:"args"`
	ArgsDigest string `json:"args_digest"`
	Streak     int    `json:"streak"`
	Action     string `json:"action,omitempty"`
	Shape      string `json:"shape,omitempty"`
}

// LoopRecovery summarizes in-run loop recoveries pi performed during a session
// (`loop_detected` events with `action: "recovered"`).
type LoopRecovery struct {
	Count        int    `json:"count"`
	Shape        string `json:"shape,omitempty"`
	TokensBefore int64  `json:"tokens_before"`
	TokensAfter  int64  `json:"tokens_after"`
}

// RepeatingCallArgsLimit bounds the arguments a record quotes; the digest covers them all.
const RepeatingCallArgsLimit = 400

// LaneStateLeased is the state of a lane a run holds: the claim writes it with the
// lease, and the release clears it (design §5.6).
const LaneStateLeased = "leased"

// ArtifactRef is one artifact a run produced, as the record carries it.
type ArtifactRef struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// Record is the run.record payload: design §5.6's field list, field for field.
//
// ExitCode is a pointer because "the process ran and exited 0" and "there was no
// process to have a code" are different answers, and a zero value cannot say which.
//
// Backend is the request's backend, carried through unchanged: it is the run's
// provenance, and a record without it is refused for the same reason the request is.
//
// Route is the model id that backend's adapter was handed, copied from the request's
// argv (Request.Route) rather than drawn again: it is what survives when one wire model
// is reached through several client ids, which is the per-run attribution an eval reads
// and the reason day-2's failure criterion 7 counts lost attribution as a failure. A run
// whose argv named no model carries no route key at all, and the runs row holds NULL for
// it — the same answer item_id gives an absence.
//
// ItemID is the request's item_id, carried through unchanged: it is what makes a run
// traceable to the work it was dispatched for (D-UT19). A run dispatched for no item
// carries no item_id key at all rather than an empty string, which would read as an id
// the record failed to fill; the runs row holds NULL for it, the same answer lanes'
// run_id and leased_until give an absence.
//
// Usage is what the run's backend reported it spent, read from the report the backend's
// extractor wrote beside the log. It is a pointer for the same reason ExitCode is: a run
// whose report carries no usage at all is a different answer from one that spent zero,
// and a total must not read "nobody could tell me" as "it was free".
type Record struct {
	RunID   string `json:"run_id"`
	ItemID  string `json:"item_id,omitempty"`
	LaneID  string `json:"lane_id"`
	Backend string `json:"backend"`
	Route   string `json:"route,omitempty"`
	// Harness names the exact harness executable and build identity the adapter ran
	// (for pi: rebuilt path and series key, or installed path and version). Omitted
	// and stored as NULL when the adapter reports none.
	Harness string `json:"harness,omitempty"`
	// Seat, Workflow, and Node record the dispatch provenance from the request.
	// Omitted and stored as NULL when absent or on legacy records.
	Seat     string `json:"seat,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Node     string `json:"node,omitempty"`
	State    string `json:"state"`
	// EndCause is optional on legacy input records. Readers explicitly report its
	// absence rather than inferring it from the less specific state or exit code.
	EndCause string `json:"end_cause,omitempty"`
	// Signal names the signal that ended the process (`SIGKILL`, `SIGSEGV`), whether the
	// runner saw the process die by it or an adapter forwarded it as exit 128 plus the
	// signal number. It is recorded for every signaled exit. end_cause is `signal` only for
	// an external SIGTERM or SIGINT; any other signal (a crash signal, SIGKILL) stays a
	// `normal-exit` that counts against the backend.
	Signal string `json:"signal,omitempty"`
	// StderrTail carries the last lines of the worker's standard error (stream.err) when
	// the process ended with a non-zero exit code, bounded to StderrTailBytes.
	StderrTail string `json:"stderr_tail,omitempty"`
	// Only settled-idle carries these observations. The finish event preserves
	// them, and status reads that same event rather than inferring timestamps.
	SettledAt      string `json:"settled_at,omitempty"`
	HarnessEndedAt string `json:"harness_ended_at,omitempty"`
	// Resumed says this record is a segment of a run that was continued rather than a first
	// execution. It is the terminal record's half of the run.resume event: the event says a
	// resume happened, and this says how the resumed segment ended. It is not a column — the
	// run's row is one row either way, which is the whole point of continuing the same run id
	// — so it travels in the event payload and in the record, and a reader that asks "was this
	// run resumed" answers from the event log rather than from a second runs row.
	Resumed      bool          `json:"resumed,omitempty"`
	ExitCode     *int          `json:"exit_code,omitempty"`
	StartedAt    string        `json:"started_at"`
	FinishedAt   string        `json:"finished_at"`
	EventSeq     int64         `json:"event_seq"`
	ArtifactRefs []ArtifactRef `json:"artifact_refs"`
	Usage        *Usage        `json:"usage,omitempty"`
	SpendStatus  string        `json:"spend_status"`
	SpendNote    string        `json:"spend_note,omitempty"`
	// EndingException states that the adapter, not the harness, ended a session that
	// had already settled: the harness did not exit, and the adapter says what it
	// signalled. The run is still the ordinary exit it reports, judged on its answer;
	// it is neither a failure nor an interruption to replay.
	EndingException string `json:"ending_exception,omitempty"`
	// RepeatingCall names the call of a run that ended for EndRepeatingCall, and is
	// carried only by such a run.
	RepeatingCall *RepeatingCall `json:"repeating_call,omitempty"`
	// ProviderError is the provider's message when the run ended for EndProviderError, and
	// is carried only by such a run.
	ProviderError string `json:"provider_error,omitempty"`
	// AdapterFault is the adapter's fault detail when the run ended for EndAdapterFault,
	// and is carried only by such a run.
	AdapterFault string `json:"adapter_fault,omitempty"`
	// LoopRecovery summarizes in-run loop recoveries pi performed during the session.
	LoopRecovery *LoopRecovery `json:"loop_recovery,omitempty"`
	// ExtensionSet records which Pi extension set (agent dir and content key or held
	// status) the run's adapter selected, when applicable.
	ExtensionSet string `json:"extension_set,omitempty"`
	// StatedEnding is the structured ending record read from the adapter's structured
	// output (never log-tail inference). Nil when the run ended due to an exception.
	StatedEnding *StatedEnding `json:"stated_ending,omitempty"`
	// EndingCallFailed says the run recorded at least one land, obstacle, or no_change call
	// that the harness refused before the run finished. It is set only on a non-paused finish,
	// by Apply, from the run's full event history; a retry that succeeded before the finish
	// still carries it, and the watch reads its stated_ending to tell the two apart.
	EndingCallFailed bool `json:"ending_call_failed,omitempty"`
	// EndingCallFailures is the number of run.ending-call-failed events the run recorded over
	// its full history, counted by Apply on a non-paused finish. The watch rule fires only at
	// two or more (the two-refusal minimum); a single refused call that was corrected does not.
	EndingCallFailures int `json:"ending_call_failures,omitempty"`
	// EndingCallFailures24h is the largest number of those refusals whose ts values fall within
	// one 24-hour span (boundary inclusive), counted by Apply on a non-paused finish. The watch
	// rule fires only at two or more: two refusals within 24 hours of each other, not merely
	// two refusals anywhere in the run's history.
	EndingCallFailures24h int `json:"ending_call_failures_24h,omitempty"`
	// ScoutFallback records that the design-seat adapter guard unlocked parent read and
	// bash after a scout subagent failed or timed out following fallback-chain retry.
	ScoutFallback bool `json:"scout_fallback,omitempty"`
	// Context metrics describe the precomputed bundle staged beside this run, not the
	// backend's usage report. Zero is recorded explicitly by the terminal event.
	ContextBytesInjected int `json:"context_bytes_injected"`
	ContextDeltaCommits  int `json:"context_delta_commits"`
	ContextDeltaBytes    int `json:"context_delta_bytes"`
	ContextCacheHits     int `json:"context_cache_hits"`
	ContextCacheMisses   int `json:"context_cache_misses"`
	ContextCacheSkips    int `json:"context_cache_skips"`
}

// Usage is one run's spend, as its backend reported it. Each field is a pointer because
// each has three readings, and the third is the one a sum must not swallow:
//
//	nil        the backend reported nothing for this field
//	0          the backend reported zero, which is a measurement
//	any other  the backend reported it
//
// Tokens is every token counter the report carries, summed: input, output, cache reads
// and reasoning all count, because a cache read is billed. CostUSD is dollars, and ONLY
// the backends that report a cost fill it — pi does, muse and agy do not, so their runs
// carry nil rather than a zero that would read as a free run.
//
// Tokens and CostUSD are the run's total: the parent's own spend plus every child's known
// spend (see RollChildren). The breakdown is carried beside them, never folded away:
// ParentTokens and ParentCostUSD are the parent's alone, ChildRuns, ChildTokens and
// ChildCostUSD the children's, and ParentReadCalls and ParentSearchBashCalls count the
// parent's own `read` calls and non-check shell calls. Each is nil when unreported.
type Usage struct {
	Details       *UsageDetails `json:"details,omitempty"`
	Tokens        *int64        `json:"tokens,omitempty"`
	CostUSD       *float64      `json:"cost_usd,omitempty"`
	PartialTokens bool          `json:"partial_tokens,omitempty"`
	PartialCost   bool          `json:"partial_cost,omitempty"`

	ParentTokens          *int64   `json:"parent_tokens,omitempty"`
	ParentCostUSD         *float64 `json:"parent_cost_usd,omitempty"`
	ChildRuns             *int     `json:"child_runs,omitempty"`
	ChildTokens           *int64   `json:"child_tokens,omitempty"`
	ChildCostUSD          *float64 `json:"child_cost_usd,omitempty"`
	ParentReadCalls       *int64   `json:"parent_read_calls,omitempty"`
	ParentSearchBashCalls *int64   `json:"parent_search_bash_calls,omitempty"`
}

// rollupEmpty reports a usage block that carries no parent/child breakdown.
func (u *Usage) rollupEmpty() bool {
	return u.ParentTokens == nil && u.ParentCostUSD == nil && u.ChildRuns == nil && u.ChildTokens == nil &&
		u.ChildCostUSD == nil && u.ParentReadCalls == nil && u.ParentSearchBashCalls == nil
}

// empty reports a usage block that measures nothing at all.
func (u *Usage) empty() bool {
	return u.Tokens == nil && u.CostUSD == nil && u.Details == nil && u.ChildRuns == nil &&
		u.ParentReadCalls == nil && u.ParentSearchBashCalls == nil
}

// Apply is run's one record→row mapping: it validates the record, writes the lane and
// run rows, appends run.finish in the same transaction, and answers the record as
// stored. The write face and the seed materializer both call it, so a fixture cannot
// construct a state the write face would reject (lanes §1, OQ-L2).
func Apply(ctx context.Context, tx *store.Tx, env record.Envelope) (record.Envelope, error) {
	var payload Record
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return record.Envelope{}, Usagef("reading the run payload: %v", err)
	}
	if err := checkRecord(payload); err != nil {
		return record.Envelope{}, err
	}
	started, err := time.Parse(time.RFC3339, payload.StartedAt)
	if err != nil {
		return record.Envelope{}, Usagef("started_at %q is not an RFC 3339 timestamp: %v", payload.StartedAt, err)
	}
	finished, err := time.Parse(time.RFC3339, payload.FinishedAt)
	if err != nil {
		return record.Envelope{}, Usagef("finished_at %q is not an RFC 3339 timestamp: %v", payload.FinishedAt, err)
	}
	if payload.ArtifactRefs == nil {
		payload.ArtifactRefs = []ArtifactRef{}
	}
	if payload.Usage != nil && payload.Usage.empty() {
		// A usage block with neither number is not a measurement: it encodes to `{}`,
		// which a reader cannot tell from a report that carried nothing. The absence is
		// spelled by the field being null, so an empty block is refused rather than
		// stored as one.
		return record.Envelope{}, Usagef("a run.record's usage carries neither tokens nor cost: an unreported spend is no usage block at all, not an empty one")
	}
	DescribeSpend(&payload)
	refs, err := json.Marshal(payload.ArtifactRefs)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the artifact refs: %v", err)
	}

	// The lane row is written before the run row: the run's foreign key names it, and
	// the store opens with foreign keys enforced.
	//
	// A run that already settled succeeded keeps that terminal record. A later finish
	// that says otherwise (a second exec of the same run, whose adapter lookup or start
	// now fails) would need succeeded -> failed, an edge the run machine does not declare.
	// Answer with the stored record and write nothing.
	if stored, ok, err := succeededRunRecord(tx.Reader(), payload.RunID, payload.State, payload.ExitCode); err != nil {
		return record.Envelope{}, err
	} else if ok {
		env.Payload = stored
		return env, nil
	}

	// The terminal record is the release (design §5.6): the lane goes free and its lease
	// is cleared in this same transaction, so no reader ever sees a finished run holding
	// a lane. The update is guarded by the lane's run id, so a run that finishes after
	// its lease was reaped cannot free the lane a newer run now holds — the guarded clear
	// is the whole of that rule, and it is why the release is here rather than in the
	// runner.
	leaseID := payload.RunID
	var groupID string
	groupErr := tx.Reader().QueryRow(`SELECT group_id FROM read_only_runs WHERE run_id=?`, payload.RunID).Scan(&groupID)
	if groupErr != nil && groupErr != sql.ErrNoRows {
		return record.Envelope{}, groupErr
	}
	if groupErr == nil {
		if _, err := tx.Exec(`UPDATE read_only_runs SET settled=1 WHERE run_id=?`, payload.RunID); err != nil {
			return record.Envelope{}, err
		}
		var remaining int
		if err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM read_only_runs WHERE group_id=? AND settled=0`, groupID).Scan(&remaining); err != nil {
			return record.Envelope{}, err
		}
		// Only the last member releases the item's lane.
		if remaining == 0 {
			leaseID = groupID
		} else {
			leaseID = ""
		}
	}
	if err := EnsureLaneFree(tx, payload.LaneID); err != nil {
		return record.Envelope{}, Internalf("writing the lane: %v", err)
	}
	_, laneEpoch, _, _, _, err := ReadLaneEpoch(tx.Reader(), payload.LaneID)
	if err != nil {
		return record.Envelope{}, Internalf("reading the lane: %v", err)
	}
	if leaseID != "" {
		if _, err := ReleaseLaneByRun(tx, payload.LaneID, leaseID, false, env.CreatedAt); err != nil {
			return record.Envelope{}, Internalf("writing the lane: %v", err)
		}
	}
	nextMachineState := RunMachineStateForRecord(payload.State, payload.ExitCode)
	var existingMachineState string
	var existingGen int64
	runScanErr := tx.Reader().QueryRow(`SELECT machine_state, generation FROM runs WHERE run_id = ?`, payload.RunID).Scan(&existingMachineState, &existingGen)
	if runScanErr != nil && runScanErr != sql.ErrNoRows {
		return record.Envelope{}, readFailure(runScanErr)
	}
	if runScanErr == sql.ErrNoRows {
		insertMachineState := nextMachineState
		insertGen := int64(1)
		needsTransition := insertMachineState != RunMachineStaged && insertMachineState != RunMachineRunning
		if needsTransition {
			insertMachineState = RunMachineStaged
			insertGen = 0
		}
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, route, harness, seat, workflow, node, state, machine_state, generation, lease_epoch, exit_code, started_at, finished_at, artifact_refs, usage_tokens, usage_cost_usd, end_cause, extension_set,
			                  child_runs, child_tokens, child_cost_usd, parent_read_calls, parent_search_bash_calls, scout_fallback)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			payload.RunID, nullableText(payload.ItemID), payload.LaneID, payload.Backend, nullableText(payload.Route), nullableText(payload.Harness),
			nullableText(payload.Seat), nullableText(payload.Workflow), nullableText(payload.Node), payload.State, insertMachineState, insertGen, laneEpoch,
			exitCodeArg(payload.ExitCode), started.UnixMilli(), finished.UnixMilli(), string(refs),
			usageTokensArg(payload.Usage), usageCostArg(payload.Usage), nullableText(payload.EndCause), nullableText(payload.ExtensionSet),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ChildRuns) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ChildTokens) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ChildCostUSD) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ParentReadCalls) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ParentSearchBashCalls) }),
			boolIntArg(payload.ScoutFallback),
		); err != nil {
			return record.Envelope{}, Internalf("writing the run: %v", err)
		}
		if needsTransition {
			if _, err := TransitionRun(tx, payload.RunID, RunMachineStaged, nextMachineState, 0, env.CreatedAt); err != nil {
				return record.Envelope{}, Internalf("transitioning run %q: %v", payload.RunID, err)
			}
		}
	} else {
		if _, err := tx.Exec(
			`UPDATE runs SET
			   item_id = ?, lane_id = ?, backend = ?,
			   route = ?, harness = ?,
			   seat = ?, workflow = ?, node = ?,
			   state = ?, exit_code = ?,
			   started_at = ?, finished_at = ?,
			   artifact_refs = ?,
			   usage_tokens = ?, usage_cost_usd = ?,
			   end_cause = ?,
			   extension_set = ?,
			   child_runs = ?, child_tokens = ?,
			   child_cost_usd = ?, parent_read_calls = ?,
			   parent_search_bash_calls = ?,
			   scout_fallback = ?
			 WHERE run_id = ?`,
			nullableText(payload.ItemID), payload.LaneID, payload.Backend, nullableText(payload.Route), nullableText(payload.Harness),
			nullableText(payload.Seat), nullableText(payload.Workflow), nullableText(payload.Node), payload.State,
			exitCodeArg(payload.ExitCode), started.UnixMilli(), finished.UnixMilli(), string(refs),
			usageTokensArg(payload.Usage), usageCostArg(payload.Usage), nullableText(payload.EndCause), nullableText(payload.ExtensionSet),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ChildRuns) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ChildTokens) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ChildCostUSD) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ParentReadCalls) }),
			childArg(payload.Usage, func(u *Usage) any { return ptrArg(u.ParentSearchBashCalls) }),
			boolIntArg(payload.ScoutFallback),
			payload.RunID,
		); err != nil {
			return record.Envelope{}, Internalf("writing the run: %v", err)
		}
		if existingMachineState != nextMachineState {
			if _, ok := DeclaredRunMachine().Edge(existingMachineState, nextMachineState); ok {
				if _, err := TransitionRun(tx, payload.RunID, existingMachineState, nextMachineState, existingGen, env.CreatedAt); err != nil {
					return record.Envelope{}, Internalf("transitioning run %q: %v", payload.RunID, err)
				}
			} else if existingMachineState == RunMachineInterrupted || existingMachineState == RunMachineFailed {
				nextGen, err := TransitionRun(tx, payload.RunID, existingMachineState, RunMachineRunning, existingGen, env.CreatedAt)
				if err != nil {
					return record.Envelope{}, Internalf("resuming run %q: %v", payload.RunID, err)
				}
				if nextMachineState != RunMachineRunning {
					if _, err := TransitionRun(tx, payload.RunID, RunMachineRunning, nextMachineState, nextGen, env.CreatedAt); err != nil {
						return record.Envelope{}, Internalf("transitioning run %q: %v", payload.RunID, err)
					}
				}
			} else {
				return record.Envelope{}, Internalf("undeclared run transition %q -> %q for %q", existingMachineState, nextMachineState, payload.RunID)
			}
		}
	}

	if payload.State == StatePaused {
		// A replacement loop may hold this run before another settlement pass.
		// Make the quota wait visible in the same transaction as the paused finish.
		if _, err := tx.Exec(`UPDATE quota_pauses SET state='waiting' WHERE run_id=? AND backend=?`, payload.RunID, payload.Backend); err != nil {
			return record.Envelope{}, Internalf("recording quota pause: %v", err)
		}
	}

	if payload.State != StatePaused {
		rows, err := tx.Query(`SELECT ts FROM events WHERE object_type = 'run' AND object_id = ? AND kind = ? ORDER BY ts, seq`,
			payload.RunID, EndingCallFailedKind)
		if err != nil {
			return record.Envelope{}, Internalf("reading ending-call failures: %v", err)
		}
		var stamps []int64
		for rows.Next() {
			var ts int64
			if err := rows.Scan(&ts); err != nil {
				rows.Close()
				return record.Envelope{}, Internalf("reading ending-call failure time: %v", err)
			}
			stamps = append(stamps, ts)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return record.Envelope{}, Internalf("reading ending-call failures: %v", err)
		}
		payload.EndingCallFailures = len(stamps)
		payload.EndingCallFailed = len(stamps) > 0
		payload.EndingCallFailures24h = endingCallFailuresWithin24h(stamps)
	}
	// The usage event is appended first, so the row's event_seq still names the event
	// that last wrote it: Apply's finish event is the final write.
	var recorded bool
	if payload.Backend != "command" && payload.State != StatePaused {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_type='run' AND object_id=? AND kind=?)`, payload.RunID, UsageKind).Scan(&recorded); err != nil {
			return record.Envelope{}, err
		}
	}
	if payload.Backend != "command" && payload.State != StatePaused && !recorded {
		body, err := json.Marshal(UsageObservation{RunID: payload.RunID, Backend: payload.Backend, Usage: payload.Usage, Error: payload.SpendNote})
		if err != nil {
			return record.Envelope{}, Internalf("encoding the usage note for %q: %v", payload.RunID, err)
		}
		if _, err := tx.Append(event.Event{
			Kind:       UsageKind,
			ObjectType: "run",
			ObjectID:   &payload.RunID,
			Payload:    body,
			At:         env.CreatedAt,
		}); err != nil {
			return record.Envelope{}, Internalf("appending the %s event: %v", UsageKind, err)
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the finish event: %v", err)
	}
	seq, err := tx.Append(event.Event{
		Kind:       FinishKind,
		ObjectType: "run",
		ObjectID:   &payload.RunID,
		Payload:    body,
		At:         env.CreatedAt,
	})
	if err != nil {
		return record.Envelope{}, Internalf("appending the %s event: %v", FinishKind, err)
	}
	// The row records the sequence of the event that last wrote it, so a reader answers
	// the record's event_seq from the row rather than by reading the log.
	payload.EventSeq = seq
	if _, err := tx.Exec(`UPDATE runs SET event_seq = ? WHERE run_id = ?`, seq, payload.RunID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	stored, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the stored record: %v", err)
	}
	env.Payload = stored
	return env, nil
}

// checkRecord refuses a record the tables cannot describe. It is the validation the
// seed path shares with the write face, which is what makes a fixture unable to
// construct a state the face would reject.
func checkRecord(payload Record) error {
	if payload.RunID == "" {
		return Usagef("a run.record needs a run_id")
	}
	if payload.LaneID == "" {
		return Usagef("a run.record needs a lane_id")
	}
	if payload.Backend == "" {
		return Usagef("a run.record needs a backend: the adapter program that produced the run")
	}
	switch payload.EndCause {
	case "", EndNotRecorded, EndNormalExit, EndTimeLimit, EndLeaseReclaimed, EndSignal, EndFailedToStart, EndRestart, EndSettledIdle, EndRepeatingCall, EndProviderError, EndAdapterFault, EndStreamSilence, EndBudgetExhausted:
	default:
		return Usagef("%q is not a run end cause", payload.EndCause)
	}
	if payload.EndCause == EndSettledIdle {
		if payload.State != StateExited {
			return Usagef("settled-idle requires an exited run")
		}
		for _, field := range []struct{ name, value string }{{"settled_at", payload.SettledAt}, {"harness_ended_at", payload.HarnessEndedAt}} {
			if _, err := time.Parse(time.RFC3339Nano, field.value); err != nil {
				return Usagef("settled-idle needs a valid %s: %v", field.name, err)
			}
		}
	} else if payload.SettledAt != "" || payload.HarnessEndedAt != "" {
		return Usagef("settlement observations require settled-idle")
	}
	if payload.EndCause == EndRepeatingCall && (payload.State != StateExited || payload.RepeatingCall == nil || (payload.RepeatingCall.Tool == "" && payload.RepeatingCall.Shape != "no-tool")) {
		return Usagef("repeating-call requires an exited run that names the repeated call")
	}
	if payload.EndCause != EndRepeatingCall && payload.RepeatingCall != nil {
		return Usagef("a repeating_call requires the repeating-call end cause")
	}
	if payload.EndCause == EndProviderError && (payload.State != StateExited || payload.ProviderError == "") {
		return Usagef("provider-error requires an exited run that carries the provider's message")
	}
	if payload.EndCause != EndProviderError && payload.ProviderError != "" {
		return Usagef("a provider_error requires the provider-error end cause")
	}
	if payload.EndCause != EndAdapterFault && payload.AdapterFault != "" {
		return Usagef("an adapter_fault requires the adapter-fault end cause")
	}
	if payload.LoopRecovery != nil && payload.LoopRecovery.Count <= 0 {
		return Usagef("a loop_recovery requires a positive count")
	}
	if payload.EndingException != "" && payload.State != StateExited {
		return Usagef("an ending_exception requires an exited run")
	}
	switch payload.State {
	case StateExited:
		if payload.ExitCode == nil {
			return Usagef("a run.record in state %q needs an exit_code: the process ran", StateExited)
		}
	case StateFailedToStart, StateTimedOut, StatePaused:
		if payload.ExitCode != nil {
			return Usagef("a run.record in state %q carries no exit_code: there was no exit to record", payload.State)
		}
	default:
		return Usagef("%q is not a run state: want one of %s, %s, %s",
			payload.State, StateExited, StateFailedToStart, StateTimedOut)
	}
	return nil
}

// exitCodeArg answers the exit code as a nullable column value.
func exitCodeArg(code *int) any {
	if code == nil {
		return nil
	}
	return *code
}

// nullableText answers a record's optional text as a column value: a run dispatched for
// no item and a run whose argv named no model both have nothing to name, and NULL says
// so where an empty string would look like a value the record failed to fill.
func nullableText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// usageTokensArg and usageCostArg answer the spend as nullable column values, so a
// store keeps the same three readings the record does: NULL is "not reported", 0 is a
// reported zero.
func usageTokensArg(usage *Usage) any {
	if usage == nil || usage.Tokens == nil {
		return nil
	}
	return *usage.Tokens
}

// childArg answers one rollup column of a possibly absent usage block as a nullable value.
func childArg(usage *Usage, get func(*Usage) any) any {
	if usage == nil {
		return nil
	}
	return get(usage)
}

// ptrArg dereferences a measurement, keeping nil as NULL.
func ptrArg[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolIntArg(v bool) any {
	if !v {
		return nil
	}
	return 1
}

func usageCostArg(usage *Usage) any {
	if usage == nil || usage.CostUSD == nil {
		return nil
	}
	return *usage.CostUSD
}

var signalNames = map[syscall.Signal]string{
	syscall.SIGHUP: "SIGHUP", syscall.SIGINT: "SIGINT", syscall.SIGQUIT: "SIGQUIT",
	syscall.SIGILL: "SIGILL", syscall.SIGTRAP: "SIGTRAP", syscall.SIGABRT: "SIGABRT",
	syscall.SIGBUS: "SIGBUS", syscall.SIGFPE: "SIGFPE", syscall.SIGKILL: "SIGKILL",
	syscall.SIGUSR1: "SIGUSR1", syscall.SIGSEGV: "SIGSEGV", syscall.SIGUSR2: "SIGUSR2",
	syscall.SIGPIPE: "SIGPIPE", syscall.SIGALRM: "SIGALRM", syscall.SIGTERM: "SIGTERM",
	syscall.SIGSYS: "SIGSYS",
}

// SignalName is the conventional name of sig, or "" for one this package does not name.
func SignalName(sig syscall.Signal) string { return signalNames[sig] }

// succeededRunRecord answers a finish that would move a run already settled succeeded
// to another state. The run machine declares no succeeded -> failed edge, and a second
// exec of a finished run must not fault the item. When the run's row is succeeded and the
// incoming finish does not also say succeeded, it returns the stored finish record and
// true, so Apply writes nothing.
func succeededRunRecord(r *store.Reader, runID, state string, exitCode *int) ([]byte, bool, error) {
	var machineState string
	err := r.QueryRow(`SELECT machine_state FROM runs WHERE run_id = ?`, runID).Scan(&machineState)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, readFailure(err)
	}
	if machineState != RunMachineSucceeded || RunMachineStateForRecord(state, exitCode) == RunMachineSucceeded {
		return nil, false, nil
	}
	var stored []byte
	err = r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, FinishKind, runID).Scan(&stored)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, readFailure(err)
	}
	return stored, true, nil
}

// endingCallWindowMillis is the 24-hour span within which two refused ending calls count
// together for the run-ending-call-failed alert (D-ECF2).
const endingCallWindowMillis = int64(24 * time.Hour / time.Millisecond)

// endingCallFailuresWithin24h returns the largest number of refusal timestamps (Unix
// milliseconds, sorted ascending) that fall within one 24-hour span, boundary inclusive.
func endingCallFailuresWithin24h(stamps []int64) int {
	best, j := 0, 0
	for i := range stamps {
		if j < i {
			j = i
		}
		for j+1 < len(stamps) && stamps[j+1]-stamps[i] <= endingCallWindowMillis {
			j++
		}
		if n := j - i + 1; n > best {
			best = n
		}
	}
	return best
}
