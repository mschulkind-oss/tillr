package competition

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// CompetitionSelectedEntry is one joined entry in outputs.selection.
type CompetitionSelectedEntry struct {
	EntryID                 string         `json:"entry_id"`
	Round                   int            `json:"round"`
	ParentEntryID           string         `json:"parent_entry_id,omitempty"`
	IsParent                bool           `json:"is_parent,omitempty"`
	SlotLabel               string         `json:"slot_label"`
	NodeID                  string         `json:"node_id"`
	RunID                   string         `json:"run_id"`
	Seat                    string         `json:"seat"`
	Backend                 string         `json:"backend"`
	Model                   string         `json:"model"`
	BundleLocation          string         `json:"bundle_location"`
	BundleSHA256            string         `json:"bundle_sha256"`
	Entrypoint              string         `json:"entrypoint"`
	GitRef                  string         `json:"git_ref,omitempty"`
	OverallStars            int            `json:"overall_stars"`
	WeightedScore           float64        `json:"weighted_score"`
	CriterionStars          map[string]int `json:"criterion_stars"`
	Rank                    int            `json:"rank"`
	Usable                  bool           `json:"usable"`
	Advanced                bool           `json:"advanced"`
	ParentOutscoredChildren *bool          `json:"parent_outscored_children,omitempty"`
	Strengths               string         `json:"strengths,omitempty"`
	Weaknesses              string         `json:"weaknesses,omitempty"`
	VariationGuidance       string         `json:"variation_guidance,omitempty"`
}

// CompetitionSelection is the canonical outputs.selection JSON written by compete-select.
type CompetitionSelection struct {
	ItemID              string                     `json:"item_id"`
	Attempt             int                        `json:"attempt"`
	Round               int                        `json:"round"`
	RubricSHA256        string                     `json:"rubric_sha256"`
	RubricJSON          string                     `json:"rubric_json"`
	EntrantCount        int                        `json:"entrant_count"`
	AdvanceLimit        int                        `json:"advance_limit"`
	VariationsPerWinner int                        `json:"variations_per_winner"`
	ViableCount         int                        `json:"viable_count"`
	AdvancedCount       int                        `json:"advanced_count"`
	JudgeNodeID         string                     `json:"judge_node_id"`
	JudgeRunID          string                     `json:"judge_run_id"`
	JudgeBackend        string                     `json:"judge_backend"`
	JudgeModel          string                     `json:"judge_model"`
	Entries             []CompetitionSelectedEntry `json:"entries"`
}

// RoundSettledEvent is the payload appended as drain.competition-round-settled inside
// acceptNodeSettlementWithDelivery's WriteTx.
type RoundSettledEvent struct {
	ItemID        string `json:"item_id"`
	Attempt       int    `json:"attempt"`
	Round         int    `json:"round"`
	RubricSHA256  string `json:"rubric_sha256"`
	EntrantCount  int    `json:"entrant_count"`
	AdvanceLimit  int    `json:"advance_limit"`
	ViableCount   int    `json:"viable_count"`
	AdvancedCount int    `json:"advanced_count"`
	JudgeNodeID   string `json:"judge_node_id"`
	JudgeRunID    string `json:"judge_run_id"`
	SettledAt     string `json:"settled_at"`
}

