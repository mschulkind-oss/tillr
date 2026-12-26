package loops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// Cycle is one persisted execution of a composable audit loop.
type Cycle struct {
	CycleID          string          `json:"cycle_id"`
	LoopID           string          `json:"loop_id"`
	Charter          string          `json:"charter"`
	State            string          `json:"state"`
	TriggerPayload   json.RawMessage `json:"trigger_payload"`
	Config           Config          `json:"config"`
	StartedAt        int64           `json:"started_at"`
	VerifiedAt       *int64          `json:"verified_at,omitempty"`
	ClosedAt         *int64          `json:"closed_at,omitempty"`
	ClosedBy         string          `json:"closed_by,omitempty"`
	EscalationReason string          `json:"escalation_reason,omitempty"`
}

// Evidence is one typed evidence packet attached to an audit cycle.
type Evidence struct {
	EvidenceID int64           `json:"evidence_id"`
	CycleID    string          `json:"cycle_id"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	RecordedAt int64           `json:"recorded_at"`
}

// CheckpointFailure describes one unsatisfied precondition, evidence artifact, or postcondition.
type CheckpointFailure struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"` // "precondition", "evidence", "postcondition"
	Reason string `json:"reason"`
	Hint   string `json:"hint"`
}

// VerifyResult is the deterministic output of VerifyCycle and CloseCycle.
type VerifyResult struct {
	OK              bool                `json:"ok"`
	CycleID         string              `json:"cycle_id"`
	LoopID          string              `json:"loop_id"`
	State           string              `json:"state"`
	Passed          []string            `json:"passed"`
	Failures        []CheckpointFailure `json:"failures"`
	CheckedAt       int64               `json:"checked_at"`
	CheckinSnapshot *checkinSnapshot    `json:"checkin_snapshot,omitempty"`
	DutyOutstanding bool                `json:"duty_outstanding,omitempty"`
}

// RefusalError is returned when a precondition check or cycle close is mechanically refused.
type RefusalError struct {
	Message  string
	Failures []CheckpointFailure
	Result   *VerifyResult
}

func (e *RefusalError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	ids := make([]string, 0, len(e.Failures))
	for _, f := range e.Failures {
		ids = append(ids, f.ID)
	}
	return fmt.Sprintf("loops: checkpoint refusal (%d unsatisfied: %s)", len(e.Failures), strings.Join(ids, ", "))
}

// CycleAlreadyOpenCode is the typed refusal code for a second active cycle of one loop.
const CycleAlreadyOpenCode = "cycle-already-open"

// CycleAlreadyOpenError reports that a loop already has an active (open or verified)
// cycle. CycleID names the winning row so the loser can yield without a second launch.
type CycleAlreadyOpenError struct {
	LoopID  string
	CycleID string
}

func (e *CycleAlreadyOpenError) Error() string {
	return fmt.Sprintf("loops: %s: loop %q already has an active cycle %s", CycleAlreadyOpenCode, e.LoopID, e.CycleID)
}

// Code returns the stable refusal code.
func (e *CycleAlreadyOpenError) Code() string { return CycleAlreadyOpenCode }

// StartCycle validates all preconditions, creates an open audit cycle in s, and returns it.
// The single-active-cycle check runs inside the same write transaction as the insert, so a
// concurrent pair of starts for one loop admits exactly one row.
func StartCycle(ctx context.Context, s *store.Store, cfg Config, triggerPayload json.RawMessage, now time.Time) (Cycle, error) {
	if s == nil {
		return Cycle{}, errors.New("loops: store is required")
	}
	if err := cfg.Validate(); err != nil {
		return Cycle{}, fmt.Errorf("loops: invalid config: %w", err)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if len(bytesTrimSpace(triggerPayload)) == 0 {
		triggerPayload = json.RawMessage(`{}`)
	}
	var triggerObj map[string]any
	if err := json.Unmarshal(triggerPayload, &triggerObj); err != nil || triggerObj == nil {
		return Cycle{}, fmt.Errorf("loops: trigger payload must be a JSON object")
	}
	if cfg.DeepDiveAudit != nil {
		if populateDeepDiveTriggerDefaults(triggerObj, cfg.DeepDiveAudit) {
			if merged, err := json.Marshal(triggerObj); err == nil {
				triggerPayload = merged
			}
		}
	}

	var charter string
	var failures []CheckpointFailure
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rec, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		charter = rec.Name
		for _, pre := range cfg.Mechanical.Preconditions {
			if f := evalPrecondition(pre, cfg, charter, triggerObj); f != nil {
				failures = append(failures, *f)
			}
		}
		return nil
	}); err != nil {
		return Cycle{}, fmt.Errorf("loops: evaluating preconditions: %w", err)
	}

	if len(failures) > 0 {
		return Cycle{}, &RefusalError{
			Message:  fmt.Sprintf("loops: cannot start %q: %d precondition(s) failed", cfg.ID, len(failures)),
			Failures: failures,
		}
	}

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return Cycle{}, fmt.Errorf("loops: encoding config: %w", err)
	}
	startedAt := now.UnixMilli()
	cycleID := makeCycleID(cfg.ID, startedAt, triggerPayload)

	cycle := Cycle{
		CycleID:        cycleID,
		LoopID:         cfg.ID,
		Charter:        charter,
		State:          CycleStateOpen,
		TriggerPayload: triggerPayload,
		Config:         cfg,
		StartedAt:      startedAt,
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var activeID string
		switch err := tx.Reader().QueryRow(
			`SELECT cycle_id FROM audit_cycles WHERE loop_id = ? AND state IN ('open', 'verified') ORDER BY started_at, cycle_id LIMIT 1`,
			cfg.ID,
		).Scan(&activeID); {
		case err == nil:
			return &CycleAlreadyOpenError{LoopID: cfg.ID, CycleID: activeID}
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("loops: checking for an active cycle: %w", err)
		}
		if slices.ContainsFunc(cfg.Mechanical.Postconditions, func(p Postcondition) bool { return strings.TrimSpace(p.Predicate) == "corks.audited" }) {
			snapshot, err := readCheckinSnapshot(tx.Reader())
			if err != nil {
				return err
			}
			triggerObj["checkin_start"] = snapshot
			cycle.TriggerPayload, err = json.Marshal(triggerObj)
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO audit_cycles (cycle_id, loop_id, charter, state, trigger_payload, config_json, started_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			cycle.CycleID, cycle.LoopID, cycle.Charter, cycle.State,
			string(cycle.TriggerPayload), string(cfgBytes), cycle.StartedAt,
		); err != nil {
			return fmt.Errorf("loops: inserting audit cycle: %w", err)
		}
		evPayload, _ := json.Marshal(map[string]any{
			"cycle_id": cycle.CycleID,
			"loop_id":  cycle.LoopID,
			"charter":  cycle.Charter,
		})
		if _, err := tx.Append(event.Event{
			At:         now,
			Kind:       EventCycleStarted,
			ObjectType: "audit_cycle",
			ObjectID:   &cycle.CycleID,
			Payload:    evPayload,
		}); err != nil {
			return fmt.Errorf("loops: appending start event: %w", err)
		}
		return nil
	}); err != nil {
		return Cycle{}, err
	}

	return cycle, nil
}

