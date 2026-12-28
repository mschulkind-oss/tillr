package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/telemetry"
)

const (
	compactRecordKind  = "store.compact"
	defaultRetainDays  = 14
	compactBatchSize   = 10000
	compactDeleteChunk = 500

	eventsNoDeleteTriggerDDL = `CREATE TRIGGER IF NOT EXISTS events_no_delete BEFORE DELETE ON events
BEGIN SELECT RAISE(ABORT, 'events are append-only'); END`
)

// housekeepingEventKinds are non-item telemetry and loop bookkeeping events that
// grow unboundedly over time and can be archived and pruned once older than the
// retention window, provided they do not reference an active item.
var housekeepingEventKinds = []string{
	"drain.process-cpu",
	"drain.read-face-timing",
	"drain.heartbeat",
	"drain.pass",
	"drain.loop-pass",
	"drain.capacity",
	"drain.cgroup-pids",
	"drain.tmp-usage",
	"drain.lane-cpu",
	"drain.heavy-progress",
	"drain.inputs",
	"drain.fast-gate-timing",
	"drain.backend-probe",
	"drain.ci-probe-ok",
	"drain.ci-probe-error",
	"drain.live-env-ok",
	"drain.live-env-error",
	"drain.slot-idle",
	"drain.slot-idle-cleared",
	"drain.store-busy",
}

// compactReport describes the outcome of a tillr-store compact run.
type compactReport struct {
	Action               string                   `json:"action"`
	DryRun               bool                     `json:"dry_run"`
	TelemetryOnly        bool                     `json:"telemetry_only,omitempty"`
	RetainDays           int                      `json:"retain_days"`
	CutoffAt             *time.Time               `json:"cutoff_at,omitempty"`
	EventHeadSeq         int64                    `json:"event_head_seq"`
	EligibleCount        int64                    `json:"eligible_count"`
	ArchivedCount        int64                    `json:"archived_count"`
	DeletedCount         int64                    `json:"deleted_count"`
	ArchivePath          string                   `json:"archive_path,omitempty"`
	BeforeBytes          int64                    `json:"before_bytes"`
	AfterBytes           int64                    `json:"after_bytes"`
	BeforeWALBytes       int64                    `json:"before_wal_bytes"`
	AfterWALBytes        int64                    `json:"after_wal_bytes"`
	VacuumMode           string                   `json:"vacuum_mode,omitempty"`
	CheckpointBusy       bool                     `json:"checkpoint_busy,omitempty"`
	Telemetry            *telemetryCompactReport  `json:"telemetry,omitempty"`
	Cutoff               string                   `json:"cutoff,omitempty"`
	CutoffSeq            int64                    `json:"cutoff_seq,omitempty"`
	TotalEvents          int64                    `json:"total_events,omitempty"`
	EligibleEvents       int64                    `json:"eligible_events,omitempty"`
	RetainedEvents       int64                    `json:"retained_events,omitempty"`
	RetainedReasons      compactRetainedBreakdown `json:"retained_breakdown,omitempty"`
	EligiblePayloadBytes int64                    `json:"eligible_payload_bytes,omitempty"`
	RetainedPayloadBytes int64                    `json:"retained_payload_bytes,omitempty"`
	DBBytes              int64                    `json:"db_bytes,omitempty"`
	WALBytes             int64                    `json:"wal_bytes,omitempty"`
	PageSize             int64                    `json:"page_size,omitempty"`
	PageCount            int64                    `json:"page_count,omitempty"`
	FreelistCount        int64                    `json:"freelist_count,omitempty"`
	FreelistBytes        int64                    `json:"freelist_bytes,omitempty"`
}

type compactRetainedBreakdown struct {
	NewerThanCutoff int64 `json:"newer_than_cutoff"`
	HeadAnchor      int64 `json:"head_anchor"`
	ActiveItem      int64 `json:"active_item"`
	NotEligible     int64 `json:"not_eligible"`
}

type telemetryCompactReport struct {
	Path      string `json:"path"`
	Present   bool   `json:"present"`
	RolledUp  int64  `json:"rolled_up"`
	PrunedRaw int64  `json:"pruned_raw"`
	Pruned5m  int64  `json:"pruned_5m"`
	Pruned1h  int64  `json:"pruned_1h"`
}

