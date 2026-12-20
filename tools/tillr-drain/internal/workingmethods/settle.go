package workingmethods

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// ConvertExtractEntries converts footer-extracted working_methods entries into item.WorkingMethodEntry values.
func ConvertExtractEntries(in []extract.WorkingMethodEntry) []item.WorkingMethodEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]item.WorkingMethodEntry, len(in))
	for i, e := range in {
		out[i] = item.WorkingMethodEntry{
			MethodKey:  e.MethodKey,
			Summary:    e.Summary,
			Commands:   append([]string(nil), e.Commands...),
			Paths:      append([]string(nil), e.Paths...),
			Symptom:    e.Symptom,
			Recipe:     e.Recipe,
			RetireWhen: e.RetireWhen,
		}
	}
	return out
}

// SettleLandedReports opens dbPath and settles worker-reported working_methods inside store.WriteTx.
// It must be called only after a candidate passes verification and the gate and lands (or no_change verifies).
func SettleLandedReports(ctx context.Context, dbPath, itemID, runID, landedSHA string, entries []item.WorkingMethodEntry, malformed, rawExcerpt string, cfg settings.WorkingMethods, at time.Time) error {
	if dbPath == "" || (len(entries) == 0 && malformed == "") {
		return nil
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return SettleLandedReportsInTx(ctx, tx, itemID, runID, landedSHA, entries, malformed, rawExcerpt, cfg, at)
	})
}

// SettleLandedReportsInTx settles worker-reported working_methods inside an existing store.Tx.
func SettleLandedReportsInTx(_ context.Context, tx *store.Tx, itemID, runID, landedSHA string, entries []item.WorkingMethodEntry, malformed, rawExcerpt string, cfg settings.WorkingMethods, at time.Time) error {
	now := at.UTC()
	if malformed != "" {
		return appendMalformedEvent(tx, itemID, runID, malformed, rawExcerpt, now)
	}
	if len(entries) == 0 {
		return nil
	}
	if err := item.ValidateEntries(entries); err != nil {
		return appendMalformedEvent(tx, itemID, runID, err.Error(), "", now)
	}
	targetState := cfg.WorkerActivation
	if targetState != item.WorkingMethodStateActive && targetState != item.WorkingMethodStateCandidate {
		targetState = settings.DefaultWorkingMethods().WorkerActivation
	}
	nowMS := now.UnixMilli()
	for _, raw := range entries {
		e := item.NormalizeEntry(raw)
		entryHash := item.EntryHash(e)
		cmdsJSON, _ := json.Marshal(nonNilStrings(e.Commands))
		pathsJSON, _ := json.Marshal(nonNilStrings(e.Paths))

		var origin, state, storedHash string
		err := tx.QueryRow(`SELECT origin, state, content_hash FROM working_methods WHERE method_key = ?`, e.MethodKey).Scan(&origin, &state, &storedHash)
		switch {
		case err == nil && origin == item.WorkingMethodOriginTracked:
			if state != item.WorkingMethodStateRetired && landedSHA != "" {
				if _, uErr := tx.Exec(`UPDATE working_methods SET verified_sha = ?, updated_at = ? WHERE method_key = ?`, landedSHA, nowMS, e.MethodKey); uErr != nil {
					return uErr
				}
			}
			if rErr := insertReport(tx, e.MethodKey, itemID, runID, landedSHA, entryHash, "corroborated", nowMS); rErr != nil {
				return rErr
			}
		case err == nil && origin == item.WorkingMethodOriginRunStaged && state != item.WorkingMethodStateRetired:
			if storedHash == entryHash {
				if landedSHA != "" {
					if _, uErr := tx.Exec(`UPDATE working_methods SET verified_sha = ?, updated_at = ? WHERE method_key = ?`, landedSHA, nowMS, e.MethodKey); uErr != nil {
						return uErr
					}
				}
				if rErr := insertReport(tx, e.MethodKey, itemID, runID, landedSHA, entryHash, "corroborated", nowMS); rErr != nil {
					return rErr
				}
			} else {
				if _, uErr := tx.Exec(`UPDATE working_methods SET state = ?, summary = ?, commands_json = ?, paths_json = ?, symptom = ?, recipe = ?, retire_when = ?, content_hash = ?, verified_sha = COALESCE(NULLIF(?, ''), verified_sha), updated_at = ? WHERE method_key = ?`,
					targetState, e.Summary, string(cmdsJSON), string(pathsJSON), e.Symptom, e.Recipe, e.RetireWhen, entryHash, landedSHA, nowMS, e.MethodKey); uErr != nil {
					return uErr
				}
				if rErr := insertReport(tx, e.MethodKey, itemID, runID, landedSHA, entryHash, "updated", nowMS); rErr != nil {
					return rErr
				}
			}
		case errors.Is(err, sql.ErrNoRows) || (err == nil && origin == item.WorkingMethodOriginRunStaged && state == item.WorkingMethodStateRetired):
			dupKey, dupErr := findDuplicateRecipeKey(tx.Reader(), string(cmdsJSON), e.Recipe)
			if dupErr != nil {
				return dupErr
			}
			if dupKey != "" {
				if landedSHA != "" {
					if _, uErr := tx.Exec(`UPDATE working_methods SET verified_sha = ?, updated_at = ? WHERE method_key = ?`, landedSHA, nowMS, dupKey); uErr != nil {
						return uErr
					}
				}
				if rErr := insertReport(tx, dupKey, itemID, runID, landedSHA, entryHash, "corroborated", nowMS); rErr != nil {
					return rErr
				}
				continue
			}
			if err := upsertMethodRow(tx, e, item.WorkingMethodOriginRunStaged, targetState, entryHash, landedSHA, nowMS); err != nil {
				return err
			}
			if rErr := insertReport(tx, e.MethodKey, itemID, runID, landedSHA, entryHash, "created", nowMS); rErr != nil {
				return rErr
			}
		default:
			return err
		}
	}
	return nil
}