// RecordEvidence validates and attaches one typed evidence artifact to an open cycle.
func RecordEvidence(ctx context.Context, s *store.Store, cycleID, kind string, payload json.RawMessage, now time.Time) (Evidence, error) {
	if s == nil {
		return Evidence{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(cycleID) == "" || strings.TrimSpace(kind) == "" {
		return Evidence{}, errors.New("loops: cycle_id and kind are required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		return Evidence{}, errors.New("loops: evidence payload must be a JSON object")
	}
	if hasScratchCitation(string(payload)) {
		return Evidence{}, errors.New("loops: evidence payload must not cite durable scratch paths ($YOLO_DURABLE_DIR or .yolo/durable/)")
	}

	var ev Evidence
	recordedAt := now.UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		cycle, err := loadCycleTx(tx.Reader(), cycleID)
		if err != nil {
			return err
		}
		if cycle.State == CycleStateClosed || cycle.State == CycleStateEscalated {
			return fmt.Errorf("loops: cycle %s is terminal (%s) and immutable", cycleID, cycle.State)
		}
		for _, spec := range cycle.Config.Mechanical.EvidenceRequired {
			if spec.Kind != kind {
				continue
			}
			if missing := missingEvidenceFields(obj, spec.Fields); len(missing) > 0 {
				return fmt.Errorf("loops: evidence %q missing required field(s): %s", kind, strings.Join(missing, ", "))
			}
		}
		res, err := tx.Exec(
			`INSERT INTO audit_evidence (cycle_id, kind, payload_json, recorded_at) VALUES (?, ?, ?, ?)`,
			cycleID, kind, string(payload), recordedAt,
		)
		if err != nil {
			return fmt.Errorf("loops: inserting evidence: %w", err)
		}
		id, _ := res.LastInsertId()
		if cycle.State == CycleStateVerified {
			if _, err := tx.Exec(`UPDATE audit_cycles SET state = ?, verified_at = NULL WHERE cycle_id = ?`, CycleStateOpen, cycleID); err != nil {
				return fmt.Errorf("loops: resetting verified state: %w", err)
			}
		}
		evPayload, _ := json.Marshal(map[string]any{
			"cycle_id":    cycleID,
			"evidence_id": id,
			"kind":        kind,
		})
		if _, err := tx.Append(event.Event{
			At:         now,
			Kind:       EventEvidenceRecorded,
			ObjectType: "audit_cycle",
			ObjectID:   &cycleID,
			Payload:    evPayload,
		}); err != nil {
			return fmt.Errorf("loops: appending evidence event: %w", err)
		}
		ev = Evidence{
			EvidenceID: id,
			CycleID:    cycleID,
			Kind:       kind,
			Payload:    payload,
			RecordedAt: recordedAt,
		}
		return nil
	}); err != nil {
		return Evidence{}, err
	}
	return ev, nil
}

// VerifyCycle evaluates all required evidence and postconditions for cycleID.
// When all checkpoints pass on an open cycle, the cycle transitions to verified.
func VerifyCycle(ctx context.Context, s *store.Store, cycleID string, now time.Time) (VerifyResult, error) {
	if s == nil {
		return VerifyResult{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(cycleID) == "" {
		return VerifyResult{}, errors.New("loops: cycle_id is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var result VerifyResult
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		result, err = verifyCycleTx(tx.Reader(), cycleID, now)
		if err != nil {
			return err
		}
		if result.OK && !result.DutyOutstanding && result.State == CycleStateOpen {
			verifiedAt := now.UnixMilli()
			if _, err := tx.Exec(
				`UPDATE audit_cycles SET state = ?, verified_at = ? WHERE cycle_id = ?`,
				CycleStateVerified, verifiedAt, cycleID,
			); err != nil {
				return fmt.Errorf("loops: marking cycle verified: %w", err)
			}
			result.State = CycleStateVerified
			evPayload, _ := json.Marshal(map[string]any{
				"cycle_id": cycleID,
				"loop_id":  result.LoopID,
			})
			if _, err := tx.Append(event.Event{
				At:         now,
				Kind:       EventCycleVerified,
				ObjectType: "audit_cycle",
				ObjectID:   &cycleID,
				Payload:    evPayload,
			}); err != nil {
				return fmt.Errorf("loops: appending verified event: %w", err)
			}
		}
		return nil
	}); err != nil {
		return VerifyResult{}, err
	}
	return result, nil
}

// CloseCycle verifies all checkpoints and transitions the cycle to closed only if OK.
// If any checkpoint fails, the cycle remains open and a *RefusalError is returned.
func CloseCycle(ctx context.Context, s *store.Store, cycleID, actor string, now time.Time) (VerifyResult, error) {
	if s == nil {
		return VerifyResult{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(cycleID) == "" {
		return VerifyResult{}, errors.New("loops: cycle_id is required")
	}
	if strings.TrimSpace(actor) == "" {
		return VerifyResult{}, errors.New("loops: actor (--by) is required to close a cycle")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var result VerifyResult
	var refused bool
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		cycle, err := loadCycleTx(tx.Reader(), cycleID)
		if err != nil {
			return err
		}
		if cycle.State == CycleStateClosed || cycle.State == CycleStateEscalated {
			return fmt.Errorf("loops: cycle %s is already terminal (%s)", cycleID, cycle.State)
		}
		result, err = verifyCycleTx(tx.Reader(), cycleID, now)
		if err != nil {
			return err
		}
		if result.DutyOutstanding && result.OK {
			// Refuse closure, not the honest report; do not emit an unverified-cycle alarm.
			refused = true
			result.OK = false
			result.Failures = append(result.Failures, CheckpointFailure{
				ID: "checkin-duty-outstanding", Kind: "postcondition",
				Reason: "the degraded report is valid, but the drain-health duty is still outstanding",
				Hint:   "leave the cycle open and record a new check-in after the outstanding work advances",
			})
			return nil
		}
		if !result.OK {
			refused = true
			failedIDs := make([]string, 0, len(result.Failures))
			for _, f := range result.Failures {
				failedIDs = append(failedIDs, f.ID)
			}
			evPayload, _ := json.Marshal(map[string]any{
				"cycle_id":           cycleID,
				"loop_id":            cycle.LoopID,
				"charter":            cycle.Charter,
				"actor":              actor,
				"reason":             "postcondition-violation",
				"failure_count":      len(result.Failures),
				"failed_checkpoints": failedIDs,
			})
			if _, err := tx.Append(event.Event{
				At:         now,
				Kind:       EventCycleUnverified,
				ObjectType: "audit_cycle",
				ObjectID:   &cycleID,
				Payload:    evPayload,
			}); err != nil {
				return fmt.Errorf("loops: appending unverified event: %w", err)
			}
			return nil
		}
		closedAt := now.UnixMilli()
		if _, err := tx.Exec(
			`UPDATE audit_cycles SET state = ?, verified_at = COALESCE(verified_at, ?), closed_at = ?, closed_by = ? WHERE cycle_id = ?`,
			CycleStateClosed, closedAt, closedAt, actor, cycleID,
		); err != nil {
			return fmt.Errorf("loops: closing cycle: %w", err)
		}
		result.State = CycleStateClosed
		evPayload, _ := json.Marshal(map[string]any{
			"cycle_id":  cycleID,
			"loop_id":   result.LoopID,
			"closed_by": actor,
			"outcome":   closeOutcome(tx.Reader(), cycleID),
		})
		if _, err := tx.Append(event.Event{
			At:         now,
			Kind:       EventCycleClosed,
			ObjectType: "audit_cycle",
			ObjectID:   &cycleID,
			Payload:    evPayload,
		}); err != nil {
			return fmt.Errorf("loops: appending closed event: %w", err)
		}
		return nil
	}); err != nil {
		return VerifyResult{}, err
	}

	if refused {
		return result, &RefusalError{
			Message:  fmt.Sprintf("loops: refused to close cycle %s (%d unsatisfied checkpoint(s))", cycleID, len(result.Failures)),
			Failures: result.Failures,
			Result:   &result,
		}
	}
	return result, nil
}

// EscalateCycle marks an open or verified cycle as escalated with an explicit reason.
func EscalateCycle(ctx context.Context, s *store.Store, cycleID, actor, reason string, now time.Time) error {
	if s == nil {
		return errors.New("loops: store is required")
	}
	if strings.TrimSpace(cycleID) == "" || strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("loops: cycle_id, actor, and reason are required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		cycle, err := loadCycleTx(tx.Reader(), cycleID)
		if err != nil {
			return err
		}
		if cycle.State == CycleStateClosed || cycle.State == CycleStateEscalated {
			return fmt.Errorf("loops: cycle %s is already terminal (%s)", cycleID, cycle.State)
		}
		closedAt := now.UnixMilli()
		if _, err := tx.Exec(
			`UPDATE audit_cycles SET state = ?, closed_at = ?, closed_by = ?, escalation_reason = ? WHERE cycle_id = ?`,
			CycleStateEscalated, closedAt, actor, reason, cycleID,
		); err != nil {
			return fmt.Errorf("loops: escalating cycle: %w", err)
		}
		evPayload, _ := json.Marshal(map[string]any{
			"cycle_id": cycleID,
			"loop_id":  cycle.LoopID,
			"actor":    actor,
			"reason":   reason,
		})
		if _, err := tx.Append(event.Event{
			At:         now,
			Kind:       EventCycleEscalated,
			ObjectType: "audit_cycle",
			ObjectID:   &cycleID,
			Payload:    evPayload,
		}); err != nil {
			return fmt.Errorf("loops: appending escalated event: %w", err)
		}
		return nil
	})
}

// EmitCycleUnverified records a loop.cycle-unverified watch event for an open cycle
// that was abandoned or exceeded its timeout with unsatisfied checkpoints.
func EmitCycleUnverified(ctx context.Context, s *store.Store, cycleID, reason string, now time.Time) (VerifyResult, error) {
	if s == nil {
		return VerifyResult{}, errors.New("loops: store is required")
	}
	if strings.TrimSpace(cycleID) == "" {
		return VerifyResult{}, errors.New("loops: cycle_id is required")
	}
	if strings.TrimSpace(reason) == "" {
		reason = "abandoned"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var result VerifyResult
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		cycle, err := loadCycleTx(tx.Reader(), cycleID)
		if err != nil {
			return err
		}
		if cycle.State == CycleStateClosed || cycle.State == CycleStateEscalated {
			return fmt.Errorf("loops: cycle %s is already terminal (%s)", cycleID, cycle.State)
		}
		result, err = verifyCycleTx(tx.Reader(), cycleID, now)
		if err != nil {
			return err
		}
		failedIDs := make([]string, 0, len(result.Failures))
		for _, f := range result.Failures {
			failedIDs = append(failedIDs, f.ID)
		}
		evPayload, _ := json.Marshal(map[string]any{
			"cycle_id":           cycleID,
			"loop_id":            cycle.LoopID,
			"charter":            cycle.Charter,
			"reason":             reason,
			"failure_count":      len(result.Failures),
			"failed_checkpoints": failedIDs,
		})
		if _, err := tx.Append(event.Event{
			At:         now,
			Kind:       EventCycleUnverified,
			ObjectType: "audit_cycle",
			ObjectID:   &cycleID,
			Payload:    evPayload,
		}); err != nil {
			return fmt.Errorf("loops: appending unverified event: %w", err)
		}
		return nil
	}); err != nil {
		return VerifyResult{}, err
	}
	return result, nil
}

// GetCycle loads one cycle by ID.
func GetCycle(ctx context.Context, s *store.Store, cycleID string) (Cycle, error) {
	var c Cycle
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		c, err = loadCycleTx(r, cycleID)
		return err
	})
	return c, err
}