// archivedEvent is one line in a compacted JSONL archive file, preserving every
// column from the events table verbatim.
type archivedEvent struct {
	Seq        int64           `json:"seq"`
	TS         int64           `json:"ts"`
	At         time.Time       `json:"at"`
	Kind       string          `json:"kind"`
	Actor      *string         `json:"actor,omitempty"`
	Seat       *string         `json:"seat,omitempty"`
	SessionID  *string         `json:"session_id,omitempty"`
	ObjectType *string         `json:"object_type,omitempty"`
	ObjectID   *string         `json:"object_id,omitempty"`
	Revision   *int64          `json:"revision,omitempty"`
	Payload    json.RawMessage `json:"payload"`
}

type compactOptions struct {
	StorePath  string
	RetainDays int
	ArchiveDir string
	DryRun     bool
	Vacuum     bool
	Now        time.Time
}

// compactFace archives old terminal-item and housekeeping events to gzipped JSONL,
// deletes them in bounded transactions without removing active-item events or the
// MAX(seq) anchor row, checkpoints the WAL, and reclaims free pages.
func compactFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("compact")
	path := fs.String("store", "", "the store to compact")
	retainDays := fs.Int("retain-days", defaultRetainDays, "retain events newer than this many days")
	archiveDir := fs.String("archive-dir", "", "directory for archived JSONL files (default <store-dir>/archive)")
	dryRun := fs.Bool("dry-run", false, "report eligible events without modifying the store or writing archives")
	vacuum := fs.Bool("vacuum", false, "run full VACUUM (and enable incremental auto_vacuum) instead of PRAGMA incremental_vacuum")
	withTelemetry := fs.Bool("telemetry", false, "also roll up and prune sibling telemetry.db")
	telemetryOnly := fs.Bool("telemetry-only", false, "only roll up and prune sibling telemetry.db without compacting state.db")
	telemetryRawHours := fs.Int("telemetry-raw-hours", int(settings.DefaultStorageRawRetentionHours), "retain raw telemetry samples newer than this many hours")
	telemetry5mDays := fs.Int("telemetry-5m-days", int(settings.DefaultStorageRollup5mDays), "retain 5m telemetry rollups newer than this many days")
	telemetry1hDays := fs.Int("telemetry-1h-days", int(settings.DefaultStorageRollup1hDays), "retain 1h telemetry rollups newer than this many days")
	asJSON := fs.Bool("json", false, "emit one store.compact record instead of a text summary")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("compact needs --store <path>")
	}
	if *withTelemetry && *telemetryOnly {
		return record.Envelope{}, usagef("compact: --telemetry and --telemetry-only cannot be combined")
	}
	if !*telemetryOnly && *retainDays < 0 {
		return record.Envelope{}, usagef("compact: --retain-days must be >= 0, got %d", *retainDays)
	}
	if *withTelemetry || *telemetryOnly {
		if *telemetryRawHours <= 0 {
			return record.Envelope{}, usagef("compact: --telemetry-raw-hours must be > 0, got %d", *telemetryRawHours)
		}
		if *telemetry5mDays <= 0 {
			return record.Envelope{}, usagef("compact: --telemetry-5m-days must be > 0, got %d", *telemetry5mDays)
		}
		if *telemetry1hDays <= 0 {
			return record.Envelope{}, usagef("compact: --telemetry-1h-days must be > 0, got %d", *telemetry1hDays)
		}
	}

	ctx := context.Background()
	now := time.Now().UTC()
	var rep compactReport
	if !*telemetryOnly {
		if _, err := os.Stat(*path); err != nil {
			return record.Envelope{}, openFailure(err)
		}
		if env, code := schemaGate(ctx, *path, "compact"); code != record.ExitOK {
			return env, code
		}

		resolvedArchiveDir := *archiveDir
		if resolvedArchiveDir == "" {
			resolvedArchiveDir = filepath.Join(filepath.Dir(*path), "archive")
		}

		var err error
		rep, err = compactStore(ctx, compactOptions{
			StorePath:  *path,
			RetainDays: *retainDays,
			ArchiveDir: resolvedArchiveDir,
			DryRun:     *dryRun,
			Vacuum:     *vacuum,
			Now:        now,
		})
		if err != nil {
			return record.Envelope{}, storeFailure(err)
		}
	} else {
		rep = compactReport{
			Action:        "compact",
			DryRun:        *dryRun,
			TelemetryOnly: true,
		}
	}

	if *withTelemetry || *telemetryOnly {
		telemetryPath := filepath.Join(filepath.Dir(*path), "telemetry.db")
		tRep, err := compactTelemetryDB(ctx, telemetryPath, telemetryCompactOptions{
			RawHours:     *telemetryRawHours,
			Rollup5mDays: *telemetry5mDays,
			Rollup1hDays: *telemetry1hDays,
			DryRun:       *dryRun,
			Now:          now,
		})
		if err != nil {
			return record.Envelope{}, storeFailure(err)
		}
		rep.Telemetry = &tRep
	}

	if !*asJSON {
		printCompactReport(rep)
		return record.Envelope{}, record.ExitOK
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return record.Envelope{}, internalf("encoding compact report: %v", err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          compactRecordKind,
		ID:            newID(),
		Producer:      record.Producer{System: record.System, Utility: utility, Version: version},
		CreatedAt:     time.Now().UTC(),
		Payload:       raw,
	}, record.ExitOK
}

