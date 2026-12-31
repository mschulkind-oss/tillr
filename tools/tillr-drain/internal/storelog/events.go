package storelog

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/patchmoves"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// BoundaryCheckKind is one closed boundary bracket: what it covered and whether
	// anything moved outside its targets.
	BoundaryCheckKind = "boundary.check"
	// GateStartedKind records that the drain started a candidate's gate.
	GateStartedKind = "gate.started"
	// GateStoppedKind records that a started gate ended without a gate.verdict
	// because the drain stopped it (trunk conflict, loop stop, cancelled revert)
	// or the gate subprocess exited before producing a verdict.
	GateStoppedKind = "gate.stopped"
	// GatePlanKind is the drain's event for the plan the gate computed for a candidate.
	// It is the drain's own kind: tillr-gate owns the record kind "gate.plan", and a
	// binary that links both must not register one name twice.
	GatePlanKind = "drain.gate-plan"
	// GateVerdictKind is the drain's event for the verdict the gate answered for it.
	GateVerdictKind = "drain.gate-verdict"
	// LegacyGatePlanKind and LegacyGateVerdictKind are the names the drain wrote these
	// events under before it took kinds of its own. Rows under them stay in every store,
	// so every reader of GatePlanKind or GateVerdictKind reads these too. The drain
	// registers neither: the gate owns them as record kinds.
	LegacyGatePlanKind    = "gate.plan"
	LegacyGateVerdictKind = "gate.verdict"
	// RefusalKind is the loop's record of a candidate refused before the gate judged it.
	RefusalKind = "drain.refusal"
	// FixerAttachedKind retains a new red tip attached to an unresolved repair.
	FixerAttachedKind = "drain.fixer-attached"
	// FixerLogsKind records the failing checks' log or triage paths for a trunk fixer
	// or updated profile paths for a slow-check maintenance item.
	FixerLogsKind = "drain.fixer-logs"
	// TrunkFailureLinkedKind records a trunk proof failure linked to an open item
	// whose title or words already name that check's test as the thing it fixes,
	// instead of filing a duplicate trunk fixer.
	TrunkFailureLinkedKind = "drain.trunk-failure-linked"
	// HeavyFaultKind records an attempt that faulted before the tip had a verdict.
	HeavyFaultKind = "drain.heavy-fault"
	// FastGateTimingKind records one measured ordinary fast-gate invocation.
	FastGateTimingKind = "drain.fast-gate-timing"
	// ReadFaceTimingKind records one measured read-face subprocess invocation.
	ReadFaceTimingKind = "drain.read-face-timing"
	// CandidateGatedKind records the successful handoff from gate to landing.
	CandidateGatedKind = "drain.gated"
	// CandidateRegateKind records an operator's authorization to gate a refused
	// candidate's same head again without a worker run.
	CandidateRegateKind = "drain.candidate-regate"
	// ReadyStepHeldKind records a transition into or between pass-over holds for a
	// ready workflow step.
	ReadyStepHeldKind = "drain.ready-step-held"
	// LiveRunKind records one executed live-run check on a landed commit or tip.
	LiveRunKind = "drain.live-run"
	// LiveEnvErrorKind records a live environment readiness/probe error transition.
	LiveEnvErrorKind = "drain.live-env-error"
	// LiveEnvOKKind records a live environment readiness recovery transition.
	LiveEnvOKKind = "drain.live-env-ok"
	// ConditionProbeFailedKind records a declared condition probe failing with exit >= 2,
	// spawn error, or timeout (D-OC4).
	ConditionProbeFailedKind = "drain.condition-probe-failed"
	// FailureObservedKind records a classified failed-run observation.
	FailureObservedKind = "drain.failure-observed"
	// DiagnosisTicketOpenedKind records opening a fingerprint diagnosis ticket.
	DiagnosisTicketOpenedKind = "drain.diagnosis-ticket-opened"
	// DiagnosisTicketUpdatedKind records an update to a diagnosis ticket.
	DiagnosisTicketUpdatedKind = "drain.diagnosis-ticket-updated"
	// DiagnosisTicketClosedKind records closing a diagnosis ticket once cleared.
	DiagnosisTicketClosedKind = "drain.diagnosis-ticket-closed"
	// ToolingObstacleAnsweredByMethodKind records an unseen OBSTACLE: tooling answered
	// in place by a recorded working method instead of filing a defect hold.
	ToolingObstacleAnsweredByMethodKind = "drain.tooling-obstacle-answered-by-method"
	// WorkingMethodFailedKind records an informed worker still hitting OBSTACLE: tooling
	// after receiving a recorded working method.
	WorkingMethodFailedKind = "drain.working-method-failed"
	// WorkingMethodRetiredKind records a working method transitioning to retired.
	WorkingMethodRetiredKind = "drain.working-method-retired"
	// WorkingMethodsOverBudgetKind records that selected working methods exceeded the
	// 2048-byte brief budget and were summarized to one-line index bullets.
	WorkingMethodsOverBudgetKind = "drain.working-methods-over-budget"
)