// ListCycles returns recent audit cycles, optionally filtered by loopID.
func ListCycles(ctx context.Context, s *store.Store, loopID string, limit int) ([]Cycle, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []Cycle
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var (
			rows *sql.Rows
			err  error
		)
		if loopID != "" {
			rows, err = r.Query(
				`SELECT cycle_id, loop_id, charter, state, trigger_payload, config_json, started_at, verified_at, closed_at, closed_by, escalation_reason
				 FROM audit_cycles WHERE loop_id = ? ORDER BY started_at DESC, cycle_id DESC LIMIT ?`,
				loopID, limit,
			)
		} else {
			rows, err = r.Query(
				`SELECT cycle_id, loop_id, charter, state, trigger_payload, config_json, started_at, verified_at, closed_at, closed_by, escalation_reason
				 FROM audit_cycles ORDER BY started_at DESC, cycle_id DESC LIMIT ?`,
				limit,
			)
		}
		if err != nil {
			return fmt.Errorf("loops: listing cycles: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCycle(rows)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

func verifyCycleTx(r *store.Reader, cycleID string, now time.Time) (VerifyResult, error) {
	cycle, err := loadCycleTx(r, cycleID)
	if err != nil {
		return VerifyResult{}, err
	}
	evList, err := loadEvidenceTx(r, cycleID)
	if err != nil {
		return VerifyResult{}, err
	}

	latestByKind := map[string]map[string]any{}
	allByKind := map[string][]map[string]any{}
	for _, ev := range evList {
		var obj map[string]any
		if err := json.Unmarshal(ev.Payload, &obj); err != nil || obj == nil {
			continue
		}
		latestByKind[ev.Kind] = obj
		allByKind[ev.Kind] = append(allByKind[ev.Kind], obj)
	}

	var triggerObj map[string]any
	_ = json.Unmarshal(cycle.TriggerPayload, &triggerObj)
	if triggerObj == nil {
		triggerObj = map[string]any{}
	}

	res := VerifyResult{
		CycleID:   cycle.CycleID,
		LoopID:    cycle.LoopID,
		State:     cycle.State,
		Passed:    []string{},
		Failures:  []CheckpointFailure{},
		CheckedAt: now.UnixMilli(),
	}

	// 1. Verify required evidence artifacts.
	for _, spec := range cycle.Config.Mechanical.EvidenceRequired {
		checkID := "evidence." + spec.Kind
		obj, ok := latestByKind[spec.Kind]
		if !ok {
			res.Failures = append(res.Failures, CheckpointFailure{
				ID:     checkID,
				Kind:   "evidence",
				Reason: fmt.Sprintf("required evidence %q has not been recorded", spec.Kind),
				Hint:   fmt.Sprintf("run tillr-audit record --cycle %s --kind %s --payload '{...}' with fields: %s", cycle.CycleID, spec.Kind, strings.Join(spec.Fields, ", ")),
			})
			continue
		}
		if missing := missingEvidenceFields(obj, spec.Fields); len(missing) > 0 {
			res.Failures = append(res.Failures, CheckpointFailure{
				ID:     checkID,
				Kind:   "evidence",
				Reason: fmt.Sprintf("evidence %q is missing required field(s): %s", spec.Kind, strings.Join(missing, ", ")),
				Hint:   fmt.Sprintf("record %q with non-empty fields: %s", spec.Kind, strings.Join(missing, ", ")),
			})
			continue
		}
		res.Passed = append(res.Passed, checkID)
	}

	// 1b. Run-efficiency packet rules (window, findings, and routing receipts).
	if cycle.Config.RunEfficiency != nil {
		failures := evalRunEfficiencyChecks(r, cycle, triggerObj, latestByKind)
		if len(failures) == 0 {
			res.Passed = append(res.Passed, "run-efficiency.packet")
		}
		res.Failures = append(res.Failures, failures...)
	}

	// 1c. Code-audit packet rules (frozen range, findings, routing receipts, and filing cap).
	if cycle.Config.CodeAudit != nil {
		failures := evalCodeAuditChecks(r, cycle, triggerObj, latestByKind)
		if len(failures) == 0 {
			res.Passed = append(res.Passed, "code-audit.packet")
		}
		res.Failures = append(res.Failures, failures...)
	}

	// 2. Verify postconditions.
	for _, post := range cycle.Config.Mechanical.Postconditions {
		var ok bool
		var reason, hint string
		if strings.TrimSpace(post.Predicate) == "corks.audited" && cycle.State == CycleStateClosed {
			// A closed check-in was judged at close, not against later drain activity.
			ok = true
		} else if strings.TrimSpace(post.Predicate) == "corks.audited" {
			snapshot, err := readCheckinSnapshot(r)
			if err != nil {
				return VerifyResult{}, err
			}
			res.CheckinSnapshot = &snapshot
			res.DutyOutstanding = snapshot.outstanding()
			ok, reason = evalCorksAudited(cycle, snapshot, latestByKind["priority_cork_audit"], r)
			hint = "use verify --json for current check-in facts and record the named audit, change, or escalation"
		} else {
			ok, reason, hint = evalPostcondition(r, cycle, triggerObj, latestByKind, allByKind, post.Predicate)
		}
		if ok {
			res.Passed = append(res.Passed, post.ID)
		} else {
			res.Failures = append(res.Failures, CheckpointFailure{
				ID:     post.ID,
				Kind:   "postcondition",
				Reason: reason,
				Hint:   hint,
			})
		}
	}

	res.OK = len(res.Failures) == 0
	return res, nil
}

func evalPrecondition(pre Precondition, cfg Config, charter string, triggerObj map[string]any) *CheckpointFailure {
	switch {
	case pre.Check == "store.accessible":
		return nil
	case pre.Check == "charter.matches":
		if !cfg.MatchesCharter(charter) {
			return &CheckpointFailure{
				ID:     pre.ID,
				Kind:   "precondition",
				Reason: fmt.Sprintf("loop %q attaches to charters %v, which does not match active charter %q", cfg.ID, cfg.Charters, charter),
				Hint:   fmt.Sprintf("add %q or \"*\" to charters in %s.json", charter, cfg.ID),
			}
		}
		return nil
	case pre.Check == "trigger.payload.present":
		if len(triggerObj) == 0 {
			return &CheckpointFailure{
				ID:     pre.ID,
				Kind:   "precondition",
				Reason: "trigger payload is empty",
				Hint:   "pass --trigger-payload with a non-empty JSON object",
			}
		}
		return nil
	case strings.HasPrefix(pre.Check, "trigger.") && strings.HasSuffix(pre.Check, ".non_empty"):
		field := strings.TrimSuffix(strings.TrimPrefix(pre.Check, "trigger."), ".non_empty")
		if v, ok := triggerObj[field]; !ok || !isValueNonEmpty(v) {
			return &CheckpointFailure{
				ID:     pre.ID,
				Kind:   "precondition",
				Reason: fmt.Sprintf("trigger payload field %q must be non-empty", field),
				Hint:   fmt.Sprintf("include a non-empty %q value in --trigger-payload JSON", field),
			}
		}
		return nil
	case strings.HasPrefix(pre.Check, "trigger.") && strings.HasSuffix(pre.Check, ".present"):
		field := strings.TrimSuffix(strings.TrimPrefix(pre.Check, "trigger."), ".present")
		if v, ok := triggerObj[field]; !ok || !isValuePresent(v) {
			return &CheckpointFailure{
				ID:     pre.ID,
				Kind:   "precondition",
				Reason: fmt.Sprintf("trigger payload missing required field %q", field),
				Hint:   fmt.Sprintf("include %q in --trigger-payload JSON", field),
			}
		}
		return nil
	case pre.Check == "deep_dive.scope_declared":
		return evalDeepDiveScopeDeclared(pre, triggerObj)
	default:
		return &CheckpointFailure{
			ID:     pre.ID,
			Kind:   "precondition",
			Reason: fmt.Sprintf("unknown precondition check %q", pre.Check),
			Hint:   "use a supported precondition check (store.accessible, charter.matches, deep_dive.scope_declared, trigger.payload.present, trigger.<field>.present, trigger.<field>.non_empty)",
		}
	}
}

func evalPostcondition(
	r *store.Reader,
	cycle Cycle,
	triggerObj map[string]any,
	latestByKind map[string]map[string]any,
	allByKind map[string][]map[string]any,
	predicate string,
) (bool, string, string) {
	pred := strings.TrimSpace(predicate)

	// Built-in domain predicates.
	switch pred {
	case "alerts.all_dispositioned":
		return evalAlertsAllDispositioned(r, triggerObj, latestByKind)
	case "alerts.rule_audit_recorded":
		return evalRuleAuditRecorded(r, triggerObj, latestByKind)
	case "watch.cursor_advanced":
		return evalWatchCursorAdvanced(triggerObj, latestByKind)
	case "subagent.fresh_session":
		return evalSubagentFreshSession(triggerObj, latestByKind)
	case "metrics.stratified_cpu_valid":
		return evalStratifiedCPUValid(latestByKind)
	case "briefs.covered_for_flagged_clusters":
		return evalBriefsCoveredForFlaggedClusters(r, cycle.CycleID, latestByKind, allByKind)
	case "briefs.valid":
		return evalBriefsValid(r, cycle.CycleID, allByKind)
	case "deep_dive.statemap_recorded":
		return evalDeepDiveStatemapRecorded(triggerObj, latestByKind)
	case "deep_dive.switch_audit_recorded":
		return evalDeepDiveSwitchAuditRecorded(triggerObj, latestByKind)
	case "deep_dive.findings_tracked":
		return evalDeepDiveFindingsTracked(r, latestByKind, allByKind)
	case "deep_dive.switch_findings_tracked":
		return evalDeepDiveSwitchFindingsTracked(r, latestByKind, allByKind)
	case "slow_check.evidence_valid":
		return evalSlowCheckEvidenceValid(latestByKind)
	case "slow_check.regressions_tracked":
		return evalSlowCheckRegressionsTracked(r, latestByKind, allByKind)
	case "doc_drift.evidence_valid":
		return evalDocDriftEvidenceValid(latestByKind)
	case "doc_drift.findings_tracked":
		return evalDocDriftFindingsTracked(r, latestByKind, allByKind)
	}

	// evidence.<kind>.present
	if strings.HasPrefix(pred, "evidence.") && strings.HasSuffix(pred, ".present") {
		rest := strings.TrimSuffix(strings.TrimPrefix(pred, "evidence."), ".present")
		if !strings.Contains(rest, ".") {
			if _, ok := latestByKind[rest]; ok {
				return true, "", ""
			}
			return false,
				fmt.Sprintf("evidence %q is not present", rest),
				fmt.Sprintf("record %q evidence before closing cycle %s", rest, cycle.CycleID)
		}
	}

	// evidence.<kind>.<field>.non_empty
	if strings.HasPrefix(pred, "evidence.") && strings.HasSuffix(pred, ".non_empty") {
		rest := strings.TrimSuffix(strings.TrimPrefix(pred, "evidence."), ".non_empty")
		kind, field, ok := strings.Cut(rest, ".")
		if ok && kind != "" && field != "" {
			obj, exists := latestByKind[kind]
			if !exists {
				return false, fmt.Sprintf("evidence %q is not present", kind), fmt.Sprintf("record %q evidence", kind)
			}
			val, found := obj[field]
			if !found || !isValuePresent(val) {
				return false, fmt.Sprintf("evidence.%s.%s is missing or empty", kind, field), fmt.Sprintf("populate %s in %s evidence", field, kind)
			}
			return true, "", ""
		}
	}

	// Binary comparison: <lhs> <op> <rhs>
	for _, op := range []string{"==", "!=", ">=", "<=", ">", "<"} {
		idx := strings.Index(pred, " "+op+" ")
		if idx == -1 {
			continue
		}
		lhsExpr := strings.TrimSpace(pred[:idx])
		rhsExpr := strings.TrimSpace(pred[idx+len(op)+2:])
		return evalComparison(cycle, triggerObj, latestByKind, lhsExpr, op, rhsExpr)
	}

	return false,
		fmt.Sprintf("unsupported postcondition predicate %q", pred),
		"check the loop config postcondition predicate syntax"
}

func evalComparison(cycle Cycle, triggerObj map[string]any, latestByKind map[string]map[string]any, lhsExpr, op, rhsExpr string) (bool, string, string) {
	lhsVal, ok, errMsg := resolveExpr(cycle, triggerObj, latestByKind, lhsExpr)
	if !ok {
		return false, errMsg, fmt.Sprintf("record the evidence required to satisfy %s %s %s", lhsExpr, op, rhsExpr)
	}
	rhsVal, ok, errMsg := resolveExpr(cycle, triggerObj, latestByKind, rhsExpr)
	if !ok {
		return false, errMsg, fmt.Sprintf("check right-hand operand %q in predicate", rhsExpr)
	}

	switch op {
	case "==", "!=":
		eq := valuesEqual(lhsVal, rhsVal)
		if (op == "==" && eq) || (op == "!=" && !eq) {
			return true, "", ""
		}
		return false,
			fmt.Sprintf("predicate %s %s %s failed (got %v)", lhsExpr, op, rhsExpr, lhsVal),
			fmt.Sprintf("ensure %s satisfies %s %v", lhsExpr, op, rhsVal)
	case ">", ">=", "<", "<=":
		lf, lok := toNumericOrTime(lhsVal)
		rf, rok := toNumericOrTime(rhsVal)
		if !lok || !rok {
			return false,
				fmt.Sprintf("cannot compare %s (%v) %s %s (%v) numerically or as timestamps", lhsExpr, lhsVal, op, rhsExpr, rhsVal),
				fmt.Sprintf("provide numeric or RFC3339 timestamp values for %s", lhsExpr)
		}
		var pass bool
		switch op {
		case ">":
			pass = lf > rf
		case ">=":
			pass = lf >= rf
		case "<":
			pass = lf < rf
		case "<=":
			pass = lf <= rf
		}
		if pass {
			return true, "", ""
		}
		return false,
			fmt.Sprintf("predicate %s %s %s failed (lhs=%v, rhs=%v)", lhsExpr, op, rhsExpr, lhsVal, rhsVal),
			fmt.Sprintf("ensure %s is %s %s", lhsExpr, op, rhsExpr)
	}
	return false, fmt.Sprintf("unsupported operator %q", op), ""
}

func resolveExpr(cycle Cycle, triggerObj map[string]any, latestByKind map[string]map[string]any, expr string) (any, bool, string) {
	if expr == "true" {
		return true, true, ""
	}
	if expr == "false" {
		return false, true, ""
	}
	if expr == "cycle.started_at" {
		return float64(cycle.StartedAt), true, ""
	}
	if strings.HasPrefix(expr, "trigger.") {
		field := strings.TrimPrefix(expr, "trigger.")
		val, found := triggerObj[field]
		if !found {
			return nil, false, fmt.Sprintf("trigger.%s is missing", field)
		}
		return val, true, ""
	}
	if (strings.HasPrefix(expr, `"`) && strings.HasSuffix(expr, `"`)) ||
		(strings.HasPrefix(expr, `'`) && strings.HasSuffix(expr, `'`)) {
		return expr[1 : len(expr)-1], true, ""
	}
	if n, err := strconv.ParseFloat(expr, 64); err == nil {
		return n, true, ""
	}
	if strings.HasPrefix(expr, "evidence.") {
		rest := strings.TrimPrefix(expr, "evidence.")
		kind, field, ok := strings.Cut(rest, ".")
		if !ok || kind == "" || field == "" {
			return nil, false, fmt.Sprintf("malformed evidence expression %q", expr)
		}
		obj, exists := latestByKind[kind]
		if !exists {
			return nil, false, fmt.Sprintf("evidence %q is not recorded", kind)
		}
		val, found := obj[field]
		if !found {
			return nil, false, fmt.Sprintf("evidence.%s.%s is missing", kind, field)
		}
		return val, true, ""
	}
	return nil, false, fmt.Sprintf("unknown expression %q", expr)
}

func evalAlertsAllDispositioned(r *store.Reader, triggerObj map[string]any, latestByKind map[string]map[string]any) (bool, string, string) {
	alertIDs := extractStringSlice(triggerObj["alert_ids"])
	if len(alertIDs) == 0 {
		// Also check if alert_dispositions evidence lists alerts.
		if dispObj, ok := latestByKind["alert_dispositions"]; ok {
			alertIDs = extractStringSlice(dispObj["alert_ids"])
		}
	}
	if len(alertIDs) == 0 {
		return true, "", ""
	}

	validDispositions := map[string]bool{
		"settled":  true,
		"silenced": true,
		"acked":    true,
		"linked":   true,
	}

	// Collect recorded dispositions from evidence.
	recorded := map[string]string{}
	if dispObj, ok := latestByKind["alert_dispositions"]; ok {
		if m, ok := dispObj["dispositions"].(map[string]any); ok {
			for k, v := range m {
				if s, ok := v.(string); ok {
					recorded[k] = s
				}
			}
		}
	}

	hasAlertTable := tableExists(r, "alert_episodes")
	var unsettled []string
	for _, aid := range alertIDs {
		if hasAlertTable {
			var state, settlementState string
			var trackingItem sql.NullString
			err := r.QueryRow(
				`SELECT state, COALESCE(NULLIF(settlement_state, ''), 'uninvestigated'), tracking_item_id FROM alert_episodes WHERE alert_id = ?`,
				aid,
			).Scan(&state, &settlementState, &trackingItem)
			if err == nil {
				if settlementState == "settled" || state == "resolved" || state == "silenced" || state == "acknowledged" || strings.TrimSpace(trackingItem.String) != "" {
					continue
				}
				unsettled = append(unsettled, aid)
				continue
			}
		}
		if d, ok := recorded[aid]; ok && validDispositions[d] {
			continue
		}
		unsettled = append(unsettled, aid)
	}
	if len(unsettled) > 0 {
		return false,
			fmt.Sprintf("fired alert(s) still unsettled/uninvestigated: %s", strings.Join(unsettled, ", ")),
			"investigate and settle, silence/ack, or link each alert_id before closing the cycle"
	}
	return true, "", ""
}

func evalRuleAuditRecorded(r *store.Reader, triggerObj map[string]any, latestByKind map[string]map[string]any) (bool, string, string) {
	auditObj, ok := latestByKind["rule_audit"]
	if !ok {
		return false,
			"rule_audit evidence is not recorded",
			"record rule_audit evidence with a clean/noisy verdict for every fired rule_id"
	}
	verdicts, ok := auditObj["verdicts"].(map[string]any)
	if !ok || len(verdicts) == 0 {
		return false,
			"rule_audit.verdicts must be a non-empty JSON object mapping rule_id to clean or noisy",
			"record verdicts for each fired rule_id (and item_id/fix_items when noisy)"
	}

	fixItems := map[string]string{}
	if m, ok := auditObj["fix_items"].(map[string]any); ok {
		for k, v := range m {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				fixItems[k] = strings.TrimSpace(s)
			}
		}
	}

	validateVerdict := func(ruleID string, raw any) (bool, string) {
		switch v := raw.(type) {
		case string:
			switch strings.TrimSpace(v) {
			case "clean":
				return true, ""
			case "noisy":
				if fixItems[ruleID] == "" {
					return false, fmt.Sprintf("rule %q marked noisy without a filed/linked fix item_id", ruleID)
				}
				return true, ""
			default:
				return false, fmt.Sprintf("rule %q has invalid verdict %q (want clean or noisy)", ruleID, v)
			}
		case map[string]any:
			verdict, _ := v["verdict"].(string)
			verdict = strings.TrimSpace(verdict)
			switch verdict {
			case "clean":
				return true, ""
			case "noisy":
				itemID, _ := v["item_id"].(string)
				if strings.TrimSpace(itemID) == "" {
					itemID, _ = v["fix_item_id"].(string)
				}
				if strings.TrimSpace(itemID) == "" {
					itemID = fixItems[ruleID]
				}
				if strings.TrimSpace(itemID) == "" {
					return false, fmt.Sprintf("rule %q marked noisy without a filed/linked item_id", ruleID)
				}
				return true, ""
			default:
				return false, fmt.Sprintf("rule %q has invalid verdict %q (want clean or noisy)", ruleID, verdict)
			}
		default:
			return false, fmt.Sprintf("rule %q verdict must be a string or object", ruleID)
		}
	}

	// Validate every recorded verdict entry.
	for ruleID, raw := range verdicts {
		if ok, msg := validateVerdict(ruleID, raw); !ok {
			return false, msg, "set verdict to \"clean\" or {\"verdict\":\"noisy\",\"item_id\":\"<id>\"}"
		}
	}

	// Collect fired rule_ids from trigger payload and from alert_episodes in the store.
	firedRules := map[string]bool{}
	for _, rid := range extractStringSlice(triggerObj["rule_ids"]) {
		firedRules[rid] = true
	}
	if tableExists(r, "alert_episodes") {
		for _, aid := range extractStringSlice(triggerObj["alert_ids"]) {
			var rid string
			if err := r.QueryRow(`SELECT rule_id FROM alert_episodes WHERE alert_id = ?`, aid).Scan(&rid); err == nil && strings.TrimSpace(rid) != "" {
				firedRules[strings.TrimSpace(rid)] = true
			}
		}
	}

	var missing []string
	for rid := range firedRules {
		if _, ok := verdicts[rid]; !ok {
			missing = append(missing, rid)
		}
	}
	if len(missing) > 0 {
		return false,
			fmt.Sprintf("fired rule(s) missing clean/noisy audit verdict: %s", strings.Join(missing, ", ")),
			"record a rule_audit verdict for every fired rule_id before closing the cycle"
	}
	return true, "", ""
}

func evalWatchCursorAdvanced(triggerObj map[string]any, latestByKind map[string]map[string]any) (bool, string, string) {
	cursorObj, ok := latestByKind["watch_cursor"]
	if !ok {
		return false,
			"watch_cursor evidence is not recorded",
			"advance the tillr-watch cursor and re-arm tillr-watch wait before closing the cycle"
	}
	rearmed, _ := cursorObj["rearmed"].(bool)
	if !rearmed {
		return false,
			"watch_cursor.rearmed is not true",
			"re-arm tillr-watch wait with --seen-through >= wake seq and record rearmed=true"
	}
	seenSeq, ok := toNumericOrTime(cursorObj["seen_through_seq"])
	if !ok || seenSeq < 0 {
		return false,
			fmt.Sprintf("watch_cursor.seen_through_seq must be a non-negative number (got %v)", cursorObj["seen_through_seq"]),
			"record numeric seen_through_seq from the re-armed tillr-watch wait command"
	}
	if trigRaw, exists := triggerObj["seen_through_seq"]; exists {
		trigSeq, tok := toNumericOrTime(trigRaw)
		if tok && seenSeq < trigSeq {
			return false,
				fmt.Sprintf("watch_cursor.seen_through_seq (%.0f) did not advance to wake seen_through_seq (%.0f)", seenSeq, trigSeq),
				fmt.Sprintf("advance --seen-through to at least %.0f and re-arm tillr-watch wait", trigSeq)
		}
	}
	if prevRaw, exists := cursorObj["previous_seq"]; exists {
		prevSeq, pok := toNumericOrTime(prevRaw)
		if pok && seenSeq < prevSeq {
			return false,
				fmt.Sprintf("watch_cursor.seen_through_seq (%.0f) regressed below previous_seq (%.0f)", seenSeq, prevSeq),
				"ensure the watch cursor advances monotonically"
		}
	}
	return true, "", ""
}

func evalSubagentFreshSession(triggerObj map[string]any, latestByKind map[string]map[string]any) (bool, string, string) {
	subObj, ok := latestByKind["subagent_run"]
	if !ok {
		return false,
			"subagent_run evidence is not recorded",
			"spawn a fresh check-in subagent and record its run_id, session_id, and distinct_from_coordinator=true"
	}
	runID, _ := subObj["run_id"].(string)
	sessionID, _ := subObj["session_id"].(string)
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(sessionID) == "" {
		return false,
			"subagent_run requires non-empty run_id and session_id",
			"record both run_id and session_id from the spawned check-in subagent"
	}
	distinct, _ := subObj["distinct_from_coordinator"].(bool)
	if !distinct {
		return false,
			"subagent_run.distinct_from_coordinator is not true",
			"execute the periodic check-in in a fresh subagent session distinct from the coordinator"
	}
	coordSession, _ := subObj["coordinator_session_id"].(string)
	if strings.TrimSpace(coordSession) == "" {
		coordSession, _ = triggerObj["coordinator_session_id"].(string)
	}
	if strings.TrimSpace(coordSession) != "" && strings.TrimSpace(sessionID) == strings.TrimSpace(coordSession) {
		return false,
			fmt.Sprintf("subagent_run.session_id (%q) matches coordinator_session_id (%q)", sessionID, coordSession),
			"spawn a fresh subagent with a distinct session_id instead of running in the coordinator session"
	}
	return true, "", ""
}

func evalStratifiedCPUValid(latestByKind map[string]map[string]any) (bool, string, string) {
	mObj, ok := latestByKind["stratified_cpu_metrics"]
	if !ok {
		return false,
			"stratified_cpu_metrics evidence is not recorded",
			"capture code_p50_ms, code_p90_ms, doc_p50_ms, over_budget_rate, and goodput"
	}
	for _, field := range []string{"code_p50_ms", "code_p90_ms", "doc_p50_ms", "goodput"} {
		val, exists := mObj[field]
		f, nok := toNumericOrTime(val)
		if !exists || !nok || f < 0 {
			return false,
				fmt.Sprintf("stratified_cpu_metrics.%s must be a non-negative number (got %v)", field, val),
				fmt.Sprintf("record numeric %s from stratified gate.timing.jsonl readings", field)
		}
	}
	obrRaw, exists := mObj["over_budget_rate"]
	obr, nok := toNumericOrTime(obrRaw)
	if !exists || !nok || obr < 0 || obr > 1 {
		return false,
			fmt.Sprintf("stratified_cpu_metrics.over_budget_rate must be a ratio in [0, 1] (got %v)", obrRaw),
			"record over_budget_rate as a ratio between 0 and 1"
	}
	return true, "", ""
}

// checkinSnapshot describes durable admission and run projections, not OS process liveness.
type checkinSnapshot struct {
	Watermark       int64       `json:"watermark"`
	WatchWatermark  int64       `json:"watch_watermark"`
	ProofState      string      `json:"proof_state"`
	ProofTip        string      `json:"proof_tip"`
	TopHeldIDs      []string    `json:"top_held_ids"`
	Ordinary        checkinPool `json:"ordinary"`
	Express         checkinPool `json:"express"`
	UnsettledAlerts []string    `json:"unsettled_alerts"`
}

type checkinPool struct {
	Target     int    `json:"target"` // -1 when the drain has not recorded a target
	Running    int    `json:"running"`
	Ready      int    `json:"ready"`
	Held       int    `json:"held"`
	Blocked    int    `json:"blocked"`
	TopReadyID string `json:"top_ready_id"`
}

func (p checkinPool) starved() bool {
	return p.Target != 0 && (p.Ready > 0 || p.Held > 0) && (p.Target < 0 || p.Running < p.Target)
}

func (s checkinSnapshot) outstanding() bool {
	return s.ProofState != "green" || s.Ordinary.starved() || s.Express.starved() || len(s.UnsettledAlerts) > 0
}

func readCheckinSnapshot(r *store.Reader) (s checkinSnapshot, err error) {
	s.TopHeldIDs, s.UnsettledAlerts = []string{}, []string{}
	s.Ordinary.Target, s.Express.Target = -1, -1
	s.ProofState = "unknown"
	if err = r.QueryRow(`SELECT coalesce(max(seq),0) FROM events WHERE object_type IS NOT 'audit_cycle'`).Scan(&s.Watermark); err != nil {
		return s, err
	}
	// Use lifecycle edges, not heartbeat rows. A new landing without a proof cannot inherit green.
	err = r.QueryRow(`SELECT CASE kind
		WHEN 'drain.heavy-fault' THEN 'red'
		WHEN 'drain.heavy-fault-cleared' THEN 'unknown'
		WHEN 'land.landing' THEN 'pending'
		ELSE CASE WHEN json_extract(payload,'$.phase')='started' THEN 'pending'
		          WHEN json_extract(payload,'$.outcome') IN ('red','green') THEN json_extract(payload,'$.outcome')
		          WHEN json_extract(payload,'$.outcome')='fault' THEN 'red' ELSE 'unknown' END END,
		coalesce(json_extract(payload,'$.tip_sha'),json_extract(payload,'$.red_sha'),json_extract(payload,'$.trunk_after'),'')
		FROM events WHERE kind IN ('drain.heavy-fault','drain.heavy-fault-cleared')
		   OR (kind='drain.heavy-progress' AND json_extract(payload,'$.phase') IN ('started','ended'))
		   OR (kind='land.landing' AND json_extract(payload,'$.result')='landed')
		ORDER BY seq DESC LIMIT 1`).Scan(&s.ProofState, &s.ProofTip)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	if s.ProofState == "green" {
		var landedTip string
		err := r.QueryRow(`SELECT coalesce(json_extract(payload,'$.trunk_after'),'') FROM events
            WHERE kind='land.landing' AND json_extract(payload,'$.result')='landed' ORDER BY seq DESC LIMIT 1`).Scan(&landedTip)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return s, err
		}
		if s.ProofTip == "" || (landedTip != "" && landedTip != s.ProofTip) {
			s.ProofState, s.ProofTip = "unknown", landedTip
		}
	}

	if tableExists(r, "scale_acks") {
		for role, pool := range map[string]*checkinPool{"ordinary": &s.Ordinary, "express": &s.Express} {
			if err := r.QueryRow(`SELECT value FROM scale_acks WHERE pool=?`, role).Scan(&pool.Target); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return s, err
			}
		}
	}
	if tableExists(r, "drain_runtime_config") {
		for key, pool := range map[string]*checkinPool{"ordinary_lanes": &s.Ordinary, "express_lanes": &s.Express} {
			if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&pool.Target); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return s, err
			}
		}
	}
	haveItems := tableExists(r, "items")
	if tableExists(r, "runs") {
		join, express := "", "r.lane_id LIKE 'express-%'"
		if haveItems {
			join = " LEFT JOIN items i ON i.item_id=r.item_id"
			express = "(" + express + " OR coalesce(i.express,0)<>0)"
		}
		if err := r.QueryRow(`SELECT count(DISTINCT CASE WHEN NOT (`+express+`) THEN r.lane_id END),
		 count(DISTINCT CASE WHEN `+express+` THEN r.lane_id END)
		 FROM runs r`+join+` WHERE r.state='running' AND r.lane_id<>'' AND r.lane_id NOT LIKE 'desk-%'`).Scan(&s.Ordinary.Running, &s.Express.Running); err != nil {
			return s, err
		}
	}
	if haveItems {
		if err := readCheckinQueue(r, &s); err != nil {
			return s, err
		}
	}
	err = withCheckinWatch(r, func(w watch.StateQuerier, events string) error {
		if err := w.QueryRow(`SELECT coalesce(max(seq),0) FROM ` + events + ` WHERE kind GLOB 'watch.alert.*'`).Scan(&s.WatchWatermark); err != nil {
			return err
		}
		var haveAlerts bool
		if err := w.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='alert_episodes')`).Scan(&haveAlerts); err != nil || !haveAlerts {
			return err
		}
		rows, err := w.Query(`SELECT alert_id FROM alert_episodes WHERE state<>'resolved' AND settlement_state<>'settled' ORDER BY alert_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			s.UnsettledAlerts = append(s.UnsettledAlerts, id)
		}
		return rows.Err()
	})
	return s, err
}