// ProjectSelection atomically projects outputs.selection into competition_rounds,
// competition_entries, and competition_ratings inside tx. It returns (event, true, nil)
// when the round is newly settled (or (event, false, nil) if already settled
// idempotently).
func ProjectSelection(tx *store.Tx, itemID string, attempt int, selectionPath string, at time.Time) (RoundSettledEvent, bool, error) {
	raw, err := os.ReadFile(selectionPath)
	if err != nil {
		return RoundSettledEvent{}, false, fmt.Errorf("reading selection %s: %w", selectionPath, err)
	}
	var sel CompetitionSelection
	if err := json.Unmarshal(raw, &sel); err != nil {
		return RoundSettledEvent{}, false, fmt.Errorf("decoding selection %s: %w", selectionPath, err)
	}
	if sel.ItemID != "" && sel.ItemID != itemID {
		return RoundSettledEvent{}, false, fmt.Errorf("selection item_id %q does not match %q", sel.ItemID, itemID)
	}
	if sel.Round <= 0 {
		sel.Round = 1
	}
	nowStr := at.UTC().Format(time.RFC3339Nano)

	var existingState string
	err = tx.QueryRow(`SELECT state FROM competition_rounds WHERE item_id=? AND attempt=? AND round=?`, itemID, attempt, sel.Round).Scan(&existingState)
	if err != nil && err != sql.ErrNoRows {
		return RoundSettledEvent{}, false, err
	}
	alreadySettled := err == nil && existingState == "settled"

	if _, err := tx.Exec(`INSERT INTO competition_rounds(
		item_id, attempt, round, rubric_sha256, rubric_json,
		entrant_count, advance_limit, variations_per_winner, state, settled_at
	) VALUES(?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(item_id, attempt, round) DO UPDATE SET
		rubric_sha256=excluded.rubric_sha256,
		rubric_json=excluded.rubric_json,
		entrant_count=excluded.entrant_count,
		advance_limit=excluded.advance_limit,
		variations_per_winner=excluded.variations_per_winner,
		state=excluded.state,
		settled_at=excluded.settled_at`,
		itemID, attempt, sel.Round, sel.RubricSHA256, sel.RubricJSON,
		sel.EntrantCount, sel.AdvanceLimit, sel.VariationsPerWinner, "settled", nowStr,
	); err != nil {
		return RoundSettledEvent{}, false, err
	}

	for _, e := range sel.Entries {
		adv := 0
		if e.Advanced {
			adv = 1
		}
		entryRound := e.Round
		if entryRound <= 0 {
			entryRound = sel.Round
		}
		if e.IsParent {
			// Advancing parents keep their original Round r-1 row; insert only if absent.
			if _, err := tx.Exec(`INSERT OR IGNORE INTO competition_entries(
				item_id, attempt, entry_id, round, parent_entry_id, slot_label,
				node_id, run_id, seat, backend, model, bundle_location, bundle_sha256,
				entrypoint, git_ref, rank, advanced
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				itemID, attempt, e.EntryID, entryRound, e.ParentEntryID, e.SlotLabel,
				e.NodeID, e.RunID, e.Seat, e.Backend, e.Model, e.BundleLocation, e.BundleSHA256,
				e.Entrypoint, e.GitRef, e.Rank, adv,
			); err != nil {
				return RoundSettledEvent{}, false, err
			}
		} else {
			if _, err := tx.Exec(`INSERT INTO competition_entries(
				item_id, attempt, entry_id, round, parent_entry_id, slot_label,
				node_id, run_id, seat, backend, model, bundle_location, bundle_sha256,
				entrypoint, git_ref, rank, advanced
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(item_id, attempt, entry_id) DO UPDATE SET
				slot_label=excluded.slot_label,
				rank=excluded.rank,
				advanced=excluded.advanced`,
				itemID, attempt, e.EntryID, entryRound, e.ParentEntryID, e.SlotLabel,
				e.NodeID, e.RunID, e.Seat, e.Backend, e.Model, e.BundleLocation, e.BundleSHA256,
				e.Entrypoint, e.GitRef, e.Rank, adv,
			); err != nil {
				return RoundSettledEvent{}, false, err
			}
		}

		critJSON, err := json.Marshal(e.CriterionStars)
		if err != nil {
			return RoundSettledEvent{}, false, err
		}
		if _, err := tx.Exec(`INSERT INTO competition_ratings(
			item_id, attempt, entry_id, round, judge_node_id, judge_run_id,
			judge_backend, judge_model, overall_stars, weighted_score,
			criterion_stars_json, strengths, weaknesses, variation_guidance, recorded_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(item_id, attempt, entry_id, round) DO UPDATE SET
			judge_node_id=excluded.judge_node_id,
			judge_run_id=excluded.judge_run_id,
			judge_backend=excluded.judge_backend,
			judge_model=excluded.judge_model,
			overall_stars=excluded.overall_stars,
			weighted_score=excluded.weighted_score,
			criterion_stars_json=excluded.criterion_stars_json,
			strengths=excluded.strengths,
			weaknesses=excluded.weaknesses,
			variation_guidance=excluded.variation_guidance,
			recorded_at=excluded.recorded_at`,
			itemID, attempt, e.EntryID, sel.Round, sel.JudgeNodeID, sel.JudgeRunID,
			sel.JudgeBackend, sel.JudgeModel, e.OverallStars, e.WeightedScore,
			string(critJSON), e.Strengths, e.Weaknesses, e.VariationGuidance, nowStr,
		); err != nil {
			return RoundSettledEvent{}, false, err
		}
	}

	ev := RoundSettledEvent{
		ItemID:        itemID,
		Attempt:       attempt,
		Round:         sel.Round,
		RubricSHA256:  sel.RubricSHA256,
		EntrantCount:  sel.EntrantCount,
		AdvanceLimit:  sel.AdvanceLimit,
		ViableCount:   sel.ViableCount,
		AdvancedCount: sel.AdvancedCount,
		JudgeNodeID:   sel.JudgeNodeID,
		JudgeRunID:    sel.JudgeRunID,
		SettledAt:     nowStr,
	}
	return ev, !alreadySettled, nil
}
