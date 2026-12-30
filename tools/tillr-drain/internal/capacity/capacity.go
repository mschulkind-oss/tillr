package capacity

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
)

// EventKind is the store event kind for per-pass slot capacity attribution.
const EventKind = "drain.capacity"

func init() {
	if err := event.Register(EventKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// Closed set of idle reason keys for drain.capacity events.
const (
	ReasonTrunkRepairLock = "trunk_repair_lock"
	ReasonPathFence       = "path_fence"
	ReasonDependencyWait  = "dependency_wait"
	ReasonOwnerWait       = "owner_wait"
	ReasonBackendAlarm    = "backend_alarm"
	ReasonNoEligibleWork  = "no_eligible_work"
	ReasonOther           = "other"
)

// ClosedIdleReasons lists the exact closed key set for IdleReasons.
var ClosedIdleReasons = []string{
	ReasonTrunkRepairLock,
	ReasonPathFence,
	ReasonDependencyWait,
	ReasonOwnerWait,
	ReasonBackendAlarm,
	ReasonNoEligibleWork,
	ReasonOther,
}

// Summary is the JSON payload for drain.capacity events.
type Summary struct {
	LaneCap        int            `json:"lane_cap"`
	ActiveOrdinary int            `json:"active_ordinary"`
	ActiveExpress  int            `json:"active_express"`
	IdleReasons    map[string]int `json:"idle_reasons"`
	AIMDState      string         `json:"aimd_state,omitempty"`
}

// PassInput carries the post-pass lane counts and held ordinary item reasons
// in queue/plan order.
type PassInput struct {
	LaneCap        int
	ActiveOrdinary int
	ActiveExpress  int
	HeldReasons    []string
	AIMDState      string
}

// Compute returns a Summary over ClosedIdleReasons, guaranteeing
// sum(idle_reasons) == max(0, lane_cap - active_ordinary) in every pass state.
func Compute(in PassInput) Summary {
	laneCap := max(0, in.LaneCap)
	activeOrd := max(0, in.ActiveOrdinary)
	activeExp := max(0, in.ActiveExpress)

	reasons := make(map[string]int, len(ClosedIdleReasons))
	for _, k := range ClosedIdleReasons {
		reasons[k] = 0
	}

	idle := max(0, laneCap-activeOrd)
	for _, raw := range in.HeldReasons {
		if idle == 0 {
			break
		}
		reasons[ClassifyHoldReason(raw)]++
		idle--
	}
	if idle > 0 {
		reasons[ReasonNoEligibleWork] += idle
	}

	return Summary{
		LaneCap:        laneCap,
		ActiveOrdinary: activeOrd,
		ActiveExpress:  activeExp,
		IdleReasons:    reasons,
		AIMDState:      in.AIMDState,
	}
}

// ClassifyHoldReason maps a raw drain hold reason onto ClosedIdleReasons.
func ClassifyHoldReason(reason string) string {
	r := baseReason(strings.TrimSpace(reason))
	switch r {
	case ReasonNoEligibleWork, "no-eligible-work":
		return ReasonNoEligibleWork

	case "trunk-broken", "trunk-unproved", "red-cap", "trunk-path-dirty",
		"trunk-rewritten", "fixer-package-busy",
		"obstacle-trunk", "over-budget-throttle", "unrelated-failure-stop",
		"conflict-repair-staging-failed":
		return ReasonTrunkRepairLock

	case "shared-path-held", "fence-overlap", "fork-held", "no-fence",
		"boundary-scope-escape", "node-scope-outside-fence",
		"held behind milestone cutoff", "exclusive-busy", "exclusive-active",
		"exclusive-waiting", "worktree-bound", "waits on a desk",
		"waits on the document's desk":
		return ReasonPathFence

	case "blocked", "waits-on-pieces", "awaits-rewrite",
		"design-under-comment", "tooling-defect", "live-proof-owed",
		"upstream-live-failed",
		"diagnosis-ticket-held", "diagnosis-fleet-suspended",
		"awaiting-replan":
		return ReasonDependencyWait

	case "owner-only-owed", "conflict-owner", "not-ready",
		"question-open", "question-blocked", "question-blocked-external",
		"dependency-cycle", "obstacle-access", "obstacle-owner",
		"blocker-landing-not-on-trunk", "design-doc-missing",
		"prose-criteria-count", "retry-judged", "retry-unjudged",
		"retry-stale", "no-policy", "icebox",
		"awaiting-oq-qm2", "awaiting-oq-qm3",
		"judge-defective", "question-removed":
		return ReasonOwnerWait

	case "backend-window", "backend-closed", "backend-missing",
		"seat-unmapped", "judge-backend-unavailable",
		"infrastructure-repeat", "run-infra-exhausted":
		return ReasonBackendAlarm

	default:
		return ReasonOther
	}
}

func baseReason(reason string) string {
	if strings.HasPrefix(reason, "held behind milestone cutoff ") {
		return "held behind milestone cutoff"
	}
	if i := strings.Index(reason, ": "); i >= 0 {
		return reason[:i]
	}
	return reason
}

// Equal reports whether two Summaries are identical across counts and all seven
// closed idle reason keys.
func Equal(a, b Summary) bool {
	if a.LaneCap != b.LaneCap || a.ActiveOrdinary != b.ActiveOrdinary || a.ActiveExpress != b.ActiveExpress {
		return false
	}
	for _, k := range ClosedIdleReasons {
		if a.IdleReasons[k] != b.IdleReasons[k] {
			return false
		}
	}
	return true
}

// ReadLast reads the most recent drain.capacity sample from the telemetry.db
// beside storePath. A missing telemetry.db reads as no prior sample.
func ReadLast(ctx context.Context, storePath string) (Summary, bool, error) {
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		return Summary{}, false, fmt.Errorf("opening telemetry for %s: %w", EventKind, err)
	}
	defer r.Close()
	sample, ok, err := r.Latest(ctx, EventKind)
	if err != nil {
		return Summary{}, false, fmt.Errorf("reading last %s sample: %w", EventKind, err)
	}
	if !ok {
		return Summary{}, false, nil
	}
	var s Summary
	if err := json.Unmarshal(sample.Payload, &s); err != nil {
		return Summary{}, false, fmt.Errorf("decoding last %s sample: %w", EventKind, err)
	}
	return s, true, nil
}

// RecordIfChanged appends a drain.capacity sample to telemetry.db beside storePath
// only when summary differs from the last recorded sample. It never writes state.db.
func RecordIfChanged(ctx context.Context, storePath string, summary Summary, at time.Time) (bool, error) {
	last, ok, err := ReadLast(ctx, storePath)
	if err != nil {
		return false, err
	}
	if ok && Equal(last, summary) {
		return false, nil
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return false, fmt.Errorf("encoding %s payload: %w", EventKind, err)
	}
	subject := "drain"
	if _, err := telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
		TS:         at.UTC().UnixMilli(),
		Kind:       EventKind,
		ObjectType: "drain",
		ObjectID:   subject,
		SubjectKey: subject,
		Payload:    raw,
	}); err != nil {
		return false, fmt.Errorf("appending %s sample: %w", EventKind, err)
	}
	return true, nil
}
