package fixerloop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func SettleFixerRunRow(ctx context.Context, tx *store.Tx, runID string, at time.Time) error {
	var itemID, route, harness, seat, workflow, node sql.NullString
	var laneID, backend, state, artifactRefs string
	var startedMS int64
	var usageTokens sql.NullInt64
	var usageCost sql.NullFloat64
	var eventSeq int64
	err := tx.Reader().QueryRow(
		`SELECT item_id, lane_id, backend, route, harness, seat, workflow, node, state, started_at, artifact_refs, usage_tokens, usage_cost_usd, event_seq
		   FROM runs WHERE run_id = ?`,
		runID,
	).Scan(&itemID, &laneID, &backend, &route, &harness, &seat, &workflow, &node, &state, &startedMS, &artifactRefs, &usageTokens, &usageCost, &eventSeq)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}

	var rec run.Record
	var finishPayload []byte
	err = tx.Reader().QueryRow(
		`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		run.FinishKind, runID,
	).Scan(&finishPayload)
	if err == nil {
		if err := json.Unmarshal(finishPayload, &rec); err != nil {
			return err
		}
	} else if err != sql.ErrNoRows {
		return err
	}

	rec.RunID = runID
	if rec.ItemID == "" && itemID.Valid {
		rec.ItemID = itemID.String
	}
	if rec.LaneID == "" {
		rec.LaneID = laneID
	}
	if backend != "" {
		rec.Backend = backend
	}
	if rec.Route == "" && route.Valid {
		rec.Route = route.String
	}
	if rec.Harness == "" && harness.Valid {
		rec.Harness = harness.String
	}
	if rec.Seat == "" && seat.Valid {
		rec.Seat = seat.String
	}
	if rec.Workflow == "" && workflow.Valid {
		rec.Workflow = workflow.String
	}
	if rec.Node == "" && node.Valid {
		rec.Node = node.String
	}
	if rec.ArtifactRefs == nil {
		var refs []run.ArtifactRef
		if artifactRefs != "" {
			if err := json.Unmarshal([]byte(artifactRefs), &refs); err != nil {
				refs = []run.ArtifactRef{}
			}
		}
		if refs == nil {
			refs = []run.ArtifactRef{}
		}
		rec.ArtifactRefs = refs
	}
	if rec.Usage == nil && (usageTokens.Valid || usageCost.Valid) {
		u := &run.Usage{}
		if usageTokens.Valid {
			v := usageTokens.Int64
			u.Tokens = &v
		}
		if usageCost.Valid {
			v := usageCost.Float64
			u.CostUSD = &v
		}
		rec.Usage = u
	}

	started := time.UnixMilli(startedMS).UTC()
	if startedMS > 0 {
		rec.StartedAt = started.Format(time.RFC3339)
	} else if rec.StartedAt != "" {
		if parsed, err := time.Parse(time.RFC3339, rec.StartedAt); err == nil {
			started = parsed.UTC()
		}
	} else {
		rec.StartedAt = started.Format(time.RFC3339)
	}
	finished := at.UTC()
	if finished.Before(started) {
		finished = started
	}

	var resumed bool
	if err := tx.Reader().QueryRow(
		`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='run' AND object_id=? AND seq>?)`,
		run.ResumeKind, runID, eventSeq,
	).Scan(&resumed); err != nil {
		return err
	}
	if resumed {
		rec.Resumed = true
	}

	rec.State = run.StateTimedOut
	rec.ExitCode = nil
	rec.EndCause = run.EndLeaseReclaimed
	rec.SettledAt = ""
	rec.HarnessEndedAt = ""
	rec.RepeatingCall = nil
	rec.EndingException = ""
	rec.FinishedAt = finished.Format(time.RFC3339)

	body, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := run.Apply(ctx, tx, record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          run.RecordKind,
		ID:            fmt.Sprintf("fixer-settle-%s-%d", runID, eventSeq),
		Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
		CreatedAt:     at.UTC(),
		Subject:       &record.Subject{Kind: "run", ID: runID},
		Payload:       body,
	}); err != nil {
		return err
	}

	if hasPauses, err := runhistory.TableExists(tx.Reader(), "quota_pauses"); err != nil {
		return err
	} else if hasPauses {
		if _, err := tx.Exec(`DELETE FROM quota_pauses WHERE run_id = ?`, runID); err != nil {
			return err
		}
	}
	return nil
}
