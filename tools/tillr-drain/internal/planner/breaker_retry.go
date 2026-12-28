package planner

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const BreakerRetrySpentKind = "drain.breaker-retry-spent"

func init() {
	if err := event.Register(BreakerRetrySpentKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

type BreakerBinding struct {
	EditRevision int                            `json:"edit_revision"`
	Generation   runhistory.CircuitBreakerReset `json:"generation"`
	RunID        string                         `json:"run_id,omitempty"`
	HeadSHA      string                         `json:"head_sha,omitempty"`
	BaseSHA      string                         `json:"base_sha,omitempty"`
}

type BreakerRetry struct {
	Binding    BreakerBinding        `json:"binding"`
	Findings   []run.MechanicFinding `json:"findings"`
	RefusalSeq int64                 `json:"refusal_seq"`
}

type BreakerRetrySpent struct {
	MechanicRunID string `json:"mechanic_run_id"`
	RetryRunID    string `json:"retry_run_id"`
}

func ReadBreakerBinding(r *store.Reader, id string) (BreakerBinding, []runhistory.BreakerRefusal, error) {
	states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
	if err != nil {
		return BreakerBinding{}, nil, err
	}
	rev, err := item.CurrentEditRevision(r, id)
	if err != nil {
		return BreakerBinding{}, nil, err
	}
	state := states[id]
	binding := BreakerBinding{EditRevision: rev, Generation: state.Reset}
	var latest runhistory.BreakerRefusal
	for _, refusal := range state.Refusals {
		if refusal.Seq > latest.Seq {
			latest = refusal
		}
	}
	if !latest.Restart && latest.Step != runhistory.RefusalReverted && latest.Step != runhistory.RefusalLiveRun &&
		latest.BaseSHA != "" && latest.HeadSHA != "" && latest.BaseSHA != latest.HeadSHA {
		binding.RunID, binding.HeadSHA, binding.BaseSHA = latest.RunID, latest.HeadSHA, latest.BaseSHA
		if latest.WriterRunID != "" {
			binding.RunID = latest.WriterRunID
		}
	}
	return binding, state.Refusals, nil
}

func MatchBreakerFinding(r *store.Reader, id string, findings []run.MechanicFinding, refusals []runhistory.BreakerRefusal) (int64, error) {
	for _, finding := range findings {
		if !finding.Valid() {
			return 0, nil
		}
	}
	var match int64
	for _, refusal := range refusals {
		if refusal.Seq <= match {
			continue
		}
		unstructured := len(refusal.Criteria) == 0 && len(refusal.Checks) == 0
		for _, finding := range findings {
			if (finding.Criterion != "" && slices.Contains(refusal.Criteria, finding.Criterion)) ||
				(finding.Check != "" && (slices.Contains(refusal.Checks, finding.Check) || (unstructured && finding.Check == refusal.Step))) {
				match = refusal.Seq
				break
			}
			// A prose judge refusal names no structured criterion. Allow the mechanic
			// to identify one from the item, but never override a structured refusal.
			if unstructured && refusal.Step == runhistory.RefusalVerifyNotDone && refusal.JudgeOrReview && finding.Criterion != "" {
				var declared bool
				if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM item_criteria WHERE item_id = ? AND criterion_id = ?)`, id, finding.Criterion).Scan(&declared); err != nil {
					return 0, err
				}
				if declared {
					match = refusal.Seq
					break
				}
			}
		}
	}
	return match, nil
}

func (b BreakerBinding) Mismatch(current BreakerBinding) string {
	switch {
	case b.EditRevision != current.EditRevision:
		return "item edit revision changed"
	case b.Generation != current.Generation:
		return "breaker generation changed"
	case b != current:
		return "reviewed commit changed"
	default:
		return ""
	}
}

// CheckBreakerRetry checks the stored verdict, not a copy supplied by the staging claim.
func CheckBreakerRetry(r *store.Reader, id, mechanicRunID string, expected *BreakerBinding) (string, error) {
	var raw string
	err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.run_id')=? ORDER BY seq DESC LIMIT 1`, BreakerTriageKind, id, mechanicRunID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "mechanic authorization not recorded", nil
	}
	if err != nil {
		return "", err
	}
	var t BreakerTriage
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return "", err
	}
	if t.Disposition != runrecovery.StateRetryWithBrief || t.Retry == nil || t.Retry.RefusalSeq <= 0 {
		return "mechanic retry has no bound authorization", nil
	}
	if expected == nil || *expected != t.Retry.Binding {
		return "staged retry binding differs from authorization", nil
	}
	binding, refusals, err := ReadBreakerBinding(r, id)
	if err != nil {
		return "", err
	}
	if reason := t.Retry.Binding.Mismatch(binding); reason != "" {
		return reason, nil
	}
	i := slices.IndexFunc(refusals, func(f runhistory.BreakerRefusal) bool { return f.Seq == t.Retry.RefusalSeq })
	if i < 0 {
		return "matched refusal is no longer in the breaker generation", nil
	}
	match, err := MatchBreakerFinding(r, id, t.Retry.Findings, refusals[i:i+1])
	if err != nil {
		return "", err
	}
	if match == 0 {
		return "matched refusal is no longer in the breaker generation", nil
	}
	var spent bool
	err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.mechanic_run_id')=?)`, BreakerRetrySpentKind, id, mechanicRunID).Scan(&spent)
	if spent {
		return "mechanic retry already spent", err
	}
	return "", err
}

func (t BreakerTriage) RetryBrief() string {
	var b strings.Builder
	b.WriteString(t.Diagnosis)
	for _, finding := range t.Retry.Findings {
		name := finding.Criterion
		if name == "" {
			name = finding.Check
		}
		fmt.Fprintf(&b, "\n- %s: %s (%s)", name, finding.Problem, strings.Join(finding.Paths, ", "))
	}
	return b.String()
}
