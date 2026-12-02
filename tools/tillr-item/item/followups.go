package item

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	OutsideWorkOriginKind = "worker-outside-work"

	OutsideWorkModeContinue = "continue"
	OutsideWorkModeBlock    = "block"

	OutsideWorkDispositionFiled        = "filed"
	OutsideWorkDispositionDeduplicated = "deduplicated"
	OutsideWorkDispositionHeldAtLimit  = "held-at-limit"
	OutsideWorkDispositionDismissed    = "dismissed"

	MaxOutsideWorkPerCall          = 16
	MaxOutsideWorkTitleBytes       = 200
	MaxOutsideWorkWordsBytes       = 16 * 1024
	MaxOutsideWorkCauseKeyBytes    = 160
	MaxOutsideWorkPaths            = 32
	MaxOutsideWorkCriteria         = 4
	MaxOutsideWorkCriterionBytes   = 500
	MaxOutsideWorkBlockReasonBytes = 200

	OutsideWorkDedupNamespace = "outside-work:"
)

// Event kinds registered for worker outside-work surfacing.
const (
	OutsideWorkDeduplicatedKind = "item.outside-work-deduplicated"
	OutsideWorkHeldAtLimitKind  = "item.outside-work-held-at-limit"
	OutsideWorkPromotedKind     = "item.outside-work-promoted"
	OutsideWorkDismissedKind    = "item.outside-work-dismissed"
	OutsideWorkMalformedKind    = "item.outside-work-malformed"
	OutsideWorkBlockedSelfKind  = "item.outside-work-blocked-self"
	OutsideWorkBlockRefusedKind = "item.outside-work-block-refused"
)

// OutsideWorkEntry is one structured outside-work report emitted by a lane worker.
type OutsideWorkEntry struct {
	Title       string   `json:"title"`
	Words       string   `json:"words"`
	CauseKey    string   `json:"cause_key,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	Criteria    []string `json:"criteria,omitempty"`
	Seat        string   `json:"seat,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	BlockReason string   `json:"block_reason,omitempty"`
}

// OutsideWorkInput supplies one worker run's outside-work entries to RecordOutsideWork.
type OutsideWorkInput struct {
	SourceItemID string
	SourceRunID  string
	OriginKind   string
	Entries      []OutsideWorkEntry
	MaxPerRun    int64
	MaxOpen      int64
	BypassCap    bool
	DenyList     DenyList
	At           time.Time
	By           string
	Via          string
}

// OutsideWorkEntryResult describes the disposition of one entry recorded by RecordOutsideWork.
type OutsideWorkEntryResult struct {
	FollowupLinkID string `json:"followup_link_id"`
	Mode           string `json:"mode"`
	BlockReason    string `json:"block_reason,omitempty"`
	Disposition    string `json:"disposition"`
	TargetItemID   string `json:"target_item_id,omitempty"`
	MatchedBy      string `json:"matched_by,omitempty"`
	LimitScope     string `json:"limit_scope,omitempty"`
	LimitValue     int64  `json:"limit_value,omitempty"`
	Replayed       bool   `json:"replayed,omitempty"`
}

// OutsideWorkResult summarizes all entries settled by RecordOutsideWork.
type OutsideWorkResult struct {
	Results      []OutsideWorkEntryResult `json:"results"`
	Filed        int                      `json:"filed"`
	Deduplicated int                      `json:"deduplicated"`
	HeldAtLimit  int                      `json:"held_at_limit"`
	Skipped      int                      `json:"skipped"`
}

