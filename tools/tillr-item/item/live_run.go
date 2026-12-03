package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// OwedLiveProof is one unproved live-run criterion on a landed item, projected
// against the item's latest unreverted landing sequence watermark.
type OwedLiveProof struct {
	CriterionID string `json:"criterion_id"`
	Text        string `json:"text"`
	LiveCheck   string `json:"live_check,omitempty"`
	LandedSHA   string `json:"landed_sha"`
	LandedSeq   int64  `json:"landed_seq"`
}

// OwedLiveProofs returns the live-run criteria on itemID that remain unproved
// after the item's latest unreverted landing (and any later verdict withdrawal).
// Non-landed items or items without a current landing return an empty slice.
func OwedLiveProofs(r *store.Reader, itemID string) ([]OwedLiveProof, error) {
	var state string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading state of %q: %v", itemID, err)
	}
	if state != "landed" {
		return nil, nil
	}
	landing, err := CurrentLanding(r, itemID)
	if err != nil {
		return nil, Internalf("reading current landing of %q: %v", itemID, err)
	}
	if landing == nil {
		return nil, nil
	}
	var withdrawnSeq int64
	if err := r.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE object_type = 'item' AND object_id = ? AND kind = ?`,
		itemID, VerdictsWithdrawnKind,
	).Scan(&withdrawnSeq); err != nil {
		return nil, Internalf("reading verdict withdrawals of %q: %v", itemID, err)
	}
	watermark := landing.EventSeq
	if withdrawnSeq > watermark {
		watermark = withdrawnSeq
	}
	criteria, err := readCriteria(r, itemID)
	if err != nil {
		return nil, err
	}
	var owed []OwedLiveProof
	for _, c := range criteria {
		if c.ClaimClass != ClaimLiveRun {
			continue
		}
		var proved bool
		if err := r.QueryRow(
			`SELECT EXISTS (
				SELECT 1 FROM events
				WHERE kind = ? AND object_type = 'item' AND object_id = ? AND seq > ?
				  AND json_extract(payload, '$.criterion_id') = ?
				  AND json_extract(payload, '$.criterion_hash') = ?
				  AND json_extract(payload, '$.verdict') = ?
			)`,
			VerdictRecordKind, itemID, watermark, c.CriterionID, CriterionHash(c.Text), VerdictDone,
		).Scan(&proved); err != nil {
			return nil, Internalf("checking live-run verdict watermark for %q/%q: %v", itemID, c.CriterionID, err)
		}
		if !proved {
			owed = append(owed, OwedLiveProof{
				CriterionID: c.CriterionID,
				Text:        c.Text,
				LiveCheck:   c.LiveCheck,
				LandedSHA:   landing.TrunkAfter,
				LandedSeq:   landing.EventSeq,
			})
		}
	}
	return owed, nil
}

type liveRunEventPayload struct {
	CheckID         string            `json:"check_id"`
	Result          string            `json:"result"`
	EvaluatedCommit string            `json:"evaluated_commit"`
	ItemID          string            `json:"item_id"`
	CoveredItems    []json.RawMessage `json:"covered_items"`
	// LandedSHAs maps a covered item to the landed sha its proof binds, for a run
	// evaluated at a later trunk tip.
	LandedSHAs map[string]string `json:"landed_shas"`
}

func checkLiveRunProvenance(r *store.Reader, v verdictPayload) error {
	if v.ActorKind == ActorHuman {
		return nil
	}
	if v.ActorKind != ActorAgent && v.ActorKind != ActorMechanical {
		return Rejectionf("claim-class-actor", v.ItemID,
			"actor kind %q cannot judge criterion %q with stored class %q", v.ActorKind, v.CriterionID, ClaimLiveRun)
	}
	// A mechanical verdict is carried by its drain.live-run event, so it needs no
	// independence check; an agent verdict must also be independent of the authors.
	if v.ActorKind == ActorAgent {
		if err := checkLiveRunAgentIndependence(r, v); err != nil {
			return err
		}
	}
	landing, err := CurrentLanding(r, v.ItemID)
	if err != nil {
		return Internalf("reading current landing of %q: %v", v.ItemID, err)
	}
	if landing == nil || landing.TrunkAfter == "" {
		return Rejectionf("live-evidence-missing", v.ItemID,
			"live-run criterion %q requires a current unreverted landing before recording a %s verdict", v.CriterionID, v.ActorKind)
	}
	lSHA := landing.TrunkAfter
	liveCheck, err := readCriterionLiveCheck(r, v.ItemID, v.CriterionID)
	if err != nil {
		return err
	}
	var liveRunIDs []string
	for _, ev := range v.Evidence {
		if id, ok := strings.CutPrefix(ev, "live-run:"); ok && strings.TrimSpace(id) != "" {
			liveRunIDs = append(liveRunIDs, strings.TrimSpace(id))
		}
	}
	if len(liveRunIDs) == 0 {
		return Rejectionf("live-evidence-missing", v.ItemID,
			"live-run criterion %q requires evidence citing a live-run:<id> event covering %s", v.CriterionID, lSHA)
	}
	for _, runID := range liveRunIDs {
		matched, err := matchingLiveRunEvent(r, runID, v.ItemID, liveCheck, v.Verdict, lSHA)
		if err != nil {
			return err
		}
		if matched {
			return nil
		}
	}
	return Rejectionf("live-evidence-missing", v.ItemID,
		"live-run criterion %q has no matching drain.live-run event covering item %q at %s", v.CriterionID, v.ItemID, lSHA)
}

func readCriterionLiveCheck(r *store.Reader, itemID, criterionID string) (string, error) {
	var has bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_criteria') WHERE name = 'live_check')`).Scan(&has); err != nil {
		return "", Internalf("checking live_check column: %v", err)
	}
	if !has {
		return "", nil
	}
	var liveCheck string
	if err := r.QueryRow(`SELECT live_check FROM item_criteria WHERE item_id = ? AND criterion_id = ?`, itemID, criterionID).Scan(&liveCheck); err != nil {
		return "", Internalf("reading live_check of %q/%q: %v", itemID, criterionID, err)
	}
	return liveCheck, nil
}

