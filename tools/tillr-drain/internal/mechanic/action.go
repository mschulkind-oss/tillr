package mechanic

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ActionKind is the store event kind recorded for every mechanic ability invocation.
const ActionKind = "drain.mechanic-action"

const (
	AbilityInspectLogs = "inspect-logs"
	AbilityRunSuite    = "run-suite"
	AbilitySplitItem   = "split-item"
	// AbilityRequestRestart files a digest-guarded loop restart request.
	AbilityRequestRestart = "request-restart"

	OutcomeOK      = "ok"
	OutcomeRefused = "refused"
)

func init() {
	if err := event.Register(ActionKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// ActionPayload is the JSON payload for drain.mechanic-action events.
type ActionPayload struct {
	MechanicRunID string   `json:"mechanic_run_id"`
	ItemID        string   `json:"item_id"`
	Ability       string   `json:"ability"`
	Outcome       string   `json:"outcome"`
	UsageInRun    int      `json:"usage_in_run"`
	LimitInRun    int      `json:"limit_in_run"`
	Summary       string   `json:"summary,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	Targets       []string `json:"targets,omitempty"`
	BytesRead     int64    `json:"bytes_read,omitempty"`
	TreeSHA       string   `json:"tree_sha,omitempty"`
	Checks        []string `json:"checks,omitempty"`
	Result        string   `json:"result,omitempty"`
	FailingCases  []string `json:"failing_cases,omitempty"`
	DurationMS    int64    `json:"duration_ms,omitempty"`
	ArtifactRef   string   `json:"artifact_ref,omitempty"`
	LinkedIDs     []string `json:"linked_ids,omitempty"`
	// Proposal is the cause-to-part map a split-call hands to the design seat.
	Proposal map[string]string `json:"proposal,omitempty"`
}

// CountAbilityUsage counts prior "ok" invocations of ability for mechanicRunID in storePath.
func CountAbilityUsage(ctx context.Context, storePath, mechanicRunID, ability string) (int, error) {
	if storePath == "" || mechanicRunID == "" || ability == "" {
		return 0, nil
	}
	if _, err := os.Stat(storePath); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	var count int
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return countAbilityUsageTx(r, mechanicRunID, ability, &count)
	})
	return count, err
}

func countAbilityUsageTx(r *store.Reader, mechanicRunID, ability string, count *int) error {
	return r.QueryRow(
		`SELECT COUNT(*) FROM events
		 WHERE kind = ?
		   AND json_extract(payload, '$.mechanic_run_id') = ?
		   AND json_extract(payload, '$.ability') = ?
		   AND json_extract(payload, '$.outcome') = ?`,
		ActionKind, mechanicRunID, ability, OutcomeOK,
	).Scan(count)
}

// RecordAction appends a drain.mechanic-action event to storePath when storePath is
// non-empty and exists on disk. If UsageInRun is negative, it is computed from prior
// "ok" invocations in the same transaction (+1 when Outcome == "ok").
func RecordAction(ctx context.Context, storePath string, payload ActionPayload) error {
	if storePath == "" {
		return nil
	}
	if _, err := os.Stat(storePath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()

	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if payload.UsageInRun < 0 {
			var prior int
			if payload.MechanicRunID != "" && payload.Ability != "" {
				if err := countAbilityUsageTx(tx.Reader(), payload.MechanicRunID, payload.Ability, &prior); err != nil {
					return err
				}
			}
			if payload.Outcome == OutcomeOK {
				payload.UsageInRun = prior + 1
			} else {
				payload.UsageInRun = prior
			}
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		var objID *string
		if payload.ItemID != "" {
			id := payload.ItemID
			objID = &id
		}
		_, err = tx.Append(event.Event{
			Kind:       ActionKind,
			ObjectType: "item",
			ObjectID:   objID,
			Payload:    body,
			At:         time.Now().UTC(),
		})
		return err
	})
}