const (
	// BoundaryScopeRun is one run's bracket.
	BoundaryScopeRun = "run"
	// BoundaryScopeResume is one resume's bracket.
	BoundaryScopeResume = "resume"
)

const (
	GatePlanRecord    = "gate.plan.json"
	GateVerdictRecord = "gate.verdict.json"
)

const (
	GateRecordRead   = "read"
	GateRecordAbsent = "absent"
)

// MaxBoundaryObservations bounds how many observations one boundary.check names.
const MaxBoundaryObservations = 20

const (
	gateStallHeldKind      = "drain.gate-stall"
	stopGateHarnessError   = "gate-harness-error"
	reasonGateStalled      = "gate-stalled"
	refusalStaging         = "staging"
	refusalTrunkAlreadyRed = "trunk-already-red"
)

// GateVerdictKinds are the names a gate verdict event carries in the store: the drain's
// own kind and the historical one.
var GateVerdictKinds = []string{GateVerdictKind, LegacyGateVerdictKind}

// IsGateVerdictKind reports whether kind names a gate verdict event under either name.
func IsGateVerdictKind(kind string) bool {
	return kind == GateVerdictKind || kind == LegacyGateVerdictKind
}

func init() {
	for _, kind := range []string{
		BoundaryCheckKind,
		GateStartedKind,
		GateStoppedKind,
		GatePlanKind,
		GateVerdictKind,
		RefusalKind,
		FixerAttachedKind,
		FixerLogsKind,
		TrunkFailureLinkedKind,
		HeavyFaultKind,
		FastGateTimingKind,
		ReadFaceTimingKind,
		CandidateRegateKind,
		ReadyStepHeldKind,
		LiveRunKind,
		LiveEnvErrorKind,
		LiveEnvOKKind,
		ConditionProbeFailedKind,
		FailureObservedKind,
		DiagnosisTicketOpenedKind,
		DiagnosisTicketUpdatedKind,
		DiagnosisTicketClosedKind,
		ToolingObstacleAnsweredByMethodKind,
		WorkingMethodFailedKind,
		WorkingMethodRetiredKind,
		WorkingMethodsOverBudgetKind,
	} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// RunRef is one run's place in a judgment: the three ids a reader correlates on.
type RunRef struct {
	RunID  string `json:"run_id"`
	ItemID string `json:"item_id"`
	LaneID string `json:"lane_id"`
}

// BoundaryViolation is one difference a bracket found, in the design's first_violation shape.
type BoundaryViolation struct {
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
	Detail string `json:"detail"`
}

// BoundaryCheckPayload is the boundary.check payload.
type BoundaryCheckPayload struct {
	TickID         string              `json:"tick_id"`
	Scope          string              `json:"scope"`
	Clean          bool                `json:"clean"`
	Targets        []string            `json:"targets"`
	Runs           []RunRef            `json:"runs"`
	Violations     int                 `json:"violations"`
	FirstViolation *BoundaryViolation  `json:"first_violation,omitempty"`
	Observed       int                 `json:"observed,omitempty"`
	Observations   []BoundaryViolation `json:"observations,omitempty"`
	PatchMoves     []patchmoves.Move   `json:"patch_moves,omitempty"`
}

// RefusalCause is one countable shared-cause key recorded on a drain.refusal event.
type RefusalCause struct {
	Cause string `json:"cause"`
}

// RepairedCheck names one check ID a refused fixer or revert was repairing.
type RepairedCheck struct {
	CheckID string `json:"check_id"`
}

// ToRepairedChecks converts check IDs into non-empty, deduplicated RepairedCheck entries.
func ToRepairedChecks(ids []string) []RepairedCheck {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(ids))
	out := make([]RepairedCheck, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, RepairedCheck{CheckID: id})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// GateJudgmentRecordError distinguishes a failure to record the gate's answer
// from a gate failure about a particular candidate.
type GateJudgmentRecordError struct{ Err error }

func (e *GateJudgmentRecordError) Error() string { return e.Err.Error() }
func (e *GateJudgmentRecordError) Unwrap() error { return e.Err }

// GateStartedPayload is the gate.started payload.
type GateStartedPayload struct {
	ItemID  string `json:"item_id"`
	RunID   string `json:"run_id"`
	LaneID  string `json:"lane_id"`
	BaseSHA string `json:"base_sha"`
}

// RecordGateStarted appends one gate.started event when the drain starts a candidate's gate.
func RecordGateStarted(ctx context.Context, storePath string, now func() time.Time, payload GateStartedPayload) (err error) {
	defer func() {
		if err != nil {
			err = &GateJudgmentRecordError{Err: err}
		}
	}()
	if storePath == "" || payload.RunID == "" {
		return nil
	}
	at := time.Now().UTC()
	if now != nil {
		at = now().UTC()
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return drainmodel.Internalf("encoding the %s payload: %v", GateStartedKind, err)
	}
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		return drainmodel.Incompatiblef("%v", err)
	}
	defer st.Close()
	id := payload.RunID
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{
			Kind: GateStartedKind, ObjectType: "run", ObjectID: &id, Payload: body, At: at,
		}); err != nil {
			return drainmodel.Internalf("appending the %s event: %v", GateStartedKind, err)
		}
		return nil
	})
}