func compactStore(ctx context.Context, opt compactOptions) (compactReport, error) {
	now := opt.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-time.Duration(opt.RetainDays) * 24 * time.Hour)
	cutoffMs := cutoff.UnixMilli()

	beforeBytes, beforeWALBytes := storeFileSizes(opt.StorePath)
	rep := compactReport{
		Action:         "compact",
		DryRun:         opt.DryRun,
		RetainDays:     opt.RetainDays,
		CutoffAt:       &cutoff,
		BeforeBytes:    beforeBytes,
		AfterBytes:     beforeBytes,
		BeforeWALBytes: beforeWALBytes,
		AfterWALBytes:  beforeWALBytes,
	}

	db, err := openCompactDB(opt.StorePath, opt.DryRun)
	if err != nil {
		return rep, err
	}
	defer db.Close()

	if opt.DryRun {
		if err := populateCompactInventory(ctx, db, opt.StorePath, cutoffMs, &rep); err != nil {
			return rep, err
		}
		return rep, nil
	}

	var maxSeq int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&maxSeq); err != nil {
		return rep, fmt.Errorf("compact: reading event head seq: %w", err)
	}
	rep.EventHeadSeq = maxSeq

	if maxSeq == 0 {
		return rep, nil
	}

	whereClause, baseArgs := compactEligibilitySQL(maxSeq, cutoffMs)
	var eligibleCount, throughSeq int64
	countQuery := `SELECT COUNT(*), COALESCE(MAX(e.seq), 0) FROM events e WHERE ` + whereClause
	if err := db.QueryRowContext(ctx, countQuery, baseArgs...).Scan(&eligibleCount, &throughSeq); err != nil {
		return rep, fmt.Errorf("compact: counting eligible events: %w", err)
	}
	rep.EligibleCount = eligibleCount

	if eligibleCount > 0 && throughSeq > 0 {
		archivePath, archivedSeqs, err := archiveEligibleEvents(ctx, db, opt.ArchiveDir, maxSeq, throughSeq, cutoffMs, now)
		if err != nil {
			return rep, err
		}
		rep.ArchivedCount = int64(len(archivedSeqs))
		rep.ArchivePath = archivePath

		if len(archivedSeqs) > 0 {
			deleted, err := deleteEventSeqsInBatches(ctx, db, archivedSeqs, compactBatchSize)
			if err != nil {
				return rep, err
			}
			rep.DeletedCount = deleted
		}
	}

	// Checkpoint the WAL and reclaim pages.
	busy, err := runWALCheckpointTruncate(ctx, db)
	if err != nil {
		return rep, err
	}
	rep.CheckpointBusy = busy

	if opt.Vacuum {
		rep.VacuumMode = "vacuum"
		if _, err := db.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
			return rep, fmt.Errorf("compact: setting auto_vacuum=INCREMENTAL: %w", err)
		}
		if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
			return rep, fmt.Errorf("compact: running VACUUM: %w", err)
		}
		busyAfter, err := runWALCheckpointTruncate(ctx, db)
		if err != nil {
			return rep, err
		}
		rep.CheckpointBusy = busyAfter
	} else {
		rep.VacuumMode = "incremental_vacuum"
		if _, err := db.ExecContext(ctx, `PRAGMA incremental_vacuum`); err != nil {
			return rep, fmt.Errorf("compact: running PRAGMA incremental_vacuum: %w", err)
		}
	}

	if err := db.Close(); err != nil {
		return rep, fmt.Errorf("compact: closing store: %w", err)
	}

	afterBytes, afterWALBytes := storeFileSizes(opt.StorePath)
	rep.AfterBytes = afterBytes
	rep.AfterWALBytes = afterWALBytes
	return rep, nil
}

