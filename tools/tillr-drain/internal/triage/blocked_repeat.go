package triage

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// GeneratedBlockKind records the obstacle a generated repair item's blocked report was
// sent back to its worker with: the trunk the run was given and the obstacle kind its
// report named. It is the evidence key the identical-repeat rule (RepeatedEnding) compares,
// so a repair that ends blocked the same way twice reaches the owner instead of its worker
// a third time. The key is the obstacle, not the prose: on 2026-11-18 a stale trunk fixer
// was sent back seven times with seven differently worded reports of one fact.
const GeneratedBlockKind = "drain.generated-block"

func init() {
	if err := event.Register(GeneratedBlockKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// GeneratedBlock is the payload of a GeneratedBlockKind event.
type GeneratedBlock struct {
	ItemID string `json:"item_id"`
	RunID  string `json:"run_id"`
	Key    string `json:"key"`
}

// GeneratedBlockKey is the obstacle a blocked report stands for: the trunk tip it was
// reported against and the obstacle kind it named ("none" for prose). A changed trunk is
// a changed obstacle, so a repair blocked again after the trunk moved is not a repeat.
// An unreadable trunk keys nothing, and so repeats nothing.
func GeneratedBlockKey(tip string, o Obstacle) string {
	if tip == "" {
		return ""
	}
	kind := o.Kind
	if kind == "" {
		kind = "none"
	}
	return "blocked:trunk=" + tip + ",obstacle=" + kind
}

// GeneratedBlockRepeat records this run's blocked ending and answers the earlier run of
// the same item whose ending it repeats, or "" when none does.
func GeneratedBlockRepeat(ctx context.Context, storePath, tip, itemID, runID string, o Obstacle, now time.Time) (string, string, error) {
	key := GeneratedBlockKey(tip, o)
	if key == "" || runID == "" {
		return "", key, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", key, storelog.ReadFailure(err)
	}
	chain := []runhistory.ChainEnding{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind=? ORDER BY seq`, GeneratedBlockKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var b GeneratedBlock
			if json.Unmarshal(raw, &b) == nil && b.ItemID == itemID {
				chain = append(chain, runhistory.ChainEnding{RunID: b.RunID, Producer: itemID, Cause: "blocked", Key: b.Key})
			}
		}
		return rows.Err()
	})
	s.Close()
	if err != nil {
		return "", key, err
	}
	if err := storelog.AppendJudgment(ctx, storePath, GeneratedBlockKind, "run", runID, GeneratedBlock{ItemID: itemID, RunID: runID, Key: key}, now.UTC()); err != nil {
		return "", key, err
	}
	earlier, _ := runhistory.RepeatedEnding(chain, runhistory.ChainEnding{RunID: runID, Producer: itemID, Cause: "blocked", Key: key})
	return earlier, key, nil
}

// GeneratedRepeatQuestion is the loop's own objection for a repeated blocked ending.
func GeneratedRepeatQuestion(itemID, earlier, latest, key string) string {
	return "Question for the owner: generated item " + itemID + " ended blocked in run " + latest + " exactly as run " + earlier + " did (" + key + "), with no commit and no new obstacle, so its worker would only be sent the same tree again. Their reports are above. Should the item be closed (for a trunk fixer, resolved by a heavy pass of its check), its criterion changed, or its worker given something new with `tillr drain retry --run " + latest + "`?"
}