func matchingLiveRunEvent(r *store.Reader, liveRunID, itemID, liveCheck, verdict, lSHA string) (bool, error) {
	rows, err := r.Query(
		`SELECT payload FROM events
		 WHERE kind = 'drain.live-run'
		   AND (object_id = ? OR json_extract(payload, '$.id') = ? OR json_extract(payload, '$.live_run_id') = ?)`,
		liveRunID, liveRunID, liveRunID,
	)
	if err != nil {
		return false, Internalf("reading drain.live-run event %q: %v", liveRunID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, Internalf("scanning drain.live-run event %q: %v", liveRunID, err)
		}
		var ev liveRunEventPayload
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		if liveCheck != "" && ev.CheckID != liveCheck {
			continue
		}
		switch verdict {
		case VerdictDone:
			if ev.Result != "pass" {
				continue
			}
		case VerdictNotDone:
			if ev.Result != "fail" {
				continue
			}
		default:
			continue
		}
		if evCoversItemAndSHA(ev, itemID, lSHA) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, Internalf("iterating drain.live-run event %q: %v", liveRunID, err)
	}
	return false, nil
}

func evCoversItemAndSHA(ev liveRunEventPayload, itemID, lSHA string) bool {
	if ev.ItemID == itemID && ev.EvaluatedCommit == lSHA {
		return true
	}
	for _, raw := range ev.CoveredItems {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			if s != itemID {
				continue
			}
			if landed, ok := ev.LandedSHAs[itemID]; ok {
				return landed == lSHA
			}
			if ev.EvaluatedCommit == lSHA {
				return true
			}
			continue
		}
		var obj struct {
			ItemID    string `json:"item_id"`
			LandedSHA string `json:"landed_sha"`
		}
		if err := json.Unmarshal(raw, &obj); err == nil && obj.ItemID == itemID {
			if obj.LandedSHA == lSHA || (obj.LandedSHA == "" && ev.EvaluatedCommit == lSHA) {
				return true
			}
		}
	}
	return false
}