func withCheckinWatch(r *store.Reader, fn func(watch.StateQuerier, string) error) error {
	return watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(w watch.StateQuerier) error {
		if w == r {
			return fn(w, "events")
		}
		return fn(w, "watch_events")
	})
}

func readCheckinQueue(r *store.Reader, s *checkinSnapshot) error {
	var cutoff heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &cutoff); err != nil {
		return err
	}
	active, blocked := "0", "0"
	// These are the latest per-item facts, not counts of historical holds.
	held := `coalesce((SELECT kind='drain.operator-hold' FROM events WHERE object_type='item'
        AND object_id=i.item_id AND kind IN ('drain.operator-hold','drain.operator-hold-cleared') ORDER BY seq DESC LIMIT 1),0)
        OR coalesce((SELECT kind='drain.obstacle-hold' FROM events WHERE object_type='item'
        AND object_id=i.item_id AND kind IN ('drain.obstacle-hold','drain.obstacle-hold-cleared') ORDER BY seq DESC LIMIT 1),0)
        OR coalesce((SELECT kind='drain.item-fault' FROM events WHERE object_type='item'
        AND object_id=i.item_id AND kind IN ('drain.item-fault','drain.item-fault-cleared') ORDER BY seq DESC LIMIT 1),0)`
	if tableExists(r, "runs") {
		active = `EXISTS(SELECT 1 FROM runs WHERE item_id=i.item_id AND state IN ('running','staged','stopping'))`
	}
	if tableExists(r, "holds") {
		held += ` OR EXISTS(SELECT 1 FROM holds WHERE item_id=i.item_id AND state='active')`
	}
	if tableExists(r, "ready_step_holds") {
		held += ` OR EXISTS(SELECT 1 FROM ready_step_holds WHERE item_id=i.item_id)`
	}
	if tableExists(r, "item_edges") {
		blocked = `EXISTS(SELECT 1 FROM item_edges e LEFT JOIN items b ON b.item_id=e.blocked_by
		 WHERE e.item_id=i.item_id AND e.kind IS NOT 'derived_from' AND coalesce(b.state,'') NOT IN ('landed','closed','resolved-elsewhere'))`
	}
	// The stored door and repair kind are what admission reads; they are '' on a store
	// that predates the column, which admits nothing on them.
	intakeCol, repairCol := "''", "''"
	if itemColumnExists(r, "intake_source") {
		intakeCol = "COALESCE(i.intake_source, '')"
	}
	if itemColumnExists(r, "repair_kind") {
		repairCol = "COALESCE(i.repair_kind, '')"
	}
	rows, err := r.Query(`SELECT i.item_id, i.state, i.rank, i.roadmap_milestone, i.express, ` + intakeCol + `, ` + repairCol + `,
	 (` + active + `), (` + held + `), (` + blocked + `)
	 FROM items i WHERE i.state IN ('in-queue','blocked')
	 ORDER BY CASE WHEN i.rank='' THEN 1 ELSE 0 END, i.rank, i.item_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state, rank, milestone, intake, repair string
		var express, active, held, blocked bool
		if err := rows.Scan(&id, &state, &rank, &milestone, &express, &intake, &repair, &active, &held, &blocked); err != nil {
			return err
		}
		subject := cutoffadmission.Subject{ItemID: id, IntakeSource: intake, RepairKind: repair, Express: express, Rank: rank}
		if active || !checkinAboveCutoff(cutoff.Cutoff, subject, milestone) {
			continue
		}
		p := &s.Ordinary
		if express {
			p = &s.Express
		}
		switch {
		case held || (state == "blocked" && !blocked):
			p.Held++
			if len(s.TopHeldIDs) < 3 {
				s.TopHeldIDs = append(s.TopHeldIDs, id)
			}
		case blocked:
			p.Blocked++
		default:
			p.Ready++
			if p.TopReadyID == "" {
				p.TopReadyID = id
			}
		}
	}
	return rows.Err()
}

// checkinAboveCutoff answers whether the check-in counts an item as above the cutoff (not
// held behind it). It is the shared admission decision; milestone membership stays the
// roadmap heading the cutoff names.
func checkinAboveCutoff(c *heavy.MilestoneCutoff, s cutoffadmission.Subject, milestone string) bool {
	member := c != nil && c.Kind == "milestone" && c.Milestone != "" && milestone == c.Milestone
	return !cutoffadmission.Decide(c, s, member).Held
}

// itemColumnExists reports whether the items table has the named column.
func itemColumnExists(r *store.Reader, name string) bool {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM pragma_table_info('items') WHERE name = ?`, name).Scan(&n)
	return err == nil && n > 0
}