// GateStoppedPayload is the gate.stopped payload.
type GateStoppedPayload struct {
	ItemID  string `json:"item_id"`
	RunID   string `json:"run_id"`
	LaneID  string `json:"lane_id"`
	BaseSHA string `json:"base_sha,omitempty"`
	Reason  string `json:"reason"`
}

// RecordGateStopped appends one gate.stopped event when a started gate ends without a verdict.
func RecordGateStopped(ctx context.Context, storePath string, now func() time.Time, payload GateStoppedPayload) {
	if storePath == "" || payload.RunID == "" {
		return
	}
	at := time.Now().UTC()
	if now != nil {
		at = now().UTC()
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	st, err := store.Open(writeCtx, storePath, true)
	if err != nil {
		return
	}
	defer st.Close()
	id := payload.RunID
	_ = st.WriteTx(writeCtx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind: GateStoppedKind, ObjectType: "run", ObjectID: &id, Payload: body, At: at,
		})
		return err
	})
}

// RecordHeavyFault escalates once per failed attempt, not once per commit.
func RecordHeavyFault(ctx context.Context, storePath, tip string, fault error, at time.Time) error {
	_, err := heavy.Step(ctx, heavy.StateFaulted, heavy.EventEscalateFault,
		heavy.EscalateFaultInput{TipSHA: tip, Detail: fault.Error()}, heavyFaultWriter{storePath: storePath, at: at})
	return err
}

type heavyFaultWriter struct {
	heavy.DefaultHandlers
	storePath string
	at        time.Time
}

func (h heavyFaultWriter) PublishHeavyFault(ctx context.Context, in heavy.EscalateFaultInput) (heavy.EscalateFaultOutput, error) {
	body, err := json.Marshal(map[string]string{"tip_sha": in.TipSHA, "detail": in.Detail})
	if err != nil {
		return heavy.EscalateFaultOutput{}, err
	}
	s, err := store.Open(ctx, h.storePath, false)
	if err != nil {
		return heavy.EscalateFaultOutput{}, err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: HeavyFaultKind, ObjectType: "commit", ObjectID: &in.TipSHA, Payload: body, At: h.at})
		return err
	})
	return heavy.EscalateFaultOutput{}, err
}

