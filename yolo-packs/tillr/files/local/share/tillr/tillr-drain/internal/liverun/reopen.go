package liverun

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// ReopenBy is the actor recorded on the state move that reopens a convicted item.
const ReopenBy = "tillr-drain"

// maxFailureExcerpt bounds the log excerpt a refusal's detail carries; the whole scrubbed
// log stays at LogPath.
const maxFailureExcerpt = 4096

// FailureRefusalPayload is the `drain.refusal` payload of a live-run failure. Its field names are
// the drain's refusalPayload spelling, which the planner reads back as the item's returned
// ending.
type FailureRefusalPayload struct {
	Step          string                   `json:"step"`
	RefusalCauses []storelog.RefusalCause  `json:"refusal_causes"`
	ItemID        string                   `json:"item_id"`
	RedSHA        string                   `json:"red_sha"`
	FailingChecks []string                 `json:"failing_checks"`
	Detail        string                   `json:"detail"`
	Checks        []runhistory.EndingCheck `json:"checks"`
	Evidence      string                   `json:"evidence"`
}

// appendLiveFail records an attributed live-run failure in one transaction: the failing
// drain.live-run event, a not-done verdict on the convicted item's live-run criterion, the
// same item's move from landed back to in-queue, and the drain.refusal that returns it to
// its worker. The landing stays on the trunk; the item repairs forward (OQ-LP3).
func (c *Coordinator) appendLiveFail(ctx context.Context, payload storelog.LiveRunPayload, it OwedItem) error {
	st, err := store.Open(ctx, c.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	now := c.cfg.Now().UTC()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		if err := storelog.AppendLiveRun(tx, payload, now); err != nil {
			return err
		}
		var state string
		if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, it.ItemID).Scan(&state); err != nil {
			return err
		}
		if state != drainmodel.StateLanded {
			return nil
		}
		if err := recordMechanicalNotDone(ctx, tx, payload, it, now); err != nil {
			return err
		}
		if _, err := item.SetStateWithReceipt(ctx, tx, it.ItemID, drainmodel.StateInQueue, now, item.MoveReceipt{
			By:     ReopenBy,
			Reason: fmt.Sprintf("live check %s failed on landed commit %s", payload.CheckID, shortSHA(it.LandedSHA)),
		}); err != nil {
			return err
		}
		return appendFailureRefusal(tx, payload, it, now)
	})
}

func recordMechanicalNotDone(ctx context.Context, tx *store.Tx, run storelog.LiveRunPayload, it OwedItem, now time.Time) error {
	text, class, err := item.LookupCriterion(ctx, tx.Reader(), it.ItemID, it.CriterionID)
	if err != nil {
		return err
	}
	evidence := []string{"live-run:" + run.LiveRunID, "commit:" + it.LandedSHA}
	if run.LogPath != "" {
		evidence = append(evidence, "log:"+run.LogPath)
	}
	body, err := json.Marshal(map[string]any{
		"item_id":        it.ItemID,
		"criterion_id":   it.CriterionID,
		"criterion_hash": item.CriterionHash(text),
		"verdict":        item.VerdictNotDone,
		"claim_class":    class,
		"reason":         fmt.Sprintf("live check %s failed at %s", run.CheckID, run.EvaluatedCommit),
		"evidence":       evidence,
		"evaluated_head": it.LandedSHA,
		"actor_kind":     item.ActorMechanical,
		"actor":          MechanicalActor,
	})
	if err != nil {
		return err
	}
	_, err = item.RecordVerdict(ctx, tx, record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.VerdictRecordKind,
		ID:            run.LiveRunID + "-" + it.ItemID + "-" + it.CriterionID,
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
		CreatedAt:     now,
		Payload:       body,
	})
	return err
}

// appendFailureRefusal appends the drain.refusal that gives the landing's run its live-run
// ending. It is keyed by the run that landed (the one the planner reads the item's endings
// from), or by the item when no landing row names a run.
func appendFailureRefusal(tx *store.Tx, run storelog.LiveRunPayload, it OwedItem, now time.Time) error {
	var runID string
	err := tx.QueryRow(`SELECT COALESCE(run_id, '') FROM landings WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`, it.ItemID).Scan(&runID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	p := FailureRefusal(run, it, runID)
	raw, err := json.Marshal(p)
	if err != nil {
		return drainmodel.Internalf("encoding %s payload: %v", storelog.RefusalKind, err)
	}
	objectType, objectID := "run", runID
	if runID == "" {
		objectType, objectID = "item", it.ItemID
	}
	_, err = tx.Append(event.Event{Kind: storelog.RefusalKind, ObjectType: objectType, ObjectID: &objectID, Payload: raw, At: now})
	return err
}

// FailureRefusal builds the live-run refusal for a failed run of item it. The evidence key
// is the normalized digest of the scrubbed log, so two failures that read the same apart
// from timestamps, hashes and durations are one ending (repeatedEnding).
func FailureRefusal(run storelog.LiveRunPayload, it OwedItem, runID string) FailureRefusalPayload {
	check := runhistory.EndingCheck{CheckID: run.CheckID, LogRef: run.LogPath}
	log := ""
	if run.LogPath != "" {
		if body, err := os.ReadFile(run.LogPath); err == nil {
			log = string(body)
		}
	}
	check.Digest = runhistory.EvidenceDigest(log, runID)
	var detail strings.Builder
	fmt.Fprintf(&detail, "Live check %s failed on landed commit %s (environment %s, exit code %d).", run.CheckID, shortSHA(it.LandedSHA), run.Environment, run.ExitCode)
	if strings.TrimSpace(run.Detail) != "" {
		detail.WriteString("\n" + strings.TrimSpace(run.Detail))
	}
	if excerpt := strings.TrimSpace(tail(log, maxFailureExcerpt)); excerpt != "" {
		detail.WriteString("\n\nLog excerpt:\n" + excerpt)
	}
	checks := []runhistory.EndingCheck{check}
	return FailureRefusalPayload{
		Step:          runhistory.RefusalLiveRun,
		RefusalCauses: []storelog.RefusalCause{},
		ItemID:        it.ItemID,
		RedSHA:        it.LandedSHA,
		FailingChecks: []string{run.CheckID},
		Detail:        detail.String(),
		Checks:        checks,
		Evidence:      runhistory.EndingKey(runhistory.RefusalLiveRun, checks, detail.String(), runID),
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// LogsDir is the directory under a run's scratch directory that holds the failure logs a
// reopened item's worker is briefed with.
const LogsDir = "live.logs"

// StageFailureLogs copies each failing check's scrubbed log into <scratch>/live.logs/ and
// answers the staged paths. A log is named <landed sha>-<check id>.log, as it was retained
// under .tillr/loop/live-logs/; a check with no readable log is skipped, never invented.
func StageFailureLogs(scratch string, checks []runhistory.EndingCheck) ([]string, error) {
	var staged []string
	for _, check := range checks {
		if check.LogRef == "" {
			continue
		}
		body, err := os.ReadFile(check.LogRef)
		if err != nil {
			continue
		}
		dir := filepath.Join(scratch, LogsDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return staged, err
		}
		dst := filepath.Join(dir, filepath.Base(check.LogRef))
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return staged, err
		}
		staged = append(staged, dst)
	}
	return staged, nil
}
