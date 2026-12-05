package capacity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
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
}

// PassInput carries the post-pass lane counts and held ordinary item reasons
// in queue/plan order.
type PassInput struct {
	LaneCap        int
	ActiveOrdinary int
	ActiveExpress  int
	HeldReasons    []string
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
	}
}

// ClassifyHoldReason maps a raw drain hold reason onto ClosedIdleReasons.
func ClassifyHoldReason(reason string) string {
	r := baseReason(strings.TrimSpace(reason))
	switch r {
	case ReasonNoEligibleWork, "no-eligible-work":
		return ReasonNoEligibleWork

	case "trunk-broken", "trunk-unproved", "red-cap", "trunk-path-dirty",
		"trunk-rewritten", "release-mode", "fixer-package-busy",
		"obstacle-trunk", "over-budget-throttle", "unrelated-failure-stop",
		"conflict-repair-staging-failed":
		return ReasonTrunkRepairLock

	case "shared-path-held", "fence-overlap", "fork-held", "no-fence",
		"boundary-scope-escape", "node-scope-outside-fence",
		"held behind release cutoff", "exclusive-busy", "exclusive-active",
		"exclusive-waiting", "worktree-bound", "waits on a desk",
		"waits on the document's desk":
		return ReasonPathFence

	case "blocked", "waits-on-pieces", "awaits-rewrite",
		"design-under-comment", "tooling-defect", "live-proof-owed",
		"upstream-live-failed", "pi-extensions-build-failed",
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
	if strings.HasPrefix(reason, "held behind release cutoff ") {
		return "held behind release cutoff"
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

// ReadLast reads the most recent drain.capacity event payload from r.
func ReadLast(r *store.Reader) (Summary, bool, error) {
	var raw string
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, EventKind).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Summary{}, false, nil
	}
	if err != nil {
		return Summary{}, false, fmt.Errorf("reading last %s event: %w", EventKind, err)
	}
	var s Summary
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return Summary{}, false, fmt.Errorf("decoding last %s event: %w", EventKind, err)
	}
	return s, true, nil
}

// RecordIfChangedTx appends a drain.capacity event inside tx only when summary
// differs from the last recorded drain.capacity event.
func RecordIfChangedTx(tx *store.Tx, summary Summary, at time.Time) (bool, error) {
	last, ok, err := ReadLast(tx.Reader())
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
	if _, err := tx.Append(event.Event{
		Kind:       EventKind,
		ObjectType: "drain",
		ObjectID:   &subject,
		At:         at.UTC(),
		Payload:    raw,
	}); err != nil {
		return false, fmt.Errorf("appending %s event: %w", EventKind, err)
	}
	return true, nil
}

// RecordIfChanged opens storePath, checks if summary differs from the last
// recorded drain.capacity event (reading first without a write lock), and
// appends a new event only on change.
func RecordIfChanged(ctx context.Context, storePath string, summary Summary, at time.Time) (bool, error) {
	rs, err := store.OpenRead(ctx, storePath)
	if err == nil {
		var unchanged bool
		rerr := rs.ReadTx(ctx, func(r *store.Reader) error {
			last, ok, err := ReadLast(r)
			if err != nil {
				return err
			}
			unchanged = ok && Equal(last, summary)
			return nil
		})
		rs.Close()
		if rerr == nil && unchanged {
			return false, nil
		}
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return false, fmt.Errorf("opening store for %s: %w", EventKind, err)
	}
	defer s.Close()

	var recorded bool
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		recorded, err = RecordIfChangedTx(tx, summary, at)
		return err
	}); err != nil {
		return false, err
	}
	return recorded, nil
}