func populateCompactInventory(ctx context.Context, db *sql.DB, storePath string, cutoffMs int64, rep *compactReport) error {
	rep.Cutoff = rep.CutoffAt.UTC().Format(time.RFC3339Nano)
	rep.DBBytes, rep.WALBytes = storeFileSizes(storePath)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("compact: starting read-only inventory tx: %w", err)
	}
	defer tx.Rollback()

	for _, pragma := range []struct {
		name   string
		target *int64
	}{
		{"page_size", &rep.PageSize}, {"page_count", &rep.PageCount}, {"freelist_count", &rep.FreelistCount},
	} {
		if err := tx.QueryRowContext(ctx, `PRAGMA `+pragma.name).Scan(pragma.target); err != nil {
			return fmt.Errorf("compact: reading %s: %w", pragma.name, err)
		}
	}
	rep.FreelistBytes = rep.FreelistCount * rep.PageSize

	var maxSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&maxSeq); err != nil {
		return fmt.Errorf("compact: reading event head seq: %w", err)
	}
	rep.EventHeadSeq = maxSeq
	if maxSeq == 0 {
		return nil
	}

	whereClause, args := compactEligibilitySQL(maxSeq, cutoffMs)
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&rep.TotalEvents); err != nil {
		return fmt.Errorf("compact: counting events: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM events WHERE ts <= ?`, cutoffMs).Scan(&rep.CutoffSeq); err != nil {
		return fmt.Errorf("compact: reading cutoff seq: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(LENGTH(payload)),0) FROM events e WHERE `+whereClause, args...).Scan(&rep.EligibleCount, &rep.EligiblePayloadBytes); err != nil {
		return fmt.Errorf("compact: measuring eligible events: %w", err)
	}
	retainedQuery := `SELECT
		COALESCE(SUM(CASE WHEN e.ts >= ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN e.seq = ? AND e.ts < ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN e.ts < ? AND e.seq < ? AND EXISTS (SELECT 1 FROM items i WHERE i.item_id=e.object_id AND i.state NOT IN ('landed','closed','superseded','resolved-elsewhere')) THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN e.ts < ? AND e.seq < ? AND NOT EXISTS (SELECT 1 FROM items i WHERE i.item_id=e.object_id AND i.state NOT IN ('landed','closed','superseded','resolved-elsewhere')) AND NOT (` + whereClause + `) THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN NOT (` + whereClause + `) THEN LENGTH(e.payload) ELSE 0 END),0)
		FROM events e`
	retainedArgs := []any{cutoffMs, maxSeq, cutoffMs, cutoffMs, maxSeq, cutoffMs, maxSeq}
	retainedArgs = append(retainedArgs, args...)
	retainedArgs = append(retainedArgs, args...)
	if err := tx.QueryRowContext(ctx, retainedQuery, retainedArgs...).Scan(&rep.RetainedReasons.NewerThanCutoff, &rep.RetainedReasons.HeadAnchor, &rep.RetainedReasons.ActiveItem, &rep.RetainedReasons.NotEligible, &rep.RetainedPayloadBytes); err != nil {
		return fmt.Errorf("compact: measuring retained events: %w", err)
	}
	rep.EligibleEvents = rep.EligibleCount
	rep.RetainedEvents = rep.TotalEvents - rep.EligibleCount
	return nil
}

func openCompactDB(path string, readOnly bool) (*sql.DB, error) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	uri := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path)}
	if readOnly {
		uri.RawQuery = "mode=ro&readonly_shm=1&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)"
	} else {
		uri.RawQuery = "_pragma=busy_timeout(30000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_txlock=immediate"
	}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("compact: opening %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("compact: pinging %s: %w", path, err)
	}
	return db, nil
}

