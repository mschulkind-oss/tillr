package diagnosis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// LegacyHold is an item found held by a stored timestamp (a cooldown, an
// expiring bench or a retry budget) with the stored log of its last failed run.
type LegacyHold struct {
	ItemID     string
	Stage      string
	LogLines   []string
	InputsHash string
}

// Migration is the one-time conversion of a legacy hold into a ticket reference.
type Migration struct {
	ItemID      string
	Fingerprint string
	// Ticket is the ticket row to open when none exists; its clearing condition
	// is unstated, so only the ticket closing releases the item.
	Ticket Ticket
	// Observation is the failure observation recording the fingerprinted run.
	Observation Observation
}

// MigrateLegacyHold fingerprints the last failed run from its stored log and
// returns the ticket reference replacing the timestamp. It never carries the
// timestamp forward.
func MigrateLegacyHold(h LegacyHold, nowUnix int64) Migration {
	var errLines []string
	for _, l := range h.LogLines {
		if strings.TrimSpace(l) != "" {
			errLines = append(errLines, l)
		}
	}
	fp := Fingerprint(h.Stage, errLines)
	return Migration{
		ItemID:      h.ItemID,
		Fingerprint: fp,
		Ticket:      Ticket{Fingerprint: fp, Status: TicketStatusOpen, OpenedAt: nowUnix},
		Observation: Observation{ItemID: h.ItemID, Fingerprint: fp, InputsHash: h.InputsHash, RecordedAt: nowUnix},
	}
}

var legacyHoldCauses = map[string]bool{
	"cooldown":       true,
	"expiring-bench": true,
	"bench":          true,
	"retry-budget":   true,
	"timestamp-hold": true,
	"held-until":     true,
	"not-before":     true,
}

var legacyTimestampPrefixes = []string{
	"until:",
	"hold_until:",
	"held_until:",
	"not_before:",
	"cooldown:",
	"bench_until:",
	"benched_until:",
	"retry_until:",
	"expires_at:",
}

func isLegacyTimestamp(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, p := range legacyTimestampPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	if _, err := time.Parse(time.RFC3339, s); err == nil {
		return true
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return true
	}
	if len(s) >= 10 {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			return true
		}
	}
	return false
}

func isLegacyTimestampHold(cause, predicate string) bool {
	if legacyHoldCauses[strings.ToLower(strings.TrimSpace(cause))] {
		return true
	}
	return isLegacyTimestamp(predicate)
}

type legacyArtifactRef struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

func lastFailedRunLog(tx *store.Tx, itemID, root string) (runID, stage string, lines []string) {
	var refsRaw string
	err := tx.QueryRow(`SELECT run_id, COALESCE(node, ''), COALESCE(artifact_refs, '') FROM runs WHERE item_id = ? ORDER BY (CASE WHEN (exit_code IS NOT NULL AND exit_code != 0) OR state IN ('failed','aborted','errored','killed') OR end_cause IN ('killed','timed-out','error','failed') THEN 0 ELSE 1 END), finished_at DESC, started_at DESC, rowid DESC LIMIT 1`, itemID).Scan(&runID, &stage, &refsRaw)
	if err != nil {
		return "", "", nil
	}
	var refs []legacyArtifactRef
	if refsRaw != "" {
		_ = json.Unmarshal([]byte(refsRaw), &refs)
	}
	var logPath string
	for _, r := range refs {
		if r.Kind == "log" && r.Ref != "" {
			logPath = r.Ref
			break
		}
	}
	if logPath == "" && len(refs) > 0 {
		logPath = refs[0].Ref
	}
	if logPath != "" && !filepath.IsAbs(logPath) && root != "" {
		logPath = filepath.Join(root, logPath)
	}
	if logPath != "" {
		if raw, err := os.ReadFile(logPath); err == nil {
			for _, l := range strings.Split(string(raw), "\n") {
				if t := strings.TrimSpace(l); t != "" {
					lines = append(lines, t)
				}
			}
			if len(lines) > 20 {
				lines = lines[len(lines)-20:]
			}
		}
	}
	return runID, stage, lines
}