type checkinAction struct {
	Kind     string `json:"kind"`
	Subject  string `json:"subject"`
	Name     string `json:"name"`
	EventSeq int64  `json:"event_seq"`
}

func evalCorksAudited(cycle Cycle, current checkinSnapshot, obj map[string]any, r *store.Reader) (bool, string) {
	var trigger struct {
		Start *checkinSnapshot `json:"checkin_start"`
	}
	if json.Unmarshal(cycle.TriggerPayload, &trigger) != nil || trigger.Start == nil {
		return false, "check-in lacks a store-captured starting snapshot; start a new cycle"
	}
	start := *trigger.Start
	if current.Watermark < start.Watermark || current.WatchWatermark < start.WatchWatermark {
		return false, "check-in store watermark moved behind the starting snapshot"
	}
	var report struct {
		Snapshot json.RawMessage   `json:"snapshot"`
		Verdict  string            `json:"verdict"`
		Findings map[string]string `json:"findings"`
		Action   checkinAction     `json:"action"`
	}
	raw, _ := json.Marshal(obj)
	if err := json.Unmarshal(raw, &report); err != nil {
		return false, "priority_cork_audit requires a snapshot, verdict, item findings, and named action"
	}
	// Compare JSON structure too: omitted counts cannot stand in for observed zeros.
	expected, _ := json.Marshal(current)
	var claimed, actual any
	if json.Unmarshal(report.Snapshot, &claimed) != nil || json.Unmarshal(expected, &actual) != nil || !reflect.DeepEqual(claimed, actual) {
		return false, "check-in snapshot is stale or does not match store facts"
	}
	for _, id := range append(slices.Clone(start.TopHeldIDs), current.TopHeldIDs...) {
		if strings.TrimSpace(report.Findings[id]) == "" {
			return false, "missing priority hold audit for " + id
		}
	}
	if report.Findings == nil {
		return false, "record findings as an object, empty only when no top holds needed audit"
	}
	wantVerdict := "healthy"
	if current.outstanding() {
		wantVerdict = "degraded"
	}
	if report.Verdict != wantVerdict {
		return false, "check-in verdict must be " + wantVerdict + " for the current snapshot"
	}
	a := report.Action
	if strings.TrimSpace(a.Name) == "" {
		return false, "name the concrete check-in action"
	}
	if a.Kind == "audit" && !start.outstanding() && !current.outstanding() && a.Subject == "drain-health" && a.EventSeq == 0 {
		return true, ""
	}
	if ok, err := checkinActionEvidenced(r, start, current, a); err != nil || !ok {
		if err != nil {
			return false, "cannot verify check-in action: " + err.Error()
		}
		return false, "action has no new store evidence advancing or escalating its check-in subject"
	}
	return true, ""
}