// compactEligibilitySQL returns the SQL WHERE clause (against alias `e`) and bind
// arguments for events eligible for archival and deletion:
//   - strictly before the MAX(seq) anchor row (never deleting event_head_seq)
//   - strictly older than cutoffMs
//   - either belonging to a terminal item (landed/closed/superseded)
//     or a housekeeping/telemetry event kind not referencing an active item.
func compactEligibilitySQL(maxSeq, cutoffMs int64) (string, []any) {
	kindPlaceholders := make([]string, len(housekeepingEventKinds))
	args := make([]any, 0, 2+len(housekeepingEventKinds))
	args = append(args, maxSeq, cutoffMs)
	for i, k := range housekeepingEventKinds {
		kindPlaceholders[i] = "?"
		args = append(args, k)
	}
	clause := fmt.Sprintf(`e.seq < ? AND e.ts < ? AND (
		EXISTS (
			SELECT 1 FROM items i
			WHERE i.item_id = e.object_id
			  AND i.state IN ('landed', 'closed', 'superseded', 'resolved-elsewhere')
		)
		OR (
			e.kind IN (%s)
			AND NOT EXISTS (
				SELECT 1 FROM items i
				WHERE i.item_id = e.object_id
				  AND i.state NOT IN ('landed', 'closed', 'superseded', 'resolved-elsewhere')
			)
		)
	)`, strings.Join(kindPlaceholders, ", "))
	return clause, args
}

// archiveEligibleEvents streams eligible rows into a gzipped JSONL file using an
// atomic .writing -> rename pattern, reading in bounded batches so no long-lived
// read transaction pins the WAL.
func archiveEligibleEvents(
	ctx context.Context,
	db *sql.DB,
	archiveDir string,
	maxSeq, throughSeq, cutoffMs int64,
	now time.Time,
) (string, []int64, error) {
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return "", nil, fmt.Errorf("compact: creating archive directory %s: %w", archiveDir, err)
	}
	fileName := fmt.Sprintf("events-through-%d-%s.jsonl.gz", throughSeq, now.UTC().Format("2006-01-02"))
	finalPath := filepath.Join(archiveDir, fileName)
	writingPath := finalPath + ".writing"

	f, err := os.OpenFile(writingPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", nil, fmt.Errorf("compact: creating archive file %s: %w", writingPath, err)
	}
	keepWriting := false
	defer func() {
		if !keepWriting {
			_ = f.Close()
			_ = os.Remove(writingPath)
		}
	}()

	bw := bufio.NewWriterSize(f, 256*1024)
	gw := gzip.NewWriter(bw)

	whereClause, baseArgs := compactEligibilitySQL(maxSeq, cutoffMs)
	batchQuery := `SELECT e.seq, e.ts, e.kind, e.actor, e.seat, e.session_id, e.object_type, e.object_id, e.revision, e.payload
		FROM events e
		WHERE e.seq > ? AND e.seq <= ? AND ` + whereClause + `
		ORDER BY e.seq ASC
		LIMIT ?`

	var archivedSeqs []int64
	cursor := int64(0)
	for {
		args := make([]any, 0, 2+len(baseArgs)+1)
		args = append(args, cursor, throughSeq)
		args = append(args, baseArgs...)
		args = append(args, compactBatchSize)

		rows, err := db.QueryContext(ctx, batchQuery, args...)
		if err != nil {
			return "", nil, fmt.Errorf("compact: reading eligible events after seq %d: %w", cursor, err)
		}

		batchCount := 0
		for rows.Next() {
			var (
				seq        int64
				ts         int64
				kind       string
				actor      sql.NullString
				seat       sql.NullString
				sessionID  sql.NullString
				objectType sql.NullString
				objectID   sql.NullString
				revision   sql.NullInt64
				payload    string
			)
			if err := rows.Scan(&seq, &ts, &kind, &actor, &seat, &sessionID, &objectType, &objectID, &revision, &payload); err != nil {
				rows.Close()
				return "", nil, fmt.Errorf("compact: scanning event row: %w", err)
			}
			ev := archivedEvent{
				Seq:        seq,
				TS:         ts,
				At:         time.UnixMilli(ts).UTC(),
				Kind:       kind,
				Actor:      nullStrPtr(actor),
				Seat:       nullStrPtr(seat),
				SessionID:  nullStrPtr(sessionID),
				ObjectType: nullStrPtr(objectType),
				ObjectID:   nullStrPtr(objectID),
				Revision:   nullIntPtr(revision),
				Payload:    rawPayload(payload),
			}
			line, err := json.Marshal(ev)
			if err != nil {
				rows.Close()
				return "", nil, fmt.Errorf("compact: encoding event %d: %w", seq, err)
			}
			if _, err := gw.Write(line); err != nil {
				rows.Close()
				return "", nil, fmt.Errorf("compact: writing archive: %w", err)
			}
			if _, err := gw.Write([]byte("\n")); err != nil {
				rows.Close()
				return "", nil, fmt.Errorf("compact: writing archive newline: %w", err)
			}
			archivedSeqs = append(archivedSeqs, seq)
			cursor = seq
			batchCount++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", nil, fmt.Errorf("compact: iterating eligible events: %w", err)
		}
		rows.Close()

		if batchCount < compactBatchSize {
			break
		}
	}

	if len(archivedSeqs) == 0 {
		return "", nil, nil
	}

	if err := gw.Close(); err != nil {
		return "", nil, fmt.Errorf("compact: closing gzip stream: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return "", nil, fmt.Errorf("compact: flushing archive buffer: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", nil, fmt.Errorf("compact: syncing archive file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", nil, fmt.Errorf("compact: closing archive file: %w", err)
	}
	if err := os.Chmod(writingPath, 0o644); err != nil {
		return "", nil, fmt.Errorf("compact: setting archive permissions: %w", err)
	}
	if err := os.Rename(writingPath, finalPath); err != nil {
		return "", nil, fmt.Errorf("compact: moving archive into place: %w", err)
	}
	keepWriting = true
	return finalPath, archivedSeqs, nil
}

