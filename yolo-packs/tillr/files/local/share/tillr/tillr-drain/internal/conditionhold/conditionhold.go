package conditionhold

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Load reads every active condition wait from the store, grouped by item. A store that has
// never held an item on a condition answers an empty map and spends no query beyond the
// table check.
func Load(r *store.Reader) (map[string][]item.ConditionWait, error) {
	return item.ReadConditionWaits(r)
}

// Keys lists an item's waited condition keys, sorted, one entry per condition.
func Keys(waits []item.ConditionWait) []string {
	keys := make([]string, 0, len(waits))
	for _, w := range waits {
		keys = append(keys, w.ConditionKey)
	}
	return keys
}

// Detail words the condition part of a hold reason: the keys, joined by `, `.
func Detail(waits []item.ConditionWait) string {
	return strings.Join(Keys(waits), ", ")
}

// Held reports whether an item is held on any condition. The planner calls it before it
// offers the item a lane or a backend, so a held item never consumes either.
func Held(all map[string][]item.ConditionWait, itemID string) bool {
	return len(all[itemID]) > 0
}

// Answer records one clearing fact for a condition in a single write transaction: every
// waiting item leaves its hold, with no per-item retry, state change or dependency edit.
// It then wakes a live loop with a queue.changed hint, published only after the commit.
func Answer(ctx context.Context, s *store.Store, req item.AnswerConditionRequest) (record.Envelope, error) {
	if req.At.IsZero() {
		req.At = time.Now().UTC()
	}
	var env record.Envelope
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		env, err = item.AnswerCondition(ctx, tx, req)
		if err != nil {
			return err
		}
		tx.Notify(notify.TopicQueueChanged)
		return nil
	})
	return env, err
}

// ConditionWaitRef is one active outside condition wait attached to a WhyRow.
type ConditionWaitRef struct {
	ConditionKey string `json:"condition_key"`
	Label        string `json:"label"`
	Source       string `json:"source"`
	HeldRunID    string `json:"held_run_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// ConditionWaiter is one waiting item inside a ConditionHoldGroup, in queue order.
type ConditionWaiter struct {
	Place     int    `json:"place,omitempty"`
	ItemID    string `json:"item_id"`
	Document  string `json:"document,omitempty"`
	Source    string `json:"source"`
	HeldRunID string `json:"held_run_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// ConditionHoldGroup groups all open items waiting on one outside condition.
type ConditionHoldGroup struct {
	ConditionKey    string            `json:"condition_key"`
	Label           string            `json:"label"`
	HoldReason      string            `json:"hold_reason"`
	Class           string            `json:"class"`
	Mover           string            `json:"mover"`
	ProbeConfigured bool              `json:"probe_configured"`
	LastProbeStatus string            `json:"last_probe_status,omitempty"`
	LastProbeAt     string            `json:"last_probe_at,omitempty"`
	ClearCommand    string            `json:"clear_command"`
	Items           []ConditionWaiter `json:"items"`
}

// RowInput carries one WhyRow's queue identity and active condition waits.
type RowInput struct {
	ItemID   string
	Place    int
	Document string
	Waits    []item.ConditionWait
}

// Refs converts store condition waits into JSON-friendly WhyRow references.
func Refs(waits []item.ConditionWait) []ConditionWaitRef {
	if len(waits) == 0 {
		return nil
	}
	out := make([]ConditionWaitRef, 0, len(waits))
	for _, w := range waits {
		label := w.Label
		if label == "" {
			label = w.ConditionKey
		}
		out = append(out, ConditionWaitRef{
			ConditionKey: w.ConditionKey,
			Label:        label,
			Source:       w.Source,
			HeldRunID:    w.HeldRunID,
			Reason:       w.Reason,
		})
	}
	return out
}

// BuildGroups aggregates active condition waits across queue-ordered rows into groups
// sorted by condition_key, preserving queue order within each group.
func BuildGroups(rows []RowInput, storePath, holdReasonPrefix, class, mover string) []ConditionHoldGroup {
	byKey := map[string]*ConditionHoldGroup{}
	for _, row := range rows {
		for _, w := range row.Waits {
			g, ok := byKey[w.ConditionKey]
			if !ok {
				label := w.Label
				if label == "" {
					label = w.ConditionKey
				}
				g = &ConditionHoldGroup{
					ConditionKey: w.ConditionKey,
					Label:        label,
					HoldReason:   holdReasonPrefix + ": " + w.ConditionKey,
					Class:        class,
					Mover:        mover,
					ClearCommand: ClearCommand(storePath, w.ConditionKey),
				}
				byKey[w.ConditionKey] = g
			}
			g.Items = append(g.Items, ConditionWaiter{
				Place:     row.Place,
				ItemID:    row.ItemID,
				Document:  row.Document,
				Source:    w.Source,
				HeldRunID: w.HeldRunID,
				Reason:    w.Reason,
			})
		}
	}
	if len(byKey) == 0 {
		return nil
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]ConditionHoldGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	return out
}

// ClearCommand formats the one-line operator command to clear one condition.
func ClearCommand(storePath, conditionKey string) string {
	if storePath == "" {
		storePath = ".tillr/state.db"
	}
	return fmt.Sprintf("tillr drain answer-condition --store %s --condition %s --by <who> --why <fact>",
		shellPathArg(storePath), strconv.Quote(conditionKey))
}

func shellPathArg(p string) string {
	if !strings.ContainsAny(p, " \t\n'\"\\$`!&|;()<>*?[]{}") {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", "'\"'\"'") + "'"
}
