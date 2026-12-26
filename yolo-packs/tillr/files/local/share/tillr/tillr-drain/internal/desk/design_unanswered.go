package desk

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/steps"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const DesignUnansweredKind = "drain.design-unanswered"

func init() {
	if err := event.Register(DesignUnansweredKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// DesignUnanswered is drain.design-unanswered's payload: one design run that ended
// without answering its conflict, how it ended, and whether the loop raised the conflict
// again for it. Records written before the ruling of 2026-11-17 also carry the fields of
// the removed input-change and trunk-suspect rules; they are read only to recognize the
// owner holds that rule wrote.
type DesignUnanswered struct {
	ConflictID string   `json:"conflict_id"`
	ItemID     string   `json:"item_id"`
	RunID      string   `json:"run_id"`
	Outcome    string   `json:"outcome"`
	Changes    []string `json:"changes"`
	Reraised   bool     `json:"reraised"`
	// BaseSHA is the design run's base.
	BaseSHA string `json:"base_sha,omitempty"`
	// FailingChecks are the fast-gate checks that refused the run's candidate, when the
	// gate refused it.
	FailingChecks []string `json:"failing_checks,omitempty"`
	// TrunkSuspect and TrunkReraised are the removed trunk-suspect rule's records.
	TrunkSuspect  bool `json:"trunk_suspect,omitempty"`
	TrunkReraised bool `json:"trunk_reraised,omitempty"`
	// Misread records a committed design answer the settlement read, before 2026-11-17,
	// as no amendment or a removed block (settleMisreadDesignAnswers).
	Misread bool `json:"misread,omitempty"`
	// Uncounted records an owner hold the removed count wrote, raised again for the
	// design seat by the ruling of 2026-11-17.
	Uncounted bool `json:"uncounted,omitempty"`
	// Cause and Key are the ending's cause and evidence key (DesignEndingKey), and Repeat
	// and RepeatOf record an identical repeat the loop sent to the owner instead of the
	// design seat, naming the earlier design run it repeated (design_repeat.go). Records
	// written before keys existed carry neither, and an empty key repeats nothing.
	Cause    string `json:"cause,omitempty"`
	Key      string `json:"key,omitempty"`
	Repeat   bool   `json:"repeat,omitempty"`
	RepeatOf string `json:"repeat_of,omitempty"`
	// InputDigest is ConflictAnswerInputDigest of the answer inputs the ended run received.
	// Records written before it existed carry "".
	InputDigest string `json:"input_digest,omitempty"`
	// CycleCeiling records a contradiction-cycle circuit-breaker hold. It must survive
	// the next pass instead of being mistaken for a legacy removed-count owner hold.
	CycleCeiling   bool                          `json:"cycle_ceiling,omitempty"`
	Contradictions []conflictcheck.Contradiction `json:"contradictions,omitempty"`
	// seq is the record's position in the event log, for ordering across conflicts.
	seq int64
}

type DesignFinding struct {
	Conflict       item.Conflict
	RunID          string
	Interrupted    bool
	Infrastructure bool
	// Uncounted is an owner hold the removed count wrote.
	Uncounted bool
	Outcome   string
	// Base and Checks are the run's base and the fast-gate checks that refused it; Head is
	// the candidate commit the run left, when it left one.
	Base, Head string
	Checks     []string
	// Cause and Key are the ending's (DesignEndingKey); RepeatOf names the earlier design
	// run whose ending this one repeats, when it does.
	Cause, Key, RepeatOf string
	Feedback             string
	// InputDigest is the ended run's ConflictAnswerInputDigest, written on its record.
	InputDigest string
	// CycleSpent is the allowance's launch count when this ending spends the last of it, zero
	// otherwise; CycleSpend is the item's spend text for the hold that ending raises.
	CycleSpent int
	CycleSpend string
}

// DesignRefusal is the subset of a drain.refusal payload that design outcome reading uses.
type DesignRefusal struct {
	Step          string                   `json:"step"`
	Evidence      string                   `json:"evidence"`
	Detail        string                   `json:"detail,omitempty"`
	Checks        []runhistory.EndingCheck `json:"checks,omitempty"`
	DesignBaseSHA string                   `json:"design_base_sha,omitempty"`
	DesignHeadSHA string                   `json:"design_head_sha,omitempty"`
	BaseSHA       string                   `json:"base_sha,omitempty"`
	HeadSHA       string                   `json:"head_sha,omitempty"`
}

// DesignEnding names how a design run ended, for the loop's report line.
func DesignEnding(f DesignFinding) string {
	switch {
	case f.Interrupted:
		return "was interrupted"
	case f.Uncounted:
		return "left an owner hold the removed count wrote"
	}
	return "ended without answering (" + f.Outcome + ")"
}

// DesignReraiseText is the paragraph the conflict gains when it is raised again: what
// ended the design run, and what the next design run has to do about it.
func DesignReraiseText(f DesignFinding) string {
	pinned := ""
	if f.Head != "" {
		pinned = " Its commit " + boundary.ShortSHA(f.Head) + " is pinned at refs/tillr/runs/" + f.RunID + "."
	}
	switch {
	case f.Interrupted:
		return "Design run " + f.RunID + " was interrupted before it answered. Continue its recorded session if available."
	case f.Uncounted:
		return "Design run " + f.RunID + " ended without answering (" + f.Outcome + "), and a count of such runs sent this conflict to the owner. The owner ruled on 2026-11-17 that a design run's outcome is never counted toward the owner, so the conflict is raised again for the design seat."
	case f.Outcome == "refused at "+runhistory.RefusalGate:
		checks := ""
		if len(f.Checks) > 0 {
			checks = " (failing checks: " + strings.Join(f.Checks, ", ") + ")"
		}
		return "Design run " + f.RunID + " was refused at the gate" + checks + "." + pinned + " Fix what the gate refused and commit the answer again." + f.Feedback
	case f.Outcome == "refused at "+runhistory.RefusalNoOp:
		return "Design run " + f.RunID + " committed nothing and named no next actor. A design run either commits its answer, or objects: its report then carries a line `" + triage.DesignNextActorField + ": owner` (a ruling only the owner can make) or `" + triage.DesignNextActorField + ": build` (the block stands as written and the worker builds it)."
	case strings.HasPrefix(f.Outcome, "refused at "):
		feedback := f.Feedback
		if feedback != "" && !strings.HasPrefix(feedback, "\n") {
			feedback = "\n\n" + feedback
		}
		return "Design run " + f.RunID + " was " + f.Outcome + "." + pinned + " A refusal is no attempt: answer the conflict again within the refusal." + feedback
	}
	return "Design run " + f.RunID + " ended without answering this conflict (" + f.Outcome + ")." + pinned + " A killed or failed run is no attempt, so the design seat is dispatched again."
}

// ReadDesignUnanswered answers every drain.design-unanswered record by conflict, oldest
// first.
func ReadDesignUnanswered(r *store.Reader) (map[string][]DesignUnanswered, error) {
	rows, err := r.Query(`SELECT seq, payload FROM events WHERE kind = ? ORDER BY seq`, DesignUnansweredKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]DesignUnanswered{}
	for rows.Next() {
		var raw []byte
		var seq int64
		if err := rows.Scan(&seq, &raw); err != nil {
			return nil, err
		}
		var m DesignUnanswered
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		m.seq = seq
		out[m.ConflictID] = append(out[m.ConflictID], m)
	}
	return out, rows.Err()
}

// DesignOutcome names how the design run ended: the step that refused its candidate,
// when one did, otherwise its terminal state, with the refusal it read.
func DesignOutcome(r *store.Reader, runID, state, cause string) (string, DesignRefusal, error) {
	var raw []byte
	var p DesignRefusal
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, storelog.RefusalKind, runID).Scan(&raw)
	if err == nil {
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", p, err
		}
		if p.Step != "" {
			return "refused at " + p.Step, p, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", p, err
	}
	if cause != "" {
		return "ended " + state + ", " + cause, p, nil
	}
	return "ended " + state, p, nil
}

func DesignGateFeedback(dir, runID string, refusal DesignRefusal) string {
	var b strings.Builder
	if refusal.Detail != "" {
		fmt.Fprintf(&b, "\n\n%s", refusal.Detail)
	}
	checks := refusal.Checks
	if len(checks) == 0 {
		checks = steps.GateFailingChecks(dir, runID)
	}
	for _, check := range checks {
		fmt.Fprintf(&b, "\n\nFailing check %s:\n", check.CheckID)
		log := check.LogRef
		if log != "" && !filepath.IsAbs(log) {
			log = filepath.Join(dir, log)
		}
		if output, err := os.ReadFile(log); err == nil {
			b.Write(output)
		} else {
			fmt.Fprintf(&b, "Output unavailable (%s).", check.LogRef)
		}
	}
	return b.String()
}
