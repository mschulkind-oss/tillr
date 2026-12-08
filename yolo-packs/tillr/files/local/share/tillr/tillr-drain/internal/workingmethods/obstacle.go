package workingmethods

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// ObstacleCheckResult is the outcome of CheckToolingObstacle.
type ObstacleCheckResult struct {
	Matched          bool
	AnswerInPlace    bool
	Method           Method
	EvidenceKey      string
	Detail           string
	ContestedTracked bool
	FailureMethodKey string
}

// MatchObstacle matches active working methods against a tooling obstacle's
// (COMMAND, PATHS, EVIDENCE) deterministically (Section 5.1).
func MatchObstacle(methods []Method, command string, paths []string, evidence string) []Method {
	var matched []Method
	for _, m := range methods {
		if m.State != item.WorkingMethodStateActive {
			continue
		}
		cmdMatch := matchCommand(m.Commands, command)
		pathMatch := len(m.Paths) == 0 || pathsOverlap(m.Paths, paths)
		if !(cmdMatch || (len(m.Paths) > 0 && pathMatch)) {
			continue
		}
		if m.Symptom != "" && !strings.Contains(strings.ToLower(evidence), strings.ToLower(m.Symptom)) {
			continue
		}
		matched = append(matched, m)
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].Origin != matched[j].Origin {
			return matched[i].Origin == item.WorkingMethodOriginTracked
		}
		return matched[i].MethodKey < matched[j].MethodKey
	})
	return matched
}

// CheckToolingObstacle checks an OBSTACLE: tooling report against active recorded working
// methods before filing a defect hold (Section 5.2, D-WM4).
func CheckToolingObstacle(ctx context.Context, dbPath, itemID, runID, command string, paths []string, evidence string, cfg settings.WorkingMethods, at time.Time) (ObstacleCheckResult, error) {
	if dbPath == "" || strings.HasPrefix(itemID, "defect-") {
		return ObstacleCheckResult{}, nil
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return ObstacleCheckResult{}, err
	}
	defer s.Close()

	var out ObstacleCheckResult
	now := at.UTC()
	nowMS := now.UnixMilli()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		methods, err := LoadActiveMethods(tx.Reader())
		if err != nil {
			return err
		}
		matched := MatchObstacle(methods, command, paths, evidence)
		if len(matched) == 0 {
			return nil
		}
		out.Matched = true

		delivered := map[string]bool{}
		rows, err := tx.Query(`SELECT method_key, content_hash FROM working_method_deliveries WHERE item_id = ?`, itemID)
		if err != nil && !isMissingTable(err) {
			return err
		}
		if rows != nil {
			for rows.Next() {
				var k, h string
				if rows.Scan(&k, &h) == nil {
					delivered[k+"\x00"+h] = true
				}
			}
			rows.Close()
		}

		for _, m := range matched {
			if !delivered[m.MethodKey+"\x00"+m.ContentHash] {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO working_method_deliveries (run_id, item_id, method_key, content_hash, delivery_kind, delivered_at) VALUES (?,?,?,?,?,?)`,
					runID, itemID, m.MethodKey, m.ContentHash, "obstacle-answer", nowMS); err != nil {
					return err
				}
				payload, _ := json.Marshal(map[string]any{
					"item_id":      itemID,
					"run_id":       runID,
					"method_key":   m.MethodKey,
					"content_hash": m.ContentHash,
					"command":      command,
				})
				if _, err := tx.Append(event.Event{
					Kind:       ToolingObstacleAnsweredByMethodKind,
					ObjectType: "item",
					ObjectID:   &itemID,
					Payload:    payload,
					At:         now,
				}); err != nil {
					return err
				}
				out.AnswerInPlace = true
				out.Method = m
				out.EvidenceKey = fmt.Sprintf("working-method:%s:%s", m.MethodKey, shortHash(m.ContentHash))
				out.Detail = formatObstacleAnswerDetail(m)
				return nil
			}
		}

		// Case 2: every matched (method_key, content_hash) was already delivered to itemID.
		first := matched[0]
		for _, m := range matched {
			if m.Origin == item.WorkingMethodOriginTracked {
				out.ContestedTracked = true
			}
		}
		out.Method = first
		out.FailureMethodKey = first.MethodKey

		failureID := fmt.Sprintf("wmf-%s-%s", runID, shortHash(first.ContentHash))
		if _, err := tx.Exec(`INSERT INTO working_method_failures (failure_id, method_key, content_hash, item_id, run_id, command, evidence, created_at) VALUES (?,?,?,?,?,?,?,?)`,
			failureID, first.MethodKey, first.ContentHash, itemID, runID, command, evidence, nowMS); err != nil {
			return err
		}
		demotionState := cfg.FailureDemotion
		if demotionState != item.WorkingMethodStateCandidate && demotionState != item.WorkingMethodStateSuspect {
			demotionState = settings.DefaultWorkingMethods().FailureDemotion
		}
		if first.Origin == item.WorkingMethodOriginRunStaged && demotionState != first.State {
			if _, err := tx.Exec(`UPDATE working_methods SET state = ?, updated_at = ? WHERE method_key = ?`, demotionState, nowMS, first.MethodKey); err != nil {
				return err
			}
		}
		key := first.MethodKey
		payload, _ := json.Marshal(map[string]any{
			"method_key":   key,
			"content_hash": first.ContentHash,
			"item_id":      itemID,
			"run_id":       runID,
			"command":      command,
			"origin":       first.Origin,
		})
		_, err = tx.Append(event.Event{
			Kind:       WorkingMethodFailedKind,
			ObjectType: "working-method",
			ObjectID:   &key,
			Payload:    payload,
			At:         now,
		})
		return err
	})
	return out, err
}

func formatObstacleAnswerDetail(m Method) string {
	return fmt.Sprintf("Recorded working method `%s` (%s) applies to this tooling failure. Apply the following recipe and continue:\n\n%s",
		m.MethodKey, m.Summary, quoteLines(m.Recipe))
}