type itemRefusalPayload struct {
	Step          string         `json:"step"`
	RefusalCauses []RefusalCause `json:"refusal_causes"`
	ItemID        string         `json:"item_id,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Detail        string         `json:"detail,omitempty"`
}

// RecordItemRefusal appends the drain.refusal event for an item whose own record refused staging.
func RecordItemRefusal(ctx context.Context, storePath, itemID, reason, detail string, at time.Time) error {
	cause := "staging"
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		cause = "staging:" + trimmed
	}
	payload := itemRefusalPayload{
		Step:          refusalStaging,
		RefusalCauses: []RefusalCause{{Cause: cause}},
		ItemID:        itemID,
		Reason:        reason,
		Detail:        detail,
	}
	return AppendJudgment(ctx, storePath, RefusalKind, "item", itemID, payload, at)
}

// PayloadString answers one top-level string field of a payload, and "" when absent or not a string.
func PayloadString(payload json.RawMessage, key string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return ""
	}
	raw, taken := fields[key]
	if !taken {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return ""
	}
	return text
}

// WithPayloadField adds one top-level field to a payload the gate wrote, refusing collisions.
func WithPayloadField(payload json.RawMessage, key, value string) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, drainmodel.Internalf("reading the gate payload to add %q: %v", key, err)
	}
	if _, taken := fields[key]; taken {
		return nil, drainmodel.Internalf("the gate record already carries a %q field, which the loop's span measurement also writes: one of the two has to be renamed", key)
	}
	body, err := json.Marshal(value)
	if err != nil {
		return nil, drainmodel.Internalf("encoding the gate payload field %q: %v", key, err)
	}
	fields[key] = body
	merged, err := json.Marshal(fields)
	if err != nil {
		return nil, drainmodel.Internalf("encoding the gate payload: %v", err)
	}
	return merged, nil
}

// GateStepObservation carries the Layer-1 fields observed of one gate step.
type GateStepObservation struct {
	TickID     string
	Run        RunRef
	Outcome    string
	Program    []string
	ExitCode   int
	DurationMS int64
}

// GateJudgmentPayload merges the gate's own record with what the loop observed.
func GateJudgmentPayload(root, kind string, obs GateStepObservation, name string) (json.RawMessage, error) {
	payload := map[string]json.RawMessage{}
	state := GateRecordAbsent
	path := filepath.Join(drainmodel.RunDir(root, obs.Run.RunID), name)
	body, err := os.ReadFile(path)
	switch {
	case err == nil:
		// The event is named for the drain; the record the gate wrote carries the gate's
		// own kind, which the two Legacy names also are.
		recordKind := kind
		switch kind {
		case GatePlanKind:
			recordKind = LegacyGatePlanKind
		case GateVerdictKind:
			recordKind = LegacyGateVerdictKind
		}
		own, readErr := RecordPayload(body, recordKind)
		if readErr != nil {
			return nil, readErr
		}
		payload = own
		state = GateRecordRead
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, drainmodel.Externalf("reading the %s record %s: %v", kind, path, err)
	}
	observed := map[string]any{
		"run_id": obs.Run.RunID, "item_id": obs.Run.ItemID,
		"lane_id": obs.Run.LaneID, "tick_id": obs.TickID,
		"program": obs.Program, "exit_code": obs.ExitCode,
		"duration_ms": obs.DurationMS, "record_path": path, "record_state": state,
	}
	if state == GateRecordAbsent {
		observed["result"] = obs.Outcome
	}
	for key, value := range observed {
		if _, taken := payload[key]; taken {
			return nil, drainmodel.Internalf("the %s record at %s carries a %q field, which the loop's own measurement of the step also writes: one of the two has to be renamed", kind, path, key)
		}
		body, err := json.Marshal(value)
		if err != nil {
			return nil, drainmodel.Internalf("encoding the %s field %q: %v", kind, key, err)
		}
		payload[key] = body
	}
	merged, err := json.Marshal(payload)
	if err != nil {
		return nil, drainmodel.Internalf("encoding the %s payload: %v", kind, err)
	}
	return merged, nil
}

// RecordPayload reads one gate record and answers its payload as a field map.
func RecordPayload(body []byte, kind string) (map[string]json.RawMessage, error) {
	envelope, err := record.Decode(body)
	if err != nil {
		return nil, drainmodel.Internalf("reading the %s record: %v", kind, err)
	}
	if envelope.Kind != kind {
		return nil, drainmodel.Internalf("the record the loop read for %s is a %q", kind, envelope.Kind)
	}
	payload := map[string]json.RawMessage{}
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		return nil, drainmodel.Internalf("reading the %s payload: %v", kind, err)
	}
	return payload, nil
}

// JudgmentSeen returns how many events of kind for (objectType, id) exist in the current epoch.
func JudgmentSeen(tx *store.Tx, kind, objectType, id string) (int, error) {
	var after int64
	kinds := []string{kind}
	switch kind {
	case GatePlanKind, LegacyGatePlanKind:
		var err error
		after, err = GateJudgmentEpoch(tx.Reader(), id)
		if err != nil {
			return 0, err
		}
		kinds = []string{GatePlanKind, LegacyGatePlanKind}
	case GateVerdictKind, LegacyGateVerdictKind:
		var err error
		after, err = GateJudgmentEpoch(tx.Reader(), id)
		if err != nil {
			return 0, err
		}
		kinds = []string{GateVerdictKind, LegacyGateVerdictKind}
	case CandidateGatedKind:
		var err error
		after, err = GateJudgmentEpoch(tx.Reader(), id)
		if err != nil {
			return 0, err
		}
	default:
		if kind == RefusalKind && objectType == "run" {
			if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE kind=? AND object_type='run' AND object_id=?`,
				CandidateRegateKind, id,
			).Scan(&after); err != nil {
				return 0, err
			}
		}
	}
	var seen int
	for _, k := range kinds {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type=? AND object_id=? AND seq>?`, k, objectType, id, after).Scan(&n); err != nil {
			return 0, err
		}
		seen += n
	}
	return seen, nil
}

// SessionHoldsCall reports whether any landing call recorded for the session is
// still unfinished: offered (open, or landed and awaiting proof) or answered, with
// neither call.delivered nor call.closed. A session compaction pass must skip such a
// session, because compaction removes the trailing tool call that resume replays.
func SessionHoldsCall(r *store.Reader, session string) (bool, error) {
	var held bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events o
    WHERE o.object_type='call' AND o.kind='call.offered' AND json_valid(o.payload)
      AND json_extract(o.payload,'$.session_id')=?
      AND NOT EXISTS(SELECT 1 FROM events e WHERE e.object_type='call' AND e.object_id=o.object_id AND e.kind IN ('call.delivered','call.closed')))`, session).Scan(&held)
	return held, err
}