func findDuplicateRecipeKey(r *store.Reader, commandsJSON, recipe string) (string, error) {
	var key string
	err := r.QueryRow(`SELECT method_key FROM working_methods WHERE state <> ? AND commands_json = ? AND recipe = ? ORDER BY CASE WHEN origin = 'tracked' THEN 0 ELSE 1 END, method_key ASC LIMIT 1`,
		item.WorkingMethodStateRetired, commandsJSON, recipe).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key, err
}

func insertReport(tx *store.Tx, methodKey, itemID, runID, landedSHA, entryHash, disposition string, nowMS int64) error {
	reportID := fmt.Sprintf("wmr-%s-%s", runID, shortHash(entryHash))
	_, err := tx.Exec(`INSERT OR IGNORE INTO working_method_reports (report_id, method_key, source_item_id, source_run_id, landed_sha, entry_hash, disposition, created_at) VALUES (?,?,?,?,?,?,?,?)`,
		reportID, methodKey, itemID, runID, landedSHA, entryHash, disposition, nowMS)
	return err
}

func appendMalformedEvent(tx *store.Tx, itemID, runID, errMsg, raw string, at time.Time) error {
	payload, _ := json.Marshal(map[string]any{
		"item_id": itemID,
		"run_id":  runID,
		"error":   errMsg,
		"raw":     raw,
	})
	var objID *string
	if itemID != "" {
		objID = &itemID
	}
	_, err := tx.Append(event.Event{
		Kind:       item.WorkingMethodMalformedKind,
		ObjectType: "item",
		ObjectID:   objID,
		Payload:    payload,
		At:         at,
	})
	return err
}

// RetireRunStagedForDefect retires active/candidate/suspect run-staged working methods matching
// a landed defect-* repair's (COMMAND, PATHS) (D-WM5).
func RetireRunStagedForDefect(ctx context.Context, dbPath, defectID string, at time.Time) ([]string, error) {
	if dbPath == "" || !strings.HasPrefix(defectID, "defect-") {
		return nil, nil
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var retired []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		retired, err = RetireRunStagedForDefectInTx(tx, defectID, at)
		return err
	})
	return retired, err
}