// deleteEventSeqsInBatches deletes the given event seqs in bounded transactions
// (at most batchSize rows per transaction) so SQLite write locks stay brief on
// live stores. Inside each transaction, the append-only delete trigger is dropped
// and recreated atomically so rollback or completion always leaves it intact.
func deleteEventSeqsInBatches(ctx context.Context, db *sql.DB, seqs []int64, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = compactBatchSize
	}
	var totalDeleted int64
	for start := 0; start < len(seqs); start += batchSize {
		end := start + batchSize
		if end > len(seqs) {
			end = len(seqs)
		}
		batch := seqs[start:end]

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return totalDeleted, fmt.Errorf("compact: beginning delete batch: %w", err)
		}
		deleted, err := deleteBatchTx(ctx, tx, batch)
		if err != nil {
			_ = tx.Rollback()
			return totalDeleted, err
		}
		if err := tx.Commit(); err != nil {
			return totalDeleted, fmt.Errorf("compact: committing delete batch: %w", err)
		}
		totalDeleted += deleted
	}
	return totalDeleted, nil
}

func deleteBatchTx(ctx context.Context, tx *sql.Tx, batch []int64) (int64, error) {
	if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS events_no_delete`); err != nil {
		return 0, fmt.Errorf("compact: suspending events_no_delete trigger: %w", err)
	}
	var deleted int64
	for i := 0; i < len(batch); i += compactDeleteChunk {
		j := i + compactDeleteChunk
		if j > len(batch) {
			j = len(batch)
		}
		chunk := batch[i:j]
		placeholders := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, len(chunk))
		for k, seq := range chunk {
			args[k] = seq
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM events WHERE seq IN (`+placeholders+`)`, args...)
		if err != nil {
			return deleted, fmt.Errorf("compact: deleting events batch: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, fmt.Errorf("compact: reading rows affected: %w", err)
		}
		deleted += n
	}
	if _, err := tx.ExecContext(ctx, eventsNoDeleteTriggerDDL); err != nil {
		return deleted, fmt.Errorf("compact: restoring events_no_delete trigger: %w", err)
	}
	return deleted, nil
}

func runWALCheckpointTruncate(ctx context.Context, db *sql.DB) (bool, error) {
	var busy, logFrames, checkpointed int
	if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return false, fmt.Errorf("compact: running PRAGMA wal_checkpoint(TRUNCATE): %w", err)
	}
	return busy != 0, nil
}

func storeFileSizes(path string) (dbBytes, walBytes int64) {
	if info, err := os.Stat(path); err == nil {
		dbBytes = info.Size()
	}
	if info, err := os.Stat(path + "-wal"); err == nil {
		walBytes = info.Size()
	}
	return dbBytes, walBytes
}

func nullStrPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func nullIntPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func rawPayload(payload string) json.RawMessage {
	if payload == "" {
		return json.RawMessage(`{}`)
	}
	b := []byte(payload)
	if json.Valid(b) {
		return json.RawMessage(b)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(encoded)
}

type telemetryCompactOptions struct {
	RawHours     int
	Rollup5mDays int
	Rollup1hDays int
	DryRun       bool
	Now          time.Time
}

func compactTelemetryDB(ctx context.Context, telemetryPath string, opt telemetryCompactOptions) (telemetryCompactReport, error) {
	rep := telemetryCompactReport{
		Path: telemetryPath,
	}
	if _, err := os.Stat(telemetryPath); err != nil {
		if os.IsNotExist(err) {
			return rep, nil
		}
		return rep, fmt.Errorf("compact: stat telemetry %s: %w", telemetryPath, err)
	}
	rep.Present = true
	if opt.DryRun {
		return rep, nil
	}

	db, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		return rep, fmt.Errorf("compact: opening telemetry %s: %w", telemetryPath, err)
	}
	defer db.Close()

	now := opt.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	retention := telemetry.RetentionWindows{
		Raw:      time.Duration(opt.RawHours) * time.Hour,
		Rollup5m: time.Duration(opt.Rollup5mDays) * 24 * time.Hour,
		Rollup1h: time.Duration(opt.Rollup1hDays) * 24 * time.Hour,
	}
	res, err := telemetry.Compact(ctx, db, now, retention)
	if err != nil {
		return rep, fmt.Errorf("compact: compacting telemetry %s: %w", telemetryPath, err)
	}
	if _, err := runWALCheckpointTruncate(ctx, db); err != nil {
		return rep, err
	}
	if err := db.Close(); err != nil {
		return rep, fmt.Errorf("compact: closing telemetry %s: %w", telemetryPath, err)
	}

	rep.RolledUp = res.RolledUp
	rep.PrunedRaw = res.PrunedRaw
	rep.Pruned5m = res.Pruned5m
	rep.Pruned1h = res.Pruned1h
	return rep, nil
}

func printCompactReport(rep compactReport) {
	mode := "applied"
	if rep.DryRun {
		mode = "dry-run"
	}
	if rep.TelemetryOnly {
		fmt.Printf("compact (%s): telemetry-only\n", mode)
	} else {
		cutoffStr := ""
		if rep.CutoffAt != nil {
			cutoffStr = rep.CutoffAt.Format(time.RFC3339)
		}
		fmt.Printf("compact (%s): retain_days=%d cutoff=%s event_head_seq=%d\n",
			mode, rep.RetainDays, cutoffStr, rep.EventHeadSeq)
		fmt.Printf("  eligible=%d archived=%d deleted=%d\n",
			rep.EligibleCount, rep.ArchivedCount, rep.DeletedCount)
		if rep.ArchivePath != "" {
			fmt.Printf("  archive=%s\n", rep.ArchivePath)
		}
		fmt.Printf("  db_bytes: before=%d after=%d (wal: before=%d after=%d)\n",
			rep.BeforeBytes, rep.AfterBytes, rep.BeforeWALBytes, rep.AfterWALBytes)
		if rep.DryRun {
			fmt.Printf("  inventory: total_events=%d eligible_events=%d retained_events=%d cutoff=%s cutoff_seq=%d\n", rep.TotalEvents, rep.EligibleEvents, rep.RetainedEvents, rep.Cutoff, rep.CutoffSeq)
			fmt.Printf("  payload_bytes: eligible=%d retained=%d (logical; not recoverable disk bytes)\n", rep.EligiblePayloadBytes, rep.RetainedPayloadBytes)
			fmt.Printf("  storage: db_bytes=%d wal_bytes=%d page_size=%d page_count=%d freelist_count=%d freelist_bytes=%d\n", rep.DBBytes, rep.WALBytes, rep.PageSize, rep.PageCount, rep.FreelistCount, rep.FreelistBytes)
			fmt.Printf("  retained_breakdown: newer_than_cutoff=%d head_anchor=%d active_item=%d not_eligible=%d\n", rep.RetainedReasons.NewerThanCutoff, rep.RetainedReasons.HeadAnchor, rep.RetainedReasons.ActiveItem, rep.RetainedReasons.NotEligible)
		}
		if rep.VacuumMode != "" {
			fmt.Printf("  maintenance: vacuum=%s checkpoint_busy=%t\n", rep.VacuumMode, rep.CheckpointBusy)
		}
	}
	if rep.Telemetry != nil {
		t := rep.Telemetry
		fmt.Printf("  telemetry: path=%s present=%t rolled_up=%d pruned_raw=%d pruned_5m=%d pruned_1h=%d\n",
			t.Path, t.Present, t.RolledUp, t.PrunedRaw, t.Pruned5m, t.Pruned1h)
	}
}