// MigrateLegacyHoldsTx finds any active stored-timestamp holds (cooldown,
// expiring-bench, retry-budget, or timestamp predicate/waiting_on), fingerprints
// each item's last failed run from its stored log, records the failure observation
// and open diagnosis ticket, and clears/converts the legacy hold once.
func MigrateLegacyHoldsTx(tx *store.Tx, root string, now time.Time) (int, error) {
	type holdRow struct {
		holdID          string
		itemID          string
		cause           string
		authorizedMover string
		predicate       string
	}
	var activeHolds []holdRow
	rows, err := tx.Query(`SELECT hold_id, item_id, cause, COALESCE(authorized_mover, ''), COALESCE(release_predicate, '') FROM holds WHERE state = 'active'`)
	if err == nil {
		for rows.Next() {
			var h holdRow
			if err := rows.Scan(&h.holdID, &h.itemID, &h.cause, &h.authorizedMover, &h.predicate); err != nil {
				rows.Close()
				return 0, err
			}
			if isLegacyTimestampHold(h.cause, h.predicate) {
				activeHolds = append(activeHolds, h)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
	}

	type itemWaitRow struct {
		itemID    string
		waitingOn string
	}
	var itemWaits []itemWaitRow
	iRows, err := tx.Query(`SELECT item_id, COALESCE(waiting_on, '') FROM items WHERE state = 'held' AND COALESCE(waiting_on, '') != ''`)
	if err == nil {
		for iRows.Next() {
			var w itemWaitRow
			if err := iRows.Scan(&w.itemID, &w.waitingOn); err != nil {
				iRows.Close()
				return 0, err
			}
			if isLegacyTimestamp(w.waitingOn) {
				itemWaits = append(itemWaits, w)
			}
		}
		if err := iRows.Err(); err != nil {
			iRows.Close()
			return 0, err
		}
		iRows.Close()
	}

	type readyHoldRow struct {
		itemID string
	}
	var readyHolds []readyHoldRow
	rRows, err := tx.Query(`SELECT item_id, COALESCE(reason, ''), COALESCE(deferred_by, '') FROM ready_step_holds`)
	if err == nil {
		for rRows.Next() {
			var itemID, reason, deferredBy string
			if err := rRows.Scan(&itemID, &reason, &deferredBy); err != nil {
				rRows.Close()
				return 0, err
			}
			if isLegacyTimestampHold(reason, deferredBy) {
				readyHolds = append(readyHolds, readyHoldRow{itemID: itemID})
			}
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return 0, err
		}
		rRows.Close()
	}

	migrated := 0
	recordFor := func(itemID, fallbackID string) (Migration, error) {
		runID, stage, lines := lastFailedRunLog(tx, itemID, root)
		if runID == "" {
			runID = "legacy-hold-" + fallbackID
		}
		if stage == "" {
			stage = "build"
		}
		m := MigrateLegacyHold(LegacyHold{
			ItemID:   itemID,
			Stage:    stage,
			LogLines: lines,
		}, now.Unix())
		linesJSON, _ := json.Marshal(lines)
		if _, err := tx.Exec(
			`INSERT INTO failure_observations(run_id, item_id, drain_session_id, failing_stage, quoted_error_lines, exit_code, duration_ms, candidate_produced, inputs_hash, fingerprint, tier, recorded_at) VALUES (?, ?, '', ?, ?, 1, 0, 0, '', ?, 'legacy-migration', ?)`,
			runID, itemID, stage, string(linesJSON), m.Fingerprint, now.Unix(),
		); err != nil {
			return Migration{}, err
		}
		if _, err := tx.Exec(
			`INSERT INTO diagnosis_tickets(fingerprint, status, clearing_condition, opened_at, updated_at) VALUES (?, ?, '', ?, ?) ON CONFLICT(fingerprint) DO NOTHING`,
			m.Fingerprint, TicketStatusOpen, now.Unix(), now.Unix(),
		); err != nil {
			return Migration{}, err
		}
		return m, nil
	}

	for _, h := range activeHolds {
		if _, err := recordFor(h.itemID, h.holdID); err != nil {
			return migrated, err
		}
		mover := h.authorizedMover
		if mover == "" {
			mover = "drain"
		}
		if err := item.ClearActiveHoldsByCause(tx, h.itemID, h.cause, mover, "", now); err != nil {
			return migrated, err
		}
		migrated++
	}
	for _, w := range itemWaits {
		// An item is migrated once: its legacy-migration observation is the ticket
		// reference that supersedes the stored timestamp, and a later pass finds it.
		var done int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM failure_observations WHERE item_id = ? AND tier = 'legacy-migration'`, w.itemID).Scan(&done); err != nil {
			return migrated, err
		}
		if done > 0 {
			continue
		}
		if _, err := recordFor(w.itemID, w.itemID); err != nil {
			return migrated, err
		}
		migrated++
	}
	for _, r := range readyHolds {
		if _, err := recordFor(r.itemID, r.itemID); err != nil {
			return migrated, err
		}
		if _, err := tx.Exec(`DELETE FROM ready_step_holds WHERE item_id = ?`, r.itemID); err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}