func checkinActionEvidenced(r *store.Reader, start, current checkinSnapshot, a checkinAction) (bool, error) {
	var found bool
	if slices.Contains(start.UnsettledAlerts, a.Subject) || slices.Contains(current.UnsettledAlerts, a.Subject) {
		if a.EventSeq <= start.WatchWatermark || a.EventSeq > current.WatchWatermark {
			return false, nil
		}
		err := withCheckinWatch(r, func(w watch.StateQuerier, events string) error {
			return w.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+events+` WHERE seq=? AND object_type='alert' AND object_id=? AND
			 ((?='escalate' AND kind='watch.alert.escalated' AND coalesce(json_extract(payload,'$.escalated_to'),'')<>'') OR (?='advance' AND kind IN ('watch.alert.resolved','watch.alert.settled'))))`, a.EventSeq, a.Subject, a.Kind, a.Kind).Scan(&found)
		})
		return found, err
	}
	if a.Kind != "advance" || a.EventSeq <= start.Watermark || a.EventSeq > current.Watermark {
		return false, nil
	}
	if a.Subject == "main" && start.ProofState != "green" && current.ProofState == "green" {
		err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE seq=? AND object_type='trunk' AND object_id='main'
		 AND kind='drain.heavy-progress' AND json_extract(payload,'$.phase')='ended'
		 AND json_extract(payload,'$.outcome')='green' AND json_extract(payload,'$.tip_sha')=?)`, a.EventSeq, current.ProofTip).Scan(&found)
		return found, err
	}
	if !slices.Contains(start.TopHeldIDs, a.Subject) && !slices.Contains(current.TopHeldIDs, a.Subject) &&
		a.Subject != start.Ordinary.TopReadyID && a.Subject != start.Express.TopReadyID {
		return false, nil
	}
	if a.Subject == "" {
		return false, nil
	}
	workerStarted := "0"
	if tableExists(r, "runs") {
		workerStarted = `kind='run.worker-started' AND object_type='run' AND EXISTS(SELECT 1 FROM runs WHERE run_id=events.object_id AND item_id=?)`
	}
	args := []any{a.EventSeq, a.Subject}
	if workerStarted != "0" {
		args = append(args, a.Subject)
	}
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE seq=? AND (
	 (object_type='item' AND object_id=? AND (kind IN ('drain.item-fault-cleared','drain.obstacle-hold-cleared','drain.operator-hold-cleared','item.wait-released')
	  OR (kind='land.landing' AND json_extract(payload,'$.result')='landed'))) OR (`+workerStarted+`)))`, args...).Scan(&found)
	return found, err
}