// RetireRunStagedForDefectInTx retires matching run-staged methods inside an open store.Tx.
func RetireRunStagedForDefectInTx(tx *store.Tx, defectID string, at time.Time) ([]string, error) {
	if !strings.HasPrefix(defectID, "defect-") {
		return nil, nil
	}
	var title, allowedJSON string
	err := tx.QueryRow(`SELECT COALESCE(title,''), COALESCE(allowed_paths,'[]') FROM items WHERE item_id = ?`, defectID).Scan(&title, &allowedJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	_ = json.Unmarshal([]byte(allowedJSON), &paths)
	command := extractDefectCommand(title)
	if command == "" {
		var critText string
		_ = tx.QueryRow(`SELECT COALESCE(text,'') FROM item_criteria WHERE item_id = ? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id")+` LIMIT 1`, defectID).Scan(&critText)
		command = extractDefectCommandFromCriterion(critText)
	}

	methods, err := ListMethods(tx.Reader(), "")
	if err != nil {
		return nil, err
	}
	reason := "superseded-by-defect-fix:" + defectID
	now := at.UTC()
	nowMS := now.UnixMilli()
	var retired []string
	for _, m := range methods {
		if m.Origin != item.WorkingMethodOriginRunStaged || m.State == item.WorkingMethodStateRetired {
			continue
		}
		if !defectMatchesMethod(m, command, paths) {
			continue
		}
		if _, err := tx.Exec(`UPDATE working_methods SET state = ?, retired_reason = ?, updated_at = ? WHERE method_key = ?`,
			item.WorkingMethodStateRetired, reason, nowMS, m.MethodKey); err != nil {
			return nil, err
		}
		key := m.MethodKey
		payload, _ := json.Marshal(map[string]any{
			"method_key": key,
			"reason":     reason,
			"defect_id":  defectID,
		})
		if _, err := tx.Append(event.Event{
			Kind:       WorkingMethodRetiredKind,
			ObjectType: "working-method",
			ObjectID:   &key,
			Payload:    payload,
			At:         now,
		}); err != nil {
			return nil, err
		}
		retired = append(retired, key)
	}
	return retired, nil
}

func extractDefectCommand(title string) string {
	start := strings.IndexByte(title, '`')
	if start < 0 {
		return ""
	}
	end := strings.IndexByte(title[start+1:], '`')
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(title[start+1 : start+1+end])
}

func extractDefectCommandFromCriterion(text string) string {
	const prefix = "Command: `"
	idx := strings.Index(text, prefix)
	if idx < 0 {
		return ""
	}
	rest := text[idx+len(prefix):]
	end := strings.IndexByte(rest, '`')
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

func defectMatchesMethod(m Method, command string, paths []string) bool {
	if command != "" && matchCommand(m.Commands, command) {
		if len(m.Paths) == 0 || len(paths) == 0 || pathsOverlap(m.Paths, paths) {
			return true
		}
	}
	if command == "" && len(m.Paths) > 0 && len(paths) > 0 && pathsOverlap(m.Paths, paths) {
		return true
	}
	return false
}

// SettleLandedRun settles any worker-reported working_methods for (itemID, runID) from
// either a parked call.offered payload or the run's log artifact, and retires matching
// run-staged methods if itemID is a defect-* repair.
func SettleLandedRun(ctx context.Context, dbPath, itemID, runID, landedSHA string, cfg settings.WorkingMethods, at time.Time) error {
	if dbPath == "" || itemID == "" {
		return nil
	}
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return SettleLandedRunInTx(ctx, tx, itemID, runID, landedSHA, cfg, at)
	})
}

// SettleLandedRunInTx performs SettleLandedRun inside an existing store.Tx.
func SettleLandedRunInTx(ctx context.Context, tx *store.Tx, itemID, runID, landedSHA string, cfg settings.WorkingMethods, at time.Time) error {
	if strings.HasPrefix(itemID, "defect-") {
		if _, err := RetireRunStagedForDefectInTx(tx, itemID, at); err != nil {
			return err
		}
	}
	if runID == "" {
		return nil
	}
	entries, malformed, excerpt, err := loadRunWorkingMethods(tx.Reader(), runID)
	if err != nil {
		return err
	}
	return SettleLandedReportsInTx(ctx, tx, itemID, runID, landedSHA, entries, malformed, excerpt, cfg, at)
}

func loadRunWorkingMethods(r *store.Reader, runID string) ([]item.WorkingMethodEntry, string, string, error) {
	var rawOffer []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind='call.offered' AND object_type='call' AND json_extract(payload,'$.run_id')=? AND COALESCE(json_extract(payload,'$.tool'),'') IN ('land','no_change','') ORDER BY seq DESC LIMIT 1`, runID).Scan(&rawOffer)
	if err == nil && len(rawOffer) > 0 {
		var offer struct {
			WorkingMethods []item.WorkingMethodEntry `json:"working_methods"`
		}
		if json.Unmarshal(rawOffer, &offer) == nil && len(offer.WorkingMethods) > 0 {
			return offer.WorkingMethods, "", "", nil
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", "", err
	}

	var refsJSON string
	err = r.QueryRow(`SELECT COALESCE(artifact_refs,'[]') FROM runs WHERE run_id = ?`, runID).Scan(&refsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	var refs []struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	if json.Unmarshal([]byte(refsJSON), &refs) != nil {
		return nil, "", "", nil
	}
	for _, ref := range refs {
		if ref.Kind != "log" || ref.Ref == "" {
			continue
		}
		raw, readErr := os.ReadFile(ref.Ref)
		if readErr != nil {
			continue
		}
		res := extract.ExtractWorkingMethods(string(raw))
		return ConvertExtractEntries(res.Entries), res.Malformed, res.RawExcerpt, nil
	}
	return nil, "", "", nil
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