// GateJudgmentEpoch returns the highest transition sequence authorizing a fresh gate examination.
func GateJudgmentEpoch(r *store.Reader, runID string) (int64, error) {
	var seq int64
	err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE
 (kind=? AND object_type='run' AND object_id=?) OR
 (kind=? AND object_id=?) OR
 (kind=? AND json_extract(payload,'$.run_id')=? AND json_extract(payload,'$.reason') IN (?,?)) OR
 (kind=? AND object_id=? AND json_extract(payload,'$.kept_candidate')=1) OR
 (kind=? AND object_id=? AND json_extract(payload,'$.step')=?) OR
 (kind=? AND object_type='run' AND object_id=?)`,
		GateStartedKind, runID,
		gateStallHeldKind, runID,
		faults.ClearedKind, runID, stopGateHarnessError, reasonGateStalled,
		FixerAttachedKind, runID,
		RefusalKind, runID, refusalTrunkAlreadyRed,
		CandidateRegateKind, runID,
	).Scan(&seq)
	return seq, err
}

// WriteJudgmentTx opens the store, checks JudgmentSeen, appends the event if unseen,
// and invokes after(tx, seen) inside the same write transaction.
func WriteJudgmentTx(ctx context.Context, storePath, kind, objectType, objectID string, payload any, at time.Time, after func(tx *store.Tx, seen int) error) error {
	if storePath == "" {
		return drainmodel.Usagef("the loop cannot append %s: it was given no store", kind)
	}
	if objectID == "" {
		return drainmodel.Internalf("appending %s: the event names no object, so a replay cannot be told from a second judgment", kind)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return drainmodel.Internalf("encoding the %s payload: %v", kind, err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return drainmodel.Incompatiblef("%v", err)
	}
	defer s.Close()
	id := objectID
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		seen, err := JudgmentSeen(tx, kind, objectType, id)
		if err != nil {
			return err
		}
		if seen == 0 {
			if _, err := tx.Append(event.Event{
				Kind: kind, ObjectType: objectType, ObjectID: &id, Payload: body, At: at,
			}); err != nil {
				return drainmodel.Internalf("appending the %s event: %v", kind, err)
			}
		}
		if after != nil {
			return after(tx, seen)
		}
		return nil
	})
}

// AppendJudgment appends one event unless the store already holds an event of that kind about that object.
func AppendJudgment(ctx context.Context, storePath, kind, objectType, objectID string, payload any, at time.Time) error {
	return AppendJudgmentThen(ctx, storePath, kind, objectType, objectID, payload, at, nil)
}

// AppendJudgmentThen appends one event if unseen and runs then(tx) only when newly appended.
func AppendJudgmentThen(ctx context.Context, storePath, kind, objectType, objectID string, payload any, at time.Time, then func(*store.Tx) error) error {
	return WriteJudgmentTx(ctx, storePath, kind, objectType, objectID, payload, at, func(tx *store.Tx, seen int) error {
		if seen > 0 || then == nil {
			return nil
		}
		return then(tx)
	})
}

// LiveRunPayload is the JSON payload for drain.live-run events.
type LiveRunPayload struct {
	LiveRunID       string   `json:"live_run_id"`
	CheckID         string   `json:"check_id"`
	Environment     string   `json:"environment"`
	Result          string   `json:"result"`
	EvaluatedCommit string   `json:"evaluated_commit"`
	ItemID          string   `json:"item_id,omitempty"`
	CoveredItems    []string `json:"covered_items,omitempty"`
	// LandedSHAs maps each covered item to the landed sha its proof binds, because
	// a run evaluated at a later trunk tip proves each item at its own landing.
	LandedSHAs  map[string]string `json:"landed_shas,omitempty"`
	Attribution string            `json:"attribution,omitempty"`
	LogPath     string            `json:"log_path,omitempty"`
	ExitCode    int               `json:"exit_code,omitempty"`
	DurationMS  int64             `json:"duration_ms,omitempty"`
	Detail      string            `json:"detail,omitempty"`
}

// LiveEnvPayload is the JSON payload for drain.live-env-error and drain.live-env-ok events.
type LiveEnvPayload struct {
	Environment     string `json:"environment"`
	CheckID         string `json:"check_id,omitempty"`
	Result          string `json:"result,omitempty"`
	Reason          string `json:"reason,omitempty"`
	EvaluatedCommit string `json:"evaluated_commit,omitempty"`
	LogPath         string `json:"log_path,omitempty"`
}

// AppendLiveRun appends one drain.live-run event inside tx.
func AppendLiveRun(tx *store.Tx, payload LiveRunPayload, at time.Time) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return drainmodel.Internalf("encoding %s payload: %v", LiveRunKind, err)
	}
	id := payload.LiveRunID
	var objID *string
	if id != "" {
		objID = &id
	}
	if _, err := tx.Append(event.Event{
		Kind:       LiveRunKind,
		ObjectType: "live-run",
		ObjectID:   objID,
		Payload:    body,
		At:         at.UTC(),
	}); err != nil {
		return drainmodel.Internalf("appending %s: %v", LiveRunKind, err)
	}
	return nil
}

// AppendLiveEnvEvent appends one drain.live-env-error or drain.live-env-ok event inside tx.
func AppendLiveEnvEvent(tx *store.Tx, kind string, payload LiveEnvPayload, at time.Time) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return drainmodel.Internalf("encoding %s payload: %v", kind, err)
	}
	env := payload.Environment
	var objID *string
	if env != "" {
		objID = &env
	}
	if _, err := tx.Append(event.Event{
		Kind:       kind,
		ObjectType: "environment",
		ObjectID:   objID,
		Payload:    body,
		At:         at.UTC(),
	}); err != nil {
		return drainmodel.Internalf("appending %s: %v", kind, err)
	}
	return nil
}