func evalBriefsCoveredForFlaggedClusters(
	r *store.Reader,
	cycleID string,
	latestByKind map[string]map[string]any,
	allByKind map[string][]map[string]any,
) (bool, string, string) {
	scanObj, ok := latestByKind["cluster_scan"]
	if !ok {
		return false, "cluster_scan evidence is missing", "record cluster_scan evidence first"
	}
	rawClusters, _ := scanObj["clusters"].([]any)
	var flagged []string
	for _, item := range rawClusters {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		met, _ := m["threshold_met"].(bool)
		if !met {
			continue
		}
		fp, _ := m["fingerprint"].(string)
		if fp != "" {
			flagged = append(flagged, fp)
		}
	}
	if len(flagged) == 0 {
		return true, "", ""
	}

	covered := map[string]bool{}
	for _, briefObj := range allByKind["brainstorm_brief"] {
		if fp, _ := briefObj["fingerprint"].(string); fp != "" {
			covered[fp] = true
		}
	}

	var missing []string
	for _, fp := range flagged {
		if covered[fp] {
			continue
		}
		// Check persisted brainstorm_briefs table for an open brief or one emitted for this cycle.
		var count int
		if err := r.QueryRow(
			`SELECT count(*) FROM brainstorm_briefs WHERE fingerprint = ? AND (status = 'open' OR cycle_id = ?)`,
			fp, cycleID,
		).Scan(&count); err == nil && count > 0 {
			continue
		}
		missing = append(missing, fp)
	}
	if len(missing) > 0 {
		return false,
			fmt.Sprintf("flagged cluster(s) lack a Brainstorm Brief: %s", strings.Join(missing, ", ")),
			"emit and record a brainstorm_brief for every cluster meeting the threshold"
	}
	return true, "", ""
}

func evalBriefsValid(r *store.Reader, cycleID string, allByKind map[string][]map[string]any) (bool, string, string) {
	for _, briefObj := range allByKind["brainstorm_brief"] {
		raw, err := json.Marshal(briefObj)
		if err != nil {
			return false, fmt.Sprintf("malformed brainstorm_brief evidence: %v", err), "record a valid brainstorm_brief JSON payload"
		}
		var b BrainstormBrief
		if err := json.Unmarshal(raw, &b); err != nil {
			return false, fmt.Sprintf("decoding brainstorm_brief evidence: %v", err), "record a valid brainstorm_brief JSON payload"
		}
		if err := ValidateBrief(b); err != nil {
			return false, fmt.Sprintf("invalid brainstorm_brief %q: %v", b.BriefID, err), "ensure brief has >=2 options, primary evidence pointers, and a single owner question"
		}
	}
	// Also validate any briefs persisted for this cycle in brainstorm_briefs.
	rows, err := r.Query(`SELECT brief_json FROM brainstorm_briefs WHERE cycle_id = ?`, cycleID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				continue
			}
			var b BrainstormBrief
			if err := json.Unmarshal([]byte(raw), &b); err != nil {
				return false, fmt.Sprintf("corrupt persisted brainstorm_brief: %v", err), "re-emit valid brainstorm_brief"
			}
			if err := ValidateBrief(b); err != nil {
				return false, fmt.Sprintf("invalid persisted brainstorm_brief %q: %v", b.BriefID, err), "ensure brief meets structural requirements"
			}
		}
	}
	return true, "", ""
}