// OutsideWorkRecord is one stored row from item_followups.
type OutsideWorkRecord struct {
	FollowupLinkID string   `json:"followup_link_id"`
	SourceItemID   string   `json:"source_item_id"`
	SourceRunID    string   `json:"source_run_id"`
	OriginKind     string   `json:"origin_kind"`
	Mode           string   `json:"mode"`
	BlockReason    string   `json:"block_reason,omitempty"`
	SavedRef       string   `json:"saved_ref,omitempty"`
	EntrySeq       int      `json:"entry_seq"`
	Title          string   `json:"title"`
	Words          string   `json:"words"`
	Criteria       []string `json:"criteria,omitempty"`
	Paths          []string `json:"paths,omitempty"`
	Seat           string   `json:"seat"`
	DedupKey       string   `json:"dedup_key,omitempty"`
	Disposition    string   `json:"disposition"`
	TargetItemID   string   `json:"target_item_id,omitempty"`
	LimitScope     string   `json:"limit_scope,omitempty"`
	LimitValue     int64    `json:"limit_value,omitempty"`
	DecidedBy      string   `json:"decided_by,omitempty"`
	DecidedReason  string   `json:"decided_reason,omitempty"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// OutsideWorkFilter restricts ListOutsideWork results.
type OutsideWorkFilter struct {
	HeldOnly     bool
	Disposition  string
	Mode         string
	SourceItemID string
	TargetItemID string
}

// PromoteOutsideWorkInput names a held-at-limit or dismissed followup to promote.
type PromoteOutsideWorkInput struct {
	FollowupLinkID string
	By             string
	DenyList       DenyList
	At             time.Time
}

// PromoteOutsideWorkResult describes the promoted followup and any coalesced siblings.
type PromoteOutsideWorkResult struct {
	Record         OutsideWorkRecord `json:"record"`
	CoalescedIDs   []string          `json:"coalesced_ids,omitempty"`
	RepointedItems []string          `json:"repointed_items,omitempty"`
}

// DismissOutsideWorkInput names a held-at-limit followup to dismiss reversibly.
type DismissOutsideWorkInput struct {
	FollowupLinkID string
	By             string
	Reason         string
	At             time.Time
}

// ShowFollowup is the outbound followup projection on tillr item show.
type ShowFollowup struct {
	FollowupLinkID string   `json:"followup_link_id"`
	SourceRunID    string   `json:"source_run_id"`
	Mode           string   `json:"mode"`
	BlockReason    string   `json:"block_reason,omitempty"`
	SavedRef       string   `json:"saved_ref,omitempty"`
	Disposition    string   `json:"disposition"`
	TargetItemID   string   `json:"target_item_id,omitempty"`
	LimitScope     string   `json:"limit_scope,omitempty"`
	LimitValue     int64    `json:"limit_value,omitempty"`
	Title          string   `json:"title"`
	Words          string   `json:"words"`
	Paths          []string `json:"paths,omitempty"`
	Criteria       []string `json:"criteria,omitempty"`
	Seat           string   `json:"seat"`
	DedupKey       string   `json:"dedup_key,omitempty"`
	DecidedBy      string   `json:"decided_by,omitempty"`
	DecidedReason  string   `json:"decided_reason,omitempty"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// ShowFollowupOrigin is the inbound followup_origins projection on tillr item show.
type ShowFollowupOrigin struct {
	FollowupLinkID string `json:"followup_link_id"`
	SourceItemID   string `json:"source_item_id"`
	SourceRunID    string `json:"source_run_id"`
	Mode           string `json:"mode"`
	BlockReason    string `json:"block_reason,omitempty"`
	SavedRef       string `json:"saved_ref,omitempty"`
	Disposition    string `json:"disposition"`
	Title          string `json:"title"`
	CreatedAt      string `json:"created_at"`
}

// NormalizeOutsideWorkTitle trims, strips backticks, lowercases, and collapses
// internal whitespace runs to a single space for M2 title deduplication.
func NormalizeOutsideWorkTitle(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ToLower(s)
	return strings.Join(strings.Fields(s), " ")
}

// ValidateOutsideWorkEntry validates and normalizes one OutsideWorkEntry in place.
func ValidateOutsideWorkEntry(e *OutsideWorkEntry, defaultMode string) error {
	e.Title = strings.TrimSpace(e.Title)
	if len(e.Title) == 0 || len(e.Title) > MaxOutsideWorkTitleBytes {
		return Rejectionf("outside-work-title", "", "outside-work title must be 1..%d UTF-8 bytes", MaxOutsideWorkTitleBytes)
	}
	if strings.ContainsAny(e.Title, "\r\n") {
		return Rejectionf("outside-work-title", "", "outside-work title must be a single line")
	}
	if strings.Contains(e.Title, "{{") {
		return Rejectionf("outside-work-title", "", "outside-work title must not contain `{{`")
	}
	if len(e.Words) > MaxOutsideWorkWordsBytes {
		return Rejectionf("outside-work-words", "", "outside-work words must be at most %d UTF-8 bytes", MaxOutsideWorkWordsBytes)
	}
	if _, err := IdeaHash([]byte(e.Words)); err != nil {
		return err
	}
	e.CauseKey = strings.TrimSpace(e.CauseKey)
	if e.CauseKey != "" {
		if len(e.CauseKey) > MaxOutsideWorkCauseKeyBytes {
			return Rejectionf("outside-work-cause-key", "", "outside-work cause_key must be at most %d bytes", MaxOutsideWorkCauseKeyBytes)
		}
		for i := 0; i < len(e.CauseKey); i++ {
			b := e.CauseKey[i]
			if b < 0x21 || b > 0x7e {
				return Rejectionf("outside-work-cause-key", "", "outside-work cause_key must contain only ASCII graphic characters")
			}
		}
	}
	if len(e.Paths) > MaxOutsideWorkPaths {
		return Rejectionf("outside-work-paths", "", "outside-work paths may have at most %d entries", MaxOutsideWorkPaths)
	}
	cleanPaths := make([]string, 0, len(e.Paths))
	for _, rawP := range e.Paths {
		p := filepath.ToSlash(strings.TrimSpace(rawP))
		if p == "" || strings.HasPrefix(p, "/") {
			return Rejectionf("outside-work-paths", "", "outside-work path %q must be repo-relative", rawP)
		}
		cleaned := path.Clean(p)
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
			return Rejectionf("outside-work-paths", "", "outside-work path %q must not escape the repository", rawP)
		}
		cleanPaths = append(cleanPaths, cleaned)
	}
	e.Paths = cleanPaths

	if len(e.Criteria) > MaxOutsideWorkCriteria {
		return Rejectionf("outside-work-criteria", "", "outside-work criteria may have at most %d entries", MaxOutsideWorkCriteria)
	}
	cleanCriteria := make([]string, 0, len(e.Criteria))
	for _, rawC := range e.Criteria {
		c := strings.TrimSpace(rawC)
		if len(c) == 0 || len(c) > MaxOutsideWorkCriterionBytes {
			return Rejectionf("outside-work-criteria", "", "outside-work criterion must be 1..%d UTF-8 bytes", MaxOutsideWorkCriterionBytes)
		}
		if strings.ContainsAny(c, "\r\n") {
			return Rejectionf("outside-work-criteria", "", "outside-work criterion must be a single line")
		}
		if strings.Contains(c, "{{") {
			return Rejectionf("outside-work-criteria", "", "outside-work criterion must not contain `{{`")
		}
		cleanCriteria = append(cleanCriteria, c)
	}
	e.Criteria = cleanCriteria

	e.Seat = strings.TrimSpace(e.Seat)
	if e.Seat == "" {
		e.Seat = "build"
	}
	if e.Seat != "build" && e.Seat != "design" {
		return Rejectionf("outside-work-seat", "", "outside-work seat %q must be \"build\" or \"design\"", e.Seat)
	}

	e.Mode = strings.TrimSpace(e.Mode)
	if e.Mode == "" {
		e.Mode = defaultMode
	}
	if e.Mode == "" {
		e.Mode = OutsideWorkModeContinue
	}
	if e.Mode != OutsideWorkModeContinue && e.Mode != OutsideWorkModeBlock {
		return Rejectionf("outside-work-mode", "", "outside-work mode %q must be \"continue\" or \"block\"", e.Mode)
	}

	e.BlockReason = strings.TrimSpace(e.BlockReason)
	if e.Mode == OutsideWorkModeBlock {
		if e.BlockReason == "" {
			e.BlockReason = e.Title
		}
		if strings.ContainsAny(e.BlockReason, "\r\n") {
			return Rejectionf("outside-work-block-reason", "", "outside-work block_reason must be a single line")
		}
		if len(e.BlockReason) > MaxOutsideWorkBlockReasonBytes {
			return Rejectionf("outside-work-block-reason", "", "outside-work block_reason must be at most %d UTF-8 bytes", MaxOutsideWorkBlockReasonBytes)
		}
	} else {
		e.BlockReason = ""
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func canonicalOutsideWorkDedupKey(title, causeKey string) string {
	if causeKey != "" {
		return OutsideWorkDedupNamespace + causeKey
	}
	return OutsideWorkDedupNamespace + "title-" + sha256Hex([]byte(NormalizeOutsideWorkTitle(title)))[:12]
}

func outsideWorkEntryHash(e OutsideWorkEntry, dedupKey string) string {
	payload, _ := json.Marshal([]any{
		e.Mode,
		NormalizeOutsideWorkTitle(e.Title),
		strings.TrimSpace(e.Words),
		dedupKey,
		e.Seat,
		e.Criteria,
		e.Paths,
	})
	return sha256Hex(payload)
}

func outsideWorkProvenanceWords(words, sourceItemID, sourceRunID string) []byte {
	trimmed := strings.TrimRight(words, "\r\n")
	return []byte(fmt.Sprintf("%s\n\n---\nReported outside work: item=%s run=%s", trimmed, sourceItemID, sourceRunID))
}

func findOpenOutsideWorkMatch(r *store.Reader, d definition.Definition, excludeItemID, dedupKey, title, words string) (targetID, matchedBy string, err error) {
	// M1: canonical dedup_key against open request_words and open item_followups.
	if dedupKey != "" {
		rows, err := r.Query(
			`SELECT rw.item_id, i.state FROM request_words rw JOIN items i USING(item_id)
			 WHERE rw.dedup_key = ? AND rw.item_id != ?
			 ORDER BY i.updated_at ASC, rw.item_id ASC`,
			dedupKey, excludeItemID,
		)
		if err != nil {
			return "", "", Internalf("checking M1 request_words dedup_key %q: %v", dedupKey, err)
		}
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				rows.Close()
				return "", "", Internalf("scanning M1 request_words: %v", err)
			}
			if isOpenState(d, state) {
				rows.Close()
				return id, "dedup_key", nil
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", "", Internalf("iterating M1 request_words: %v", err)
		}
		rows.Close()

		frows, err := r.Query(
			`SELECT f.target_item_id, i.state FROM item_followups f JOIN items i ON i.item_id = f.target_item_id
			 WHERE f.dedup_key = ? AND f.target_item_id IS NOT NULL AND f.target_item_id != ?
			 ORDER BY i.updated_at ASC, f.target_item_id ASC`,
			dedupKey, excludeItemID,
		)
		if err != nil {
			return "", "", Internalf("checking M1 item_followups dedup_key %q: %v", dedupKey, err)
		}
		for frows.Next() {
			var id, state string
			if err := frows.Scan(&id, &state); err != nil {
				frows.Close()
				return "", "", Internalf("scanning M1 item_followups: %v", err)
			}
			if isOpenState(d, state) {
				frows.Close()
				return id, "dedup_key", nil
			}
		}
		if err := frows.Err(); err != nil {
			frows.Close()
			return "", "", Internalf("iterating M1 item_followups: %v", err)
		}
		frows.Close()
	}

	// M2: normalized open-item title across all open items.
	wantNorm := NormalizeOutsideWorkTitle(title)
	if wantNorm != "" {
		rows, err := r.Query(
			`SELECT item_id, title, state FROM items WHERE item_id != ? ORDER BY rowid ASC, item_id ASC`,
			excludeItemID,
		)
		if err != nil {
			return "", "", Internalf("checking M2 open titles: %v", err)
		}
		for rows.Next() {
			var id, itemTitle, state string
			if err := rows.Scan(&id, &itemTitle, &state); err != nil {
				rows.Close()
				return "", "", Internalf("scanning M2 open titles: %v", err)
			}
			if isOpenState(d, state) && NormalizeOutsideWorkTitle(itemTitle) == wantNorm {
				rows.Close()
				return id, "open_title", nil
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", "", Internalf("iterating M2 open titles: %v", err)
		}
		rows.Close()
	}

	// M3: trimmed report-body digest across open item_followups.
	wantDigest := sha256Hex([]byte(strings.TrimSpace(words)))
	frows, err := r.Query(
		`SELECT f.target_item_id, f.words, i.state FROM item_followups f JOIN items i ON i.item_id = f.target_item_id
		 WHERE f.target_item_id IS NOT NULL AND f.target_item_id != ?
		 ORDER BY f.created_at ASC, f.followup_link_id ASC`,
		excludeItemID,
	)
	if err != nil {
		return "", "", Internalf("checking M3 words digest: %v", err)
	}
	defer frows.Close()
	for frows.Next() {
		var id, state string
		var rawWords []byte
		if err := frows.Scan(&id, &rawWords, &state); err != nil {
			return "", "", Internalf("scanning M3 words digest: %v", err)
		}
		if isOpenState(d, state) && sha256Hex([]byte(strings.TrimSpace(string(rawWords)))) == wantDigest {
			return id, "words_digest", nil
		}
	}
	if err := frows.Err(); err != nil {
		return "", "", Internalf("iterating M3 words digest: %v", err)
	}
	return "", "", nil
}

func countOutsideWorkUsage(r *store.Reader, d definition.Definition, sourceRunID, originKind string) (perRunUsed, openUsed int64, err error) {
	if err := r.QueryRow(
		`SELECT count(*) FROM item_followups WHERE source_run_id = ? AND origin_kind = ? AND disposition = ?`,
		sourceRunID, originKind, OutsideWorkDispositionFiled,
	).Scan(&perRunUsed); err != nil {
		return 0, 0, Internalf("counting per_run_used: %v", err)
	}
	rows, err := r.Query(
		`SELECT DISTINCT f.target_item_id, i.state FROM item_followups f JOIN items i ON i.item_id = f.target_item_id
		 WHERE f.origin_kind = ? AND f.disposition = ? AND f.target_item_id IS NOT NULL`,
		originKind, OutsideWorkDispositionFiled,
	)
	if err != nil {
		return 0, 0, Internalf("counting open_used: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return 0, 0, Internalf("scanning open_used: %v", err)
		}
		if isOpenState(d, state) {
			openUsed++
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, Internalf("iterating open_used: %v", err)
	}
	return perRunUsed, openUsed, nil
}

// RecordOutsideWork settles one worker run's outside-work entries inside the caller's WriteTx.
func RecordOutsideWork(ctx context.Context, tx *store.Tx, in OutsideWorkInput) (OutsideWorkResult, error) {
	var out OutsideWorkResult
	sourceItemID := strings.TrimSpace(in.SourceItemID)
	sourceRunID := strings.TrimSpace(in.SourceRunID)
	if sourceItemID == "" {
		return out, Rejectionf("source-item-required", "", "source_item_id is required")
	}
	if sourceRunID == "" {
		return out, Rejectionf("source-run-required", sourceItemID, "source_run_id is required")
	}
	originKind := strings.TrimSpace(in.OriginKind)
	if originKind == "" {
		originKind = OutsideWorkOriginKind
	}
	by := strings.TrimSpace(in.By)
	if by == "" {
		by = "tillr-drain"
	}
	via := strings.TrimSpace(in.Via)
	if via == "" {
		via = "outside-work"
	}
	at := in.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if len(in.Entries) > MaxOutsideWorkPerCall {
		return out, Rejectionf("outside-work-too-many", sourceItemID, "at most %d outside-work entries may be recorded per call", MaxOutsideWorkPerCall)
	}

	r := tx.Reader()
	var sourceTitle string
	err := r.QueryRow(`SELECT title FROM items WHERE item_id = ?`, sourceItemID).Scan(&sourceTitle)
	if errors.Is(err, sql.ErrNoRows) {
		return out, Rejectionf("not-found", sourceItemID, "no item %q in this store", sourceItemID)
	}
	if err != nil {
		return out, Internalf("reading source item %q: %v", sourceItemID, err)
	}
	sourceNormTitle := NormalizeOutsideWorkTitle(sourceTitle)

	def, err := itemDefinition(r)
	if err != nil {
		return out, err
	}

	nowStr := at.Format(time.RFC3339Nano)
	for i, rawEntry := range in.Entries {
		entry := rawEntry
		if err := ValidateOutsideWorkEntry(&entry, OutsideWorkModeContinue); err != nil {
			return out, err
		}
		dedupKey := canonicalOutsideWorkDedupKey(entry.Title, entry.CauseKey)
		entryHash := outsideWorkEntryHash(entry, dedupKey)

		// 1. Idempotent run replay check.
		var existingLinkID, existingMode, existingReason, existingDisp, existingScope string
		var existingTarget sql.NullString
		var existingLimitVal int64
		err := r.QueryRow(
			`SELECT followup_link_id, mode, block_reason, disposition, target_item_id, limit_scope, limit_value
			 FROM item_followups WHERE source_run_id = ? AND origin_kind = ? AND entry_hash = ?`,
			sourceRunID, originKind, entryHash,
		).Scan(&existingLinkID, &existingMode, &existingReason, &existingDisp, &existingTarget, &existingScope, &existingLimitVal)
		if err == nil {
			out.Results = append(out.Results, OutsideWorkEntryResult{
				FollowupLinkID: existingLinkID,
				Mode:           existingMode,
				BlockReason:    existingReason,
				Disposition:    existingDisp,
				TargetItemID:   existingTarget.String,
				LimitScope:     existingScope,
				LimitValue:     existingLimitVal,
				Replayed:       true,
			})
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, Internalf("checking followup replay: %v", err)
		}

		// 2. Self-title skip.
		if NormalizeOutsideWorkTitle(entry.Title) == sourceNormTitle {
			out.Skipped++
			continue
		}

		linkID := "fup-" + sha256Hex([]byte(fmt.Sprintf("%s:%s:%s:%d", sourceRunID, originKind, entryHash, i)))[:12]
		criteriaJSON, _ := json.Marshal(entry.Criteria)
		pathsJSON, _ := json.Marshal(entry.Paths)

		// 3. Open-item deduplication (M1 -> M2 -> M3) before limit checks.
		matchedID, matchedBy, err := findOpenOutsideWorkMatch(r, def, sourceItemID, dedupKey, entry.Title, entry.Words)
		if err != nil {
			return out, err
		}
		if matchedID != "" {
			if _, err := tx.Exec(
				`INSERT INTO item_followups(
					followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason,
					saved_ref, entry_seq, entry_hash, title, words, criteria_json, paths_json, seat,
					dedup_key, disposition, target_item_id, limit_scope, limit_value,
					decided_by, decided_reason, created_at, updated_at
				) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				linkID, sourceItemID, sourceRunID, originKind, entry.Mode, entry.BlockReason,
				"", i, entryHash, entry.Title, []byte(entry.Words), string(criteriaJSON), string(pathsJSON), entry.Seat,
				dedupKey, OutsideWorkDispositionDeduplicated, matchedID, "", 0,
				"", "", nowStr, nowStr,
			); err != nil {
				return out, Internalf("inserting deduplicated followup %s: %v", linkID, err)
			}
			body, _ := json.Marshal(map[string]any{
				"followup_link_id": linkID,
				"source_item_id":   sourceItemID,
				"source_run_id":    sourceRunID,
				"mode":             entry.Mode,
				"target_item_id":   matchedID,
				"matched_by":       matchedBy,
			})
			if _, err := tx.Append(event.Event{
				Kind:       OutsideWorkDeduplicatedKind,
				ObjectType: "item",
				ObjectID:   &matchedID,
				Payload:    body,
				At:         at,
			}); err != nil {
				return out, Internalf("appending %s event: %v", OutsideWorkDeduplicatedKind, err)
			}
			out.Deduplicated++
			out.Results = append(out.Results, OutsideWorkEntryResult{
				FollowupLinkID: linkID,
				Mode:           entry.Mode,
				BlockReason:    entry.BlockReason,
				Disposition:    OutsideWorkDispositionDeduplicated,
				TargetItemID:   matchedID,
				MatchedBy:      matchedBy,
			})
			continue
		}

		// 4. Limit check (pure state counting).
		if !in.BypassCap {
			perRunUsed, openUsed, err := countOutsideWorkUsage(r, def, sourceRunID, originKind)
			if err != nil {
				return out, err
			}
			limitScope := ""
			var limitValue int64
			switch {
			case perRunUsed >= in.MaxPerRun:
				limitScope = "per-run"
				limitValue = in.MaxPerRun
			case openUsed >= in.MaxOpen:
				limitScope = "max-open"
				limitValue = in.MaxOpen
			}
			if limitScope != "" {
				if _, err := tx.Exec(
					`INSERT INTO item_followups(
						followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason,
						saved_ref, entry_seq, entry_hash, title, words, criteria_json, paths_json, seat,
						dedup_key, disposition, target_item_id, limit_scope, limit_value,
						decided_by, decided_reason, created_at, updated_at
					) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULL,?,?,?,?,?,?)`,
					linkID, sourceItemID, sourceRunID, originKind, entry.Mode, entry.BlockReason,
					"", i, entryHash, entry.Title, []byte(entry.Words), string(criteriaJSON), string(pathsJSON), entry.Seat,
					dedupKey, OutsideWorkDispositionHeldAtLimit, limitScope, limitValue,
					"", "", nowStr, nowStr,
				); err != nil {
					return out, Internalf("inserting held-at-limit followup %s: %v", linkID, err)
				}
				body, _ := json.Marshal(map[string]any{
					"followup_link_id": linkID,
					"source_item_id":   sourceItemID,
					"source_run_id":    sourceRunID,
					"mode":             entry.Mode,
					"limit_scope":      limitScope,
					"limit_value":      limitValue,
					"title":            entry.Title,
				})
				if _, err := tx.Append(event.Event{
					Kind:       OutsideWorkHeldAtLimitKind,
					ObjectType: "item",
					ObjectID:   &sourceItemID,
					Payload:    body,
					At:         at,
				}); err != nil {
					return out, Internalf("appending %s event: %v", OutsideWorkHeldAtLimitKind, err)
				}
				out.HeldAtLimit++
				out.Results = append(out.Results, OutsideWorkEntryResult{
					FollowupLinkID: linkID,
					Mode:           entry.Mode,
					BlockReason:    entry.BlockReason,
					Disposition:    OutsideWorkDispositionHeldAtLimit,
					LimitScope:     limitScope,
					LimitValue:     limitValue,
				})
				continue
			}
		}

		// 5. File new ordinary request item with provenance trailer.
		filing := RequestFiling{
			Words:        outsideWorkProvenanceWords(entry.Words, sourceItemID, sourceRunID),
			Title:        entry.Title,
			Seat:         entry.Seat,
			SeatExplicit: entry.Seat == "design",
			Workflow:     RequestDefaultWorkflow[entry.Seat],
			Paths:        entry.Paths,
			DenyList:     in.DenyList,
			Criteria:     entry.Criteria,
			FiledBy:      fmt.Sprintf("worker:%s/%s", sourceItemID, sourceRunID),
			DedupKey:     dedupKey,
			Ordinary:     true,
			Destination:  Destination{To: "last"},
			At:           at,
			By:           by,
			Via:          via,
		}
		env, err := FileRequest(ctx, tx, filing)
		if err != nil {
			return out, err
		}
		var filedAnswer struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &filedAnswer); err != nil || filedAnswer.ItemID == "" {
			return out, Internalf("reading filed item_id from FileRequest: %v", err)
		}
		targetID := filedAnswer.ItemID
		if _, err := tx.Exec(
			`INSERT INTO item_followups(
				followup_link_id, source_item_id, source_run_id, origin_kind, mode, block_reason,
				saved_ref, entry_seq, entry_hash, title, words, criteria_json, paths_json, seat,
				dedup_key, disposition, target_item_id, limit_scope, limit_value,
				decided_by, decided_reason, created_at, updated_at
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			linkID, sourceItemID, sourceRunID, originKind, entry.Mode, entry.BlockReason,
			"", i, entryHash, entry.Title, []byte(entry.Words), string(criteriaJSON), string(pathsJSON), entry.Seat,
			dedupKey, OutsideWorkDispositionFiled, targetID, "", 0,
			"", "", nowStr, nowStr,
		); err != nil {
			return out, Internalf("inserting filed followup %s: %v", linkID, err)
		}
		out.Filed++
		out.Results = append(out.Results, OutsideWorkEntryResult{
			FollowupLinkID: linkID,
			Mode:           entry.Mode,
			BlockReason:    entry.BlockReason,
			Disposition:    OutsideWorkDispositionFiled,
			TargetItemID:   targetID,
		})
	}
	return out, nil
}

func scanOutsideWorkRecord(scan func(dest ...any) error) (OutsideWorkRecord, error) {
	var rec OutsideWorkRecord
	var rawWords []byte
	var criteriaJSON, pathsJSON string
	var target sql.NullString
	if err := scan(
		&rec.FollowupLinkID, &rec.SourceItemID, &rec.SourceRunID, &rec.OriginKind,
		&rec.Mode, &rec.BlockReason, &rec.SavedRef, &rec.EntrySeq,
		&rec.Title, &rawWords, &criteriaJSON, &pathsJSON, &rec.Seat,
		&rec.DedupKey, &rec.Disposition, &target, &rec.LimitScope, &rec.LimitValue,
		&rec.DecidedBy, &rec.DecidedReason, &rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return OutsideWorkRecord{}, err
	}
	rec.Words = string(rawWords)
	rec.TargetItemID = target.String
	_ = json.Unmarshal([]byte(criteriaJSON), &rec.Criteria)
	_ = json.Unmarshal([]byte(pathsJSON), &rec.Paths)
	return rec, nil
}

// ListOutsideWork returns item_followups rows matching the optional filter.
func ListOutsideWork(r *store.Reader, filter OutsideWorkFilter) ([]OutsideWorkRecord, error) {
	var clauses []string
	var args []any
	if filter.HeldOnly {
		clauses = append(clauses, "disposition = ?")
		args = append(args, OutsideWorkDispositionHeldAtLimit)
	} else if filter.Disposition != "" {
		clauses = append(clauses, "disposition = ?")
		args = append(args, filter.Disposition)
	}
	if filter.Mode != "" {
		if filter.Mode != OutsideWorkModeContinue && filter.Mode != OutsideWorkModeBlock {
			return nil, Usagef("invalid --mode %q: want continue or block", filter.Mode)
		}
		clauses = append(clauses, "mode = ?")
		args = append(args, filter.Mode)
	}
	if filter.SourceItemID != "" {
		clauses = append(clauses, "source_item_id = ?")
		args = append(args, filter.SourceItemID)
	}
	if filter.TargetItemID != "" {
		clauses = append(clauses, "target_item_id = ?")
		args = append(args, filter.TargetItemID)
	}
	query := `SELECT followup_link_id, source_item_id, source_run_id, origin_kind,
		mode, block_reason, saved_ref, entry_seq,
		title, words, criteria_json, paths_json, seat,
		dedup_key, disposition, target_item_id, limit_scope, limit_value,
		decided_by, decided_reason, created_at, updated_at
		FROM item_followups`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at ASC, entry_seq ASC, followup_link_id ASC"

	rows, err := r.Query(query, args...)
	if err != nil {
		return nil, Internalf("listing outside-work reports: %v", err)
	}
	defer rows.Close()
	records := []OutsideWorkRecord{}
	for rows.Next() {
		rec, err := scanOutsideWorkRecord(rows.Scan)
		if err != nil {
			return nil, Internalf("scanning outside-work report: %v", err)
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("iterating outside-work reports: %v", err)
	}
	return records, nil
}

// PromoteOutsideWork promotes one held-at-limit or dismissed outside-work report,
// coalescing sibling held duplicates and re-pointing any owner-parked self-block waiters.
func PromoteOutsideWork(ctx context.Context, tx *store.Tx, in PromoteOutsideWorkInput) (PromoteOutsideWorkResult, error) {
	var res PromoteOutsideWorkResult
	linkID := strings.TrimSpace(in.FollowupLinkID)
	by := strings.TrimSpace(in.By)
	if linkID == "" {
		return res, Usagef("outside-work file needs a followup_link_id")
	}
	if by == "" {
		return res, Usagef("outside-work file needs --by <who>")
	}
	at := in.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	nowStr := at.Format(time.RFC3339Nano)

	r := tx.Reader()
	row := r.QueryRow(
		`SELECT followup_link_id, source_item_id, source_run_id, origin_kind,
			mode, block_reason, saved_ref, entry_seq,
			title, words, criteria_json, paths_json, seat,
			dedup_key, disposition, target_item_id, limit_scope, limit_value,
			decided_by, decided_reason, created_at, updated_at
		 FROM item_followups WHERE followup_link_id = ?`,
		linkID,
	)
	rec, err := scanOutsideWorkRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return res, Rejectionf("followup-not-found", linkID, "no outside-work report %q in this store", linkID)
	}
	if err != nil {
		return res, Internalf("reading outside-work report %q: %v", linkID, err)
	}
	if rec.Disposition != OutsideWorkDispositionHeldAtLimit && rec.Disposition != OutsideWorkDispositionDismissed {
		return res, Rejectionf("followup-already-settled", linkID, "outside-work report %q is already %s (target %s)", linkID, rec.Disposition, rec.TargetItemID)
	}

	def, err := itemDefinition(r)
	if err != nil {
		return res, err
	}

	matchedID, _, err := findOpenOutsideWorkMatch(r, def, rec.SourceItemID, rec.DedupKey, rec.Title, rec.Words)
	if err != nil {
		return res, err
	}
	var targetID, newDisp string
	if matchedID != "" {
		targetID = matchedID
		newDisp = OutsideWorkDispositionDeduplicated
	} else {
		filing := RequestFiling{
			Words:        outsideWorkProvenanceWords(rec.Words, rec.SourceItemID, rec.SourceRunID),
			Title:        rec.Title,
			Seat:         rec.Seat,
			SeatExplicit: rec.Seat == "design",
			Workflow:     RequestDefaultWorkflow[rec.Seat],
			Paths:        rec.Paths,
			DenyList:     in.DenyList,
			Criteria:     rec.Criteria,
			FiledBy:      fmt.Sprintf("worker:%s/%s", rec.SourceItemID, rec.SourceRunID),
			DedupKey:     rec.DedupKey,
			Ordinary:     true,
			Destination:  Destination{To: "last"},
			At:           at,
			By:           by,
			Via:          "outside-work-promote",
		}
		env, err := FileRequest(ctx, tx, filing)
		if err != nil {
			return res, err
		}
		var filedAnswer struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &filedAnswer); err != nil || filedAnswer.ItemID == "" {
			return res, Internalf("reading promoted item_id from FileRequest: %v", err)
		}
		targetID = filedAnswer.ItemID
		newDisp = OutsideWorkDispositionFiled
	}

	if _, err := tx.Exec(
		`UPDATE item_followups SET disposition = ?, target_item_id = ?, decided_by = ?, decided_reason = '', updated_at = ?
		 WHERE followup_link_id = ?`,
		newDisp, targetID, by, nowStr, linkID,
	); err != nil {
		return res, Internalf("updating promoted followup %s: %v", linkID, err)
	}
	rec.Disposition = newDisp
	rec.TargetItemID = targetID
	rec.DecidedBy = by
	rec.DecidedReason = ""
	rec.UpdatedAt = nowStr

	// Coalesce sibling held-at-limit rows sharing dedup_key or normalized title.
	heldRows, err := r.Query(
		`SELECT followup_link_id, source_item_id, mode, block_reason, title, dedup_key
		 FROM item_followups
		 WHERE disposition = ? AND followup_link_id != ?
		 ORDER BY created_at ASC, entry_seq ASC, followup_link_id ASC`,
		OutsideWorkDispositionHeldAtLimit, linkID,
	)
	if err != nil {
		return res, Internalf("querying sibling held-at-limit rows: %v", err)
	}
	type sibling struct {
		linkID      string
		sourceItem  string
		mode        string
		blockReason string
	}
	var toCoalesce []sibling
	wantNorm := NormalizeOutsideWorkTitle(rec.Title)
	for heldRows.Next() {
		var s sibling
		var sTitle, sDedup string
		if err := heldRows.Scan(&s.linkID, &s.sourceItem, &s.mode, &s.blockReason, &sTitle, &sDedup); err != nil {
			heldRows.Close()
			return res, Internalf("scanning sibling held-at-limit row: %v", err)
		}
		if (rec.DedupKey != "" && sDedup == rec.DedupKey) || NormalizeOutsideWorkTitle(sTitle) == wantNorm {
			toCoalesce = append(toCoalesce, s)
		}
	}
	if err := heldRows.Err(); err != nil {
		heldRows.Close()
		return res, Internalf("iterating sibling held-at-limit rows: %v", err)
	}
	heldRows.Close()

	for _, s := range toCoalesce {
		if _, err := tx.Exec(
			`UPDATE item_followups SET disposition = ?, target_item_id = ?, decided_by = ?, updated_at = ?
			 WHERE followup_link_id = ?`,
			OutsideWorkDispositionDeduplicated, targetID, by, nowStr, s.linkID,
		); err != nil {
			return res, Internalf("coalescing sibling followup %s: %v", s.linkID, err)
		}
		res.CoalescedIDs = append(res.CoalescedIDs, s.linkID)
	}

	// Re-point any owner-parked mode='block' waiters onto targetID.
	repointCandidates := append([]sibling{{
		linkID:      rec.FollowupLinkID,
		sourceItem:  rec.SourceItemID,
		mode:        rec.Mode,
		blockReason: rec.BlockReason,
	}}, toCoalesce...)
	repointedSet := map[string]bool{}
	for _, c := range repointCandidates {
		if c.mode != OutsideWorkModeBlock || c.sourceItem == "" || c.sourceItem == targetID {
			continue
		}
		var state, waitingRaw string
		err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id = ?`, c.sourceItem).Scan(&state, &waitingRaw)
		if err != nil {
			continue
		}
		if state != "blocked" || !strings.Contains(waitingRaw, c.linkID) {
			continue
		}
		var w WaitingOn
		if err := json.Unmarshal([]byte(waitingRaw), &w); err != nil || w.Waiter != "owner" {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, 'blocked_by')`,
			c.sourceItem, targetID,
		); err != nil {
			return res, Internalf("adding blocked_by edge for %s -> %s: %v", c.sourceItem, targetID, err)
		}
		reason := c.blockReason
		if reason == "" {
			reason = rec.Title
		}
		if len(reason) > MaxOutsideWorkBlockReasonBytes {
			reason = reason[:MaxOutsideWorkBlockReasonBytes]
		}
		newWait, _ := json.Marshal(WaitingOn{
			Waiter: "item:" + targetID,
			Reason: "surfaced-blocker: " + reason,
		})
		if _, err := tx.Exec(
			`UPDATE items SET waiting_on = ?, updated_at = ? WHERE item_id = ?`,
			string(newWait), nowStr, c.sourceItem,
		); err != nil {
			return res, Internalf("repointing waiting_on for %s: %v", c.sourceItem, err)
		}
		if !repointedSet[c.sourceItem] {
			repointedSet[c.sourceItem] = true
			res.RepointedItems = append(res.RepointedItems, c.sourceItem)
		}
	}
	slices.Sort(res.RepointedItems)

	body, _ := json.Marshal(map[string]any{
		"followup_link_id": linkID,
		"target_item_id":   targetID,
		"disposition":      newDisp,
		"coalesced_ids":    res.CoalescedIDs,
		"repointed_items":  res.RepointedItems,
		"by":               by,
	})
	if _, err := tx.Append(event.Event{
		Kind:       OutsideWorkPromotedKind,
		ObjectType: "item",
		ObjectID:   &targetID,
		Payload:    body,
		At:         at,
	}); err != nil {
		return res, Internalf("appending %s event: %v", OutsideWorkPromotedKind, err)
	}
	res.Record = rec
	return res, nil
}

// DismissOutsideWork marks one held-at-limit outside-work report as dismissed.
// The row stays in item_followups and can still be promoted later via PromoteOutsideWork.
func DismissOutsideWork(ctx context.Context, tx *store.Tx, in DismissOutsideWorkInput) (OutsideWorkRecord, error) {
	linkID := strings.TrimSpace(in.FollowupLinkID)
	by := strings.TrimSpace(in.By)
	reason := strings.TrimSpace(in.Reason)
	if linkID == "" {
		return OutsideWorkRecord{}, Usagef("outside-work dismiss needs a followup_link_id")
	}
	if by == "" {
		return OutsideWorkRecord{}, Usagef("outside-work dismiss needs --by <who>")
	}
	if reason == "" {
		return OutsideWorkRecord{}, Usagef("outside-work dismiss needs --reason <text>")
	}
	at := in.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	nowStr := at.Format(time.RFC3339Nano)

	r := tx.Reader()
	row := r.QueryRow(
		`SELECT followup_link_id, source_item_id, source_run_id, origin_kind,
			mode, block_reason, saved_ref, entry_seq,
			title, words, criteria_json, paths_json, seat,
			dedup_key, disposition, target_item_id, limit_scope, limit_value,
			decided_by, decided_reason, created_at, updated_at
		 FROM item_followups WHERE followup_link_id = ?`,
		linkID,
	)
	rec, err := scanOutsideWorkRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return OutsideWorkRecord{}, Rejectionf("followup-not-found", linkID, "no outside-work report %q in this store", linkID)
	}
	if err != nil {
		return OutsideWorkRecord{}, Internalf("reading outside-work report %q: %v", linkID, err)
	}
	if rec.Disposition != OutsideWorkDispositionHeldAtLimit {
		return OutsideWorkRecord{}, Rejectionf("followup-not-held", linkID, "outside-work report %q has disposition %q, not held-at-limit", linkID, rec.Disposition)
	}

	if _, err := tx.Exec(
		`UPDATE item_followups SET disposition = ?, decided_by = ?, decided_reason = ?, updated_at = ?
		 WHERE followup_link_id = ?`,
		OutsideWorkDispositionDismissed, by, reason, nowStr, linkID,
	); err != nil {
		return OutsideWorkRecord{}, Internalf("dismissing followup %s: %v", linkID, err)
	}
	rec.Disposition = OutsideWorkDispositionDismissed
	rec.DecidedBy = by
	rec.DecidedReason = reason
	rec.UpdatedAt = nowStr

	body, _ := json.Marshal(map[string]any{
		"followup_link_id": linkID,
		"source_item_id":   rec.SourceItemID,
		"source_run_id":    rec.SourceRunID,
		"by":               by,
		"reason":           reason,
	})
	if _, err := tx.Append(event.Event{
		Kind:       OutsideWorkDismissedKind,
		ObjectType: "item",
		ObjectID:   &rec.SourceItemID,
		Payload:    body,
		At:         at,
	}); err != nil {
		return OutsideWorkRecord{}, Internalf("appending %s event: %v", OutsideWorkDismissedKind, err)
	}
	return rec, nil
}

func addFollowupFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	var present bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_followups'))`).Scan(&present); err != nil {
		return Internalf("checking item_followups: %v", err)
	}
	if present {
		outRecords, err := ListOutsideWork(r, OutsideWorkFilter{SourceItemID: id})
		if err != nil {
			return err
		}
		if len(outRecords) > 0 {
			followups := make([]ShowFollowup, 0, len(outRecords))
			for _, rec := range outRecords {
				followups = append(followups, ShowFollowup{
					FollowupLinkID: rec.FollowupLinkID,
					SourceRunID:    rec.SourceRunID,
					Mode:           rec.Mode,
					BlockReason:    rec.BlockReason,
					SavedRef:       rec.SavedRef,
					Disposition:    rec.Disposition,
					TargetItemID:   rec.TargetItemID,
					LimitScope:     rec.LimitScope,
					LimitValue:     rec.LimitValue,
					Title:          rec.Title,
					Words:          rec.Words,
					Paths:          rec.Paths,
					Criteria:       rec.Criteria,
					Seat:           rec.Seat,
					DedupKey:       rec.DedupKey,
					DecidedBy:      rec.DecidedBy,
					DecidedReason:  rec.DecidedReason,
					CreatedAt:      rec.CreatedAt,
					UpdatedAt:      rec.UpdatedAt,
				})
			}
			raw, err := json.Marshal(followups)
			if err != nil {
				return err
			}
			fields["followups"] = raw
		}

		inRecords, err := ListOutsideWork(r, OutsideWorkFilter{TargetItemID: id})
		if err != nil {
			return err
		}
		if len(inRecords) > 0 {
			origins := make([]ShowFollowupOrigin, 0, len(inRecords))
			for _, rec := range inRecords {
				origins = append(origins, ShowFollowupOrigin{
					FollowupLinkID: rec.FollowupLinkID,
					SourceItemID:   rec.SourceItemID,
					SourceRunID:    rec.SourceRunID,
					Mode:           rec.Mode,
					BlockReason:    rec.BlockReason,
					SavedRef:       rec.SavedRef,
					Disposition:    rec.Disposition,
					Title:          rec.Title,
					CreatedAt:      rec.CreatedAt,
				})
			}
			raw, err := json.Marshal(origins)
			if err != nil {
				return err
			}
			fields["followup_origins"] = raw
		}
	}

	// unblocks: open items waiting on id via item_edges (blocked_by) or waiting_on = "item:<id>".
	def, err := itemDefinition(r)
	if err != nil {
		return err
	}
	unblockSet := map[string]bool{}
	var hasEdgeKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&hasEdgeKind); err != nil {
		return Internalf("checking item_edges.kind: %v", err)
	}
	edgeQuery := `SELECT e.item_id, i.state FROM item_edges e JOIN items i USING(item_id) WHERE e.blocked_by = ?`
	if hasEdgeKind {
		edgeQuery += ` AND e.kind = 'blocked_by'`
	}
	edgeRows, err := r.Query(edgeQuery, id)
	if err != nil {
		return Internalf("reading item_edges unblocks for %q: %v", id, err)
	}
	for edgeRows.Next() {
		var waiterID, state string
		if err := edgeRows.Scan(&waiterID, &state); err != nil {
			edgeRows.Close()
			return Internalf("scanning unblocks for %q: %v", id, err)
		}
		if isOpenState(def, state) {
			unblockSet[waiterID] = true
		}
	}
	if err := edgeRows.Err(); err != nil {
		edgeRows.Close()
		return Internalf("iterating unblocks for %q: %v", id, err)
	}
	edgeRows.Close()

	var hasWaitingOn bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'waiting_on')`).Scan(&hasWaitingOn); err != nil {
		return Internalf("checking items.waiting_on: %v", err)
	}
	if hasWaitingOn {
		waitTarget := "item:" + id
		waitRows, err := r.Query(`SELECT item_id, state, waiting_on FROM items WHERE state = 'blocked' AND waiting_on != ''`)
		if err != nil {
			return Internalf("reading waiting_on unblocks for %q: %v", id, err)
		}
		for waitRows.Next() {
			var waiterID, state, waitingRaw string
			if err := waitRows.Scan(&waiterID, &state, &waitingRaw); err != nil {
				waitRows.Close()
				return Internalf("scanning waiting_on unblocks for %q: %v", id, err)
			}
			if !isOpenState(def, state) {
				continue
			}
			var w WaitingOn
			if json.Unmarshal([]byte(waitingRaw), &w) == nil && w.Waiter == waitTarget {
				unblockSet[waiterID] = true
			}
		}
		if err := waitRows.Err(); err != nil {
			waitRows.Close()
			return Internalf("iterating waiting_on unblocks for %q: %v", id, err)
		}
		waitRows.Close()
	}

	if len(unblockSet) > 0 {
		unblocks := make([]string, 0, len(unblockSet))
		for waiterID := range unblockSet {
			unblocks = append(unblocks, waiterID)
		}
		slices.Sort(unblocks)
		raw, err := json.Marshal(unblocks)
		if err != nil {
			return err
		}
		fields["unblocks"] = raw
	}
	return nil
}

// OutsideWorkListEnvelope wraps ListOutsideWork for CLI output.
func OutsideWorkListEnvelope(records []OutsideWorkRecord, at time.Time) (record.Envelope, error) {
	return envelopeOf(ListKind, "outside-work", at, map[string]any{
		"followups": records,
		"count":     len(records),
	})
}

// OutsideWorkPromoteEnvelope wraps PromoteOutsideWorkResult for CLI output.
func OutsideWorkPromoteEnvelope(res PromoteOutsideWorkResult, at time.Time) (record.Envelope, error) {
	return envelopeOf(OutsideWorkPromotedKind, res.Record.FollowupLinkID, at, res)
}

// OutsideWorkDismissEnvelope wraps a dismissed OutsideWorkRecord for CLI output.
func OutsideWorkDismissEnvelope(rec OutsideWorkRecord, at time.Time) (record.Envelope, error) {
	return envelopeOf(OutsideWorkDismissedKind, rec.FollowupLinkID, at, rec)
}

func init() {
	for _, kind := range []string{
		OutsideWorkDeduplicatedKind,
		OutsideWorkHeldAtLimitKind,
		OutsideWorkPromotedKind,
		OutsideWorkDismissedKind,
		OutsideWorkMalformedKind,
		OutsideWorkBlockedSelfKind,
		OutsideWorkBlockRefusedKind,
	} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterDDL("item-followups", `CREATE TABLE IF NOT EXISTS item_followups (
		followup_link_id TEXT PRIMARY KEY,
		source_item_id   TEXT NOT NULL REFERENCES items(item_id),
		source_run_id    TEXT NOT NULL,
		origin_kind      TEXT NOT NULL DEFAULT 'worker-outside-work',
		mode             TEXT NOT NULL DEFAULT 'continue',
		block_reason     TEXT NOT NULL DEFAULT '',
		saved_ref        TEXT NOT NULL DEFAULT '',
		entry_seq        INTEGER NOT NULL DEFAULT 0,
		entry_hash       TEXT NOT NULL,
		title            TEXT NOT NULL,
		words            BLOB NOT NULL,
		criteria_json    TEXT NOT NULL DEFAULT '[]',
		paths_json       TEXT NOT NULL DEFAULT '[]',
		seat             TEXT NOT NULL DEFAULT 'build',
		dedup_key        TEXT NOT NULL DEFAULT '',
		disposition      TEXT NOT NULL,
		target_item_id   TEXT REFERENCES items(item_id),
		limit_scope      TEXT NOT NULL DEFAULT '',
		limit_value      INTEGER NOT NULL DEFAULT 0,
		decided_by       TEXT NOT NULL DEFAULT '',
		decided_reason   TEXT NOT NULL DEFAULT '',
		created_at       TEXT NOT NULL,
		updated_at       TEXT NOT NULL,
		UNIQUE(source_run_id, origin_kind, entry_hash)
	);
	CREATE INDEX IF NOT EXISTS idx_item_followups_source ON item_followups(source_item_id, created_at, entry_seq);
	CREATE INDEX IF NOT EXISTS idx_item_followups_target ON item_followups(target_item_id) WHERE target_item_id IS NOT NULL;`); err != nil {
		panic(err)
	}
}