func checkLiveRunAgentIndependence(r *store.Reader, v verdictPayload) error {
	left, err := actorHandles(v.ItemID, v.Actor)
	if err != nil {
		return err
	}
	runIDs := map[string]bool{}
	sessionIDs := map[string]bool{}

	hasLandings, _, err := landingTables(r)
	if err != nil {
		return Internalf("checking landings table: %v", err)
	}
	if hasLandings {
		rows, err := r.Query(`SELECT DISTINCT run_id FROM landings WHERE item_id = ? AND run_id <> ''`, v.ItemID)
		if err != nil {
			return Internalf("reading authoring landing runs: %v", err)
		}
		for rows.Next() {
			var runID string
			if err := rows.Scan(&runID); err == nil && runID != "" {
				runIDs[runID] = true
			}
		}
		rows.Close()
	}

	var hasRuns bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='runs')`).Scan(&hasRuns); err != nil {
		return Internalf("checking runs table: %v", err)
	}
	if hasRuns {
		rows, err := r.Query(`SELECT DISTINCT run_id FROM runs WHERE item_id = ? AND run_id <> ''`, v.ItemID)
		if err != nil {
			return Internalf("reading authoring runs: %v", err)
		}
		for rows.Next() {
			var runID string
			if err := rows.Scan(&runID); err == nil && runID != "" {
				runIDs[runID] = true
			}
		}
		rows.Close()
	}

	for runID := range runIDs {
		rows, err := r.Query(`SELECT DISTINCT session_id FROM events WHERE object_type = 'run' AND object_id = ? AND session_id IS NOT NULL AND session_id <> ''`, runID)
		if err != nil {
			return Internalf("reading sessions for run %q: %v", runID, err)
		}
		for rows.Next() {
			var sid string
			if err := rows.Scan(&sid); err == nil && sid != "" {
				sessionIDs[sid] = true
			}
		}
		rows.Close()
	}

	rows, err := r.Query(`SELECT DISTINCT session_id FROM events WHERE kind LIKE 'run.%' AND json_extract(payload, '$.item_id') = ? AND session_id IS NOT NULL AND session_id <> ''`, v.ItemID)
	if err != nil {
		return Internalf("reading run event sessions for %q: %v", v.ItemID, err)
	}
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err == nil && sid != "" {
			sessionIDs[sid] = true
		}
	}
	rows.Close()

	for runID := range runIDs {
		if left["run="+runID] {
			return Rejectionf("self-judging", v.ItemID,
				"actor %q issued this verdict on its own work: a delegated verdict needs an actor other than authoring run %q for criterion %q",
				v.Actor, runID, v.CriterionID)
		}
		if handles, err := actorHandles(v.ItemID, runID); err == nil {
			for h := range handles {
				if left[h] {
					return Rejectionf("self-judging", v.ItemID,
						"actor %q issued this verdict on its own work: a delegated verdict needs an actor other than authoring run %q for criterion %q",
						v.Actor, runID, v.CriterionID)
				}
			}
		}
	}
	for sid := range sessionIDs {
		norm := sid
		if actorUUID.MatchString(norm) {
			norm = strings.ToLower(norm)
		}
		if left["session="+norm] {
			return Rejectionf("self-judging", v.ItemID,
				"actor %q issued this verdict on its own work: a delegated verdict needs an actor other than authoring session %q for criterion %q",
				v.Actor, sid, v.CriterionID)
		}
	}
	return nil
}