func loadCycleTx(r *store.Reader, cycleID string) (Cycle, error) {
	row := r.QueryRow(
		`SELECT cycle_id, loop_id, charter, state, trigger_payload, config_json, started_at, verified_at, closed_at, closed_by, escalation_reason
		 FROM audit_cycles WHERE cycle_id = ?`,
		cycleID,
	)
	c, err := scanCycle(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Cycle{}, fmt.Errorf("loops: cycle %q not found", cycleID)
	}
	return c, err
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCycle(sc rowScanner) (Cycle, error) {
	var (
		c          Cycle
		trigStr    string
		cfgStr     string
		verifiedAt sql.NullInt64
		closedAt   sql.NullInt64
	)
	if err := sc.Scan(
		&c.CycleID, &c.LoopID, &c.Charter, &c.State,
		&trigStr, &cfgStr, &c.StartedAt,
		&verifiedAt, &closedAt, &c.ClosedBy, &c.EscalationReason,
	); err != nil {
		return Cycle{}, err
	}
	c.TriggerPayload = json.RawMessage(trigStr)
	if err := json.Unmarshal([]byte(cfgStr), &c.Config); err != nil {
		return Cycle{}, fmt.Errorf("loops: decoding stored config for cycle %s: %w", c.CycleID, err)
	}
	if verifiedAt.Valid {
		v := verifiedAt.Int64
		c.VerifiedAt = &v
	}
	if closedAt.Valid {
		v := closedAt.Int64
		c.ClosedAt = &v
	}
	return c, nil
}

func loadEvidenceTx(r *store.Reader, cycleID string) ([]Evidence, error) {
	rows, err := r.Query(
		`SELECT evidence_id, cycle_id, kind, payload_json, recorded_at
		 FROM audit_evidence WHERE cycle_id = ? ORDER BY evidence_id ASC`,
		cycleID,
	)
	if err != nil {
		return nil, fmt.Errorf("loops: loading evidence for cycle %s: %w", cycleID, err)
	}
	defer rows.Close()
	var out []Evidence
	for rows.Next() {
		var ev Evidence
		var payloadStr string
		if err := rows.Scan(&ev.EvidenceID, &ev.CycleID, &ev.Kind, &payloadStr, &ev.RecordedAt); err != nil {
			return nil, err
		}
		ev.Payload = json.RawMessage(payloadStr)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func missingEvidenceFields(obj map[string]any, fields []string) []string {
	var missing []string
	for _, f := range fields {
		v, ok := obj[f]
		if !ok || !isValuePresent(v) {
			missing = append(missing, f)
		}
	}
	return missing
}

func isValuePresent(v any) bool {
	if v == nil {
		return false
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t) != ""
	case []any:
		return true
	case map[string]any:
		return true
	default:
		return true
	}
}

func isValueNonEmpty(v any) bool {
	if v == nil {
		return false
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t) != ""
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	default:
		return true
	}
}

func valuesEqual(a, b any) bool {
	if af, ok := toNumericOrTime(a); ok {
		if bf, ok := toNumericOrTime(b); ok {
			return math.Abs(af-bf) < 1e-9
		}
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

func toNumericOrTime(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case string:
		if ts, err := time.Parse(time.RFC3339Nano, t); err == nil {
			return float64(ts.UnixMilli()), true
		}
		if ts, err := time.Parse(time.RFC3339, t); err == nil {
			return float64(ts.UnixMilli()), true
		}
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func extractStringSlice(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func hasScratchCitation(s string) bool {
	return strings.Contains(s, "$YOLO_DURABLE_DIR") || strings.Contains(s, ".yolo/durable/")
}

func tableExists(r *store.Reader, name string) bool {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	return err == nil && n > 0
}

func makeCycleID(loopID string, startedAt int64, payload []byte) string {
	h := sha256.New()
	h.Write([]byte(loopID))
	h.Write([]byte(strconv.FormatInt(startedAt, 10)))
	h.Write(payload)
	sum := hex.EncodeToString(h.Sum(nil))[:8]
	return fmt.Sprintf("cycle-%s-%d-%s", loopID, startedAt, sum)
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

// closeOutcome returns the verified outcome recorded on loop.cycle.closed: the
// latest findings_packet outcome when one exists, otherwise "closed".
func closeOutcome(r *store.Reader, cycleID string) string {
	var raw string
	err := r.QueryRow(
		`SELECT payload_json FROM audit_evidence WHERE cycle_id = ? AND kind = 'findings_packet' ORDER BY evidence_id DESC LIMIT 1`,
		cycleID,
	).Scan(&raw)
	if err != nil {
		return "closed"
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return "closed"
	}
	if o, _ := obj["outcome"].(string); o != "" {
		return o
	}
	return "closed"
}

var runEfficiencyFindingFields = []string{"scope", "target_project", "dedupe_key", "summary", "evidence", "estimated_savings", "disposition"}

// evalRunEfficiencyChecks enforces the run-efficiency evidence contract. The
// zero-run exception applies only to a manual invocation on a fresh store. Every
// packet field is type-checked before it is trusted: a malformed field is a
// failure, never a silent zero or an empty list.
func evalRunEfficiencyChecks(r *store.Reader, cycle Cycle, triggerObj map[string]any, latest map[string]map[string]any) []CheckpointFailure {
	var out []CheckpointFailure
	fail := func(id, reason, hint string) {
		out = append(out, CheckpointFailure{ID: "run-efficiency." + id, Kind: "postcondition", Reason: reason, Hint: hint})
	}

	metrics, hasMetrics := latest["window_metrics"]
	packet, hasPacket := latest["findings_packet"]
	routing, hasRouting := latest["routing_receipts"]
	if !hasMetrics || !hasPacket || !hasRouting {
		fail("evidence-missing", "window_metrics, findings_packet, and routing_receipts must all be recorded",
			"record each run-efficiency evidence kind before close")
		return out
	}
	runsAnalyzed, ok := nonNegativeInt(metrics["runs_analyzed"])
	if !ok {
		fail("runs-analyzed", "window_metrics.runs_analyzed must be a non-negative integer",
			"record runs_analyzed as a JSON number")
		return out
	}
	if msg := windowMetricsFailure(metrics); msg != "" {
		fail("window-metrics", msg, "record every window_metrics field with its documented type")
		return out
	}
	outcome, ok := packet["outcome"].(string)
	if !ok {
		fail("outcome", "findings_packet.outcome must be a string", "record outcome findings-routed or no-change")
		return out
	}
	reason := ""
	if raw, present := packet["no_change_reason"]; present && raw != nil {
		s, isString := raw.(string)
		if !isString {
			fail("no-change-reason", "findings_packet.no_change_reason must be a string", "record no_change_reason as text")
			return out
		}
		reason = s
	}
	findings, ok := packet["findings"].([]any)
	if !ok {
		fail("findings-shape", "findings_packet.findings must be an array",
			"record findings as a JSON array (empty when there are none)")
		return out
	}
	receipts, ok := routing["receipts"].([]any)
	if !ok {
		fail("receipts-shape", "routing_receipts.receipts must be an array", "record receipts as a JSON array")
		return out
	}

	zeroRunManual := runsAnalyzed == 0 && isManualFreshStore(r, cycle, triggerObj)
	if runsAnalyzed == 0 && !zeroRunManual {
		fail("window-analyzed", "window_metrics.runs_analyzed must be > 0 for an automated window",
			"widen the window to at least one terminal run or leave the cycle open")
	}
	if zeroRunManual && (outcome != "no-change" || strings.TrimSpace(reason) != "no completed runs in window") {
		fail("zero-run-no-change", "a zero-run manual cycle may close only as no-change with reason \"no completed runs in window\"",
			"record findings_packet with outcome no-change and that exact no_change_reason")
	}
	if outcome != "findings-routed" && outcome != "no-change" {
		fail("outcome", fmt.Sprintf("findings_packet.outcome %q must be findings-routed or no-change", outcome),
			"record outcome findings-routed or no-change")
	}
	if len(findings) == 0 && strings.TrimSpace(reason) == "" {
		fail("no-change-reason", "an empty findings packet requires a non-empty no_change_reason",
			"record no_change_reason explaining why the window yields no actionable finding")
	}
	if outcome == "no-change" && len(findings) > 0 {
		fail("no-change-findings", "outcome no-change must not carry findings", "route the findings or record an empty packet")
	}

	byKey := map[string]map[string]any{}
	for _, rc := range asObjects(receipts) {
		if key := receiptString(rc, "dedupe_key"); key != "" {
			byKey[key] = rc
		}
	}
	for i, f := range findings {
		fo, ok := f.(map[string]any)
		if !ok {
			fail("finding-shape", fmt.Sprintf("findings[%d] is not an object", i), "record each finding as a JSON object")
			continue
		}
		if missing := missingEvidenceFields(fo, runEfficiencyFindingFields); len(missing) > 0 {
			fail("finding-fields", fmt.Sprintf("findings[%d] missing field(s): %s", i, strings.Join(missing, ", ")),
				"record scope, target_project, dedupe_key, summary, evidence, estimated_savings, and disposition")
			continue
		}
		if scope := receiptString(fo, "scope"); scope != "self" && scope != "external" {
			fail("finding-scope", fmt.Sprintf("findings[%d].scope %q must be self or external", i, scope), "use scope self or external")
		}
		if !hasQuantitativeEvidence(fo["evidence"]) {
			fail("finding-evidence", fmt.Sprintf("findings[%d] lacks quantitative evidence", i),
				"cite a measured number (runs, seconds, USD, counts) in evidence")
		}
		key := receiptString(fo, "dedupe_key")
		rc, ok := byKey[key]
		if !ok {
			fail("receipt-missing", fmt.Sprintf("findings[%d] (%s) has no routing receipt", i, key),
				"record a routing_receipts entry with this dedupe_key")
			continue
		}
		if msg := receiptFailure(r, cycle.CycleID, key, rc); msg != "" {
			fail("receipt-invalid", msg, "file the finding, or record a durable brief entry for it")
		}
	}
	return out
}

// receiptFailure returns a non-empty reason when a routing receipt cannot satisfy close.
// A receipt satisfies close in one of two ways only:
//   - filed, commented or proposed, with status equal to the action and a named destination and external_id;
//   - recorded-in-brief, pointing at a brief entry retained for this cycle whose fingerprint is the
//     finding's dedupe key. Degraded routes (filing-failed, sink-failed, skipped, already-open) use
//     this form, so naming a failure status never satisfies close on its own.
func receiptFailure(r *store.Reader, cycleID, key string, rc map[string]any) string {
	action := receiptString(rc, "action")
	status := receiptString(rc, "status")
	switch action {
	case "filed", "commented":
		if status != action {
			return fmt.Sprintf("receipt %s action %s needs status %q, got %q; a failed or unknown status cannot satisfy close", key, action, action, status)
		}
		if receiptString(rc, "destination") == "" {
			return fmt.Sprintf("receipt %s action %s requires destination", key, action)
		}
		if receiptString(rc, "external_id") == "" {
			return fmt.Sprintf("receipt %s action %s requires external_id", key, action)
		}
		return ""
	case "proposed":
		if status != action {
			return fmt.Sprintf("receipt %s action proposed needs status \"proposed\", got %q; a failed or unknown status cannot satisfy close", key, status)
		}
		if receiptString(rc, "destination") == "" {
			return fmt.Sprintf("receipt %s action proposed requires destination", key)
		}
		if receiptString(rc, "external_id") == "" {
			return fmt.Sprintf("receipt %s action proposed requires external_id", key)
		}
		return ""
	case "recorded-in-brief":
		briefID := receiptString(rc, "brief_id")
		if briefID == "" {
			return fmt.Sprintf("receipt %s recorded-in-brief requires brief_id", key)
		}
		var fingerprint string
		if err := r.QueryRow(`SELECT fingerprint FROM brainstorm_briefs WHERE brief_id = ? AND cycle_id = ?`, briefID, cycleID).Scan(&fingerprint); err != nil {
			return fmt.Sprintf("receipt %s brief_id %q has no durable brief entry for this cycle", key, briefID)
		}
		if fingerprint != key {
			return fmt.Sprintf("receipt %s brief_id %q is retained for a different finding", key, briefID)
		}
		return ""
	default:
		return fmt.Sprintf("receipt %s action %q is not a valid route", key, action)
	}
}

// windowMetricsFailure type-checks every window_metrics field the design names. A
// missing field is caught by the generic evidence check; a present field of the wrong
// type (for example the string "unknown") must refuse close here.
func windowMetricsFailure(metrics map[string]any) string {
	for _, f := range []string{"window_start_run_id", "window_end_run_id"} {
		if _, ok := metrics[f].(string); !ok {
			return fmt.Sprintf("window_metrics.%s must be a string", f)
		}
	}
	for _, f := range []string{"timeout_count"} {
		if _, ok := nonNegativeInt(metrics[f]); !ok {
			return fmt.Sprintf("window_metrics.%s must be a non-negative integer", f)
		}
	}
	if _, ok := metrics["churn_items"].([]any); !ok {
		if _, ok := nonNegativeInt(metrics["churn_items"]); !ok {
			return "window_metrics.churn_items must be an array or a non-negative integer"
		}
	}
	if spend, ok := metrics["total_spend_usd"].(float64); !ok || spend < 0 {
		return "window_metrics.total_spend_usd must be a non-negative number"
	}
	if _, ok := metrics["top_bash_hotspots"].([]any); !ok {
		return "window_metrics.top_bash_hotspots must be an array"
	}
	return ""
}

// receiptString returns a string field, or "" when it is absent or not a string.
func receiptString(obj map[string]any, field string) string {
	s, _ := obj[field].(string)
	return strings.TrimSpace(s)
}

// nonNegativeInt accepts a JSON number that is a whole, non-negative count.
func nonNegativeInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f < 0 || f != float64(int(f)) {
		return 0, false
	}
	return int(f), true
}

// isManualFreshStore reports a manual invocation with no prior closed cycle and no terminal runs.
func isManualFreshStore(r *store.Reader, cycle Cycle, triggerObj map[string]any) bool {
	if inv, _ := triggerObj["invocation"].(string); inv != "manual" {
		return false
	}
	var closed, terminal int
	if err := r.QueryRow(`SELECT count(*) FROM audit_cycles WHERE loop_id = ? AND state = 'closed'`, cycle.LoopID).Scan(&closed); err != nil || closed > 0 {
		return false
	}
	var runsTable int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'runs'`).Scan(&runsTable); err != nil {
		return false
	}
	if runsTable > 0 {
		if err := r.QueryRow(`SELECT count(*) FROM runs WHERE state NOT IN ('running', 'staged', 'stopping')`).Scan(&terminal); err != nil || terminal > 0 {
			return false
		}
	}
	return true
}

// hasQuantitativeEvidence accepts a measured number or a string carrying a digit.
func hasQuantitativeEvidence(v any) bool {
	switch t := v.(type) {
	case float64:
		return true
	case string:
		return strings.ContainsAny(t, "0123456789")
	case []any:
		return slices.ContainsFunc(t, hasQuantitativeEvidence)
	case map[string]any:
		for _, x := range t {
			if hasQuantitativeEvidence(x) {
				return true
			}
		}
	}
	return false
}

func asObjects(v any) []map[string]any {
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// startOrResumeCycle starts a cycle, or resumes the already-open cycle that won the
// single-open-cycle guard. In-process audit runners re-run against the same open
// cycle after a refusal, so the loser resumes the winner's row instead of failing.
func startOrResumeCycle(ctx context.Context, s *store.Store, cfg Config, triggerPayload json.RawMessage, now time.Time) (Cycle, error) {
	cycle, err := StartCycle(ctx, s, cfg, triggerPayload, now)
	var active *CycleAlreadyOpenError
	if errors.As(err, &active) {
		return GetCycle(ctx, s, active.CycleID)
	}
	return cycle, err
}
