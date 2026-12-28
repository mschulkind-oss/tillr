package main_test

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/telemetry"
)

type compactEnvelope struct {
	Kind    string         `json:"kind"`
	Payload compactPayload `json:"payload"`
}

type compactPayload struct {
	Action            string                   `json:"action"`
	DryRun            bool                     `json:"dry_run"`
	TelemetryOnly     bool                     `json:"telemetry_only"`
	RetainDays        int                      `json:"retain_days"`
	CutoffAt          *time.Time               `json:"cutoff_at"`
	EventHeadSeq      int64                    `json:"event_head_seq"`
	EligibleCount     int64                    `json:"eligible_count"`
	ArchivedCount     int64                    `json:"archived_count"`
	DeletedCount      int64                    `json:"deleted_count"`
	ArchivePath       string                   `json:"archive_path"`
	BeforeBytes       int64                    `json:"before_bytes"`
	AfterBytes        int64                    `json:"after_bytes"`
	BeforeWALBytes    int64                    `json:"before_wal_bytes"`
	AfterWALBytes     int64                    `json:"after_wal_bytes"`
	VacuumMode        string                   `json:"vacuum_mode"`
	CheckpointBusy    bool                     `json:"checkpoint_busy"`
	Telemetry         *telemetryCompactPayload `json:"telemetry"`
	Cutoff            string                   `json:"cutoff"`
	CutoffSeq         int64                    `json:"cutoff_seq"`
	TotalEvents       int64                    `json:"total_events"`
	EligibleEvents    int64                    `json:"eligible_events"`
	RetainedEvents    int64                    `json:"retained_events"`
	RetainedBreakdown struct {
		Newer  int64 `json:"newer_than_cutoff"`
		Head   int64 `json:"head_anchor"`
		Active int64 `json:"active_item"`
		Other  int64 `json:"not_eligible"`
	} `json:"retained_breakdown"`
	EligiblePayloadBytes int64 `json:"eligible_payload_bytes"`
	RetainedPayloadBytes int64 `json:"retained_payload_bytes"`
	DBBytes              int64 `json:"db_bytes"`
	WALBytes             int64 `json:"wal_bytes"`
	PageSize             int64 `json:"page_size"`
	PageCount            int64 `json:"page_count"`
	FreelistCount        int64 `json:"freelist_count"`
	FreelistBytes        int64 `json:"freelist_bytes"`
}

type telemetryCompactPayload struct {
	Path      string `json:"path"`
	Present   bool   `json:"present"`
	RolledUp  int64  `json:"rolled_up"`
	PrunedRaw int64  `json:"pruned_raw"`
	Pruned5m  int64  `json:"pruned_5m"`
	Pruned1h  int64  `json:"pruned_1h"`
}

type archivedLine struct {
	Seq      int64           `json:"seq"`
	TS       int64           `json:"ts"`
	Kind     string          `json:"kind"`
	ObjectID *string         `json:"object_id"`
	Payload  json.RawMessage `json:"payload"`
}

func setupCompactFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	if code, out := run(t, "init", "--store", dbPath); code != 0 {
		t.Fatalf("init exited %d: %s", code, out)
	}
	return dbPath
}

func openRawSQLite(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("opening sqlite %s: %v", dbPath, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertTestItem(t *testing.T, db *sql.DB, itemID, state string, updatedAtMs int64) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`,
		itemID, "title-"+itemID, updatedAtMs,
	)
	if err != nil {
		t.Fatalf("inserting item %s: %v", itemID, err)
	}
	if state != "in-queue" {
		if _, err := db.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID); err != nil {
			t.Fatalf("transitioning item %s to %s: %v", itemID, state, err)
		}
	}
}

func insertTestEvent(t *testing.T, db *sql.DB, tsMs int64, kind string, objectType, objectID *string, payload string) int64 {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
		tsMs, kind, objectType, objectID, payload,
	)
	if err != nil {
		t.Fatalf("inserting event %s: %v", kind, err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading last insert id: %v", err)
	}
	return seq
}

func strPtr(s string) *string { return &s }

func readGzipJSONL(t *testing.T, path string) []archivedLine {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("opening archive %s: %v", path, err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("opening gzip reader for %s: %v", path, err)
	}
	defer gr.Close()

	var lines []archivedLine
	scanner := bufio.NewScanner(gr)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var l archivedLine
		if err := json.Unmarshal(scanner.Bytes(), &l); err != nil {
			t.Fatalf("unmarshalling archive line %q: %v", scanner.Text(), err)
		}
		lines = append(lines, l)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scanning archive %s: %v", path, err)
	}
	return lines
}

func remainingSeqs(t *testing.T, db *sql.DB) []int64 {
	t.Helper()
	rows, err := db.Query(`SELECT seq FROM events ORDER BY seq ASC`)
	if err != nil {
		t.Fatalf("querying remaining seqs: %v", err)
	}
	defer rows.Close()
	var seqs []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			t.Fatalf("scanning seq: %v", err)
		}
		seqs = append(seqs, seq)
	}
	return seqs
}

func TestCompactArchivesTerminalAndHousekeepingAndPreservesActive(t *testing.T) {
	dbPath := setupCompactFixture(t)
	db := openRawSQLite(t, dbPath)

	now := time.Now().UTC()
	oldMs := now.Add(-30 * 24 * time.Hour).UnixMilli()
	recentMs := now.Add(-2 * 24 * time.Hour).UnixMilli()

	// Terminal items
	insertTestItem(t, db, "item-landed", "landed", oldMs)
	insertTestItem(t, db, "item-closed", "closed", oldMs)
	insertTestItem(t, db, "item-resolved", "resolved-elsewhere", oldMs)

	// Non-terminal items
	insertTestItem(t, db, "item-queue", "in-queue", oldMs)
	insertTestItem(t, db, "item-not-started", "not-started", oldMs)
	insertTestItem(t, db, "item-blocked", "blocked", oldMs)

	// Old terminal-item events -> MUST be archived and deleted.
	seqLandedOld := insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-landed"), `{"n":1}`)
	seqClosedOld := insertTestEvent(t, db, oldMs, "item.edited", strPtr("item"), strPtr("item-closed"), `{"n":2}`)
	seqResolvedOld := insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-resolved"), `{"n":3}`)

	// Old housekeeping / telemetry events -> MUST be archived and deleted.
	seqCPUOld := insertTestEvent(t, db, oldMs, "drain.process-cpu", strPtr("process"), strPtr("tillr-drain"), `{"cpu":0.5}`)
	seqTimingOld := insertTestEvent(t, db, oldMs, "drain.read-face-timing", strPtr("read_face"), strPtr("status"), `{"ms":12}`)
	seqHeartbeatOld := insertTestEvent(t, db, oldMs, "drain.heartbeat", nil, nil, `{"ok":true}`)
	seqPassOld := insertTestEvent(t, db, oldMs, "drain.pass", nil, nil, `{"pass":1}`)

	// Old active/in-queue/blocked item events -> MUST NEVER be deleted.
	seqQueueOld := insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-queue"), `{"keep":"queue"}`)
	seqNotStartedOld := insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-not-started"), `{"keep":"not-started"}`)
	seqBlockedOld := insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-blocked"), `{"keep":"blocked"}`)

	// Recent terminal-item and recent housekeeping events -> MUST NEVER be deleted.
	seqLandedRecent := insertTestEvent(t, db, recentMs, "item.edited", strPtr("item"), strPtr("item-landed"), `{"recent":true}`)
	seqCPURecent := insertTestEvent(t, db, recentMs, "drain.process-cpu", strPtr("process"), strPtr("tillr-drain"), `{"recent":true}`)

	// Close raw handle so checkpoint truncate is uncontested.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	code, out := run(t, "compact", "--store", dbPath, "--retain-days", "14", "--json")
	if code != 0 {
		t.Fatalf("compact exited %d: %s", code, out)
	}

	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact JSON: %v\n%s", err, out)
	}
	if env.Kind != "store.compact" {
		t.Fatalf("kind = %q, want store.compact", env.Kind)
	}
	p := env.Payload
	if p.DryRun {
		t.Fatal("expected dry_run=false")
	}
	if p.EligibleCount != 7 || p.ArchivedCount != 7 || p.DeletedCount != 7 {
		t.Fatalf("counts: eligible=%d archived=%d deleted=%d, want 7/7/7", p.EligibleCount, p.ArchivedCount, p.DeletedCount)
	}
	if p.EventHeadSeq != seqCPURecent {
		t.Fatalf("event_head_seq = %d, want %d", p.EventHeadSeq, seqCPURecent)
	}
	if p.VacuumMode != "incremental_vacuum" {
		t.Fatalf("vacuum_mode = %q, want incremental_vacuum", p.VacuumMode)
	}

	// Default archive dir is <store-dir>/archive.
	wantArchiveDir := filepath.Join(filepath.Dir(dbPath), "archive")
	if filepath.Dir(p.ArchivePath) != wantArchiveDir {
		t.Fatalf("archive dir = %q, want %q", filepath.Dir(p.ArchivePath), wantArchiveDir)
	}
	if !strings.HasSuffix(p.ArchivePath, ".jsonl.gz") {
		t.Fatalf("archive path %q does not end with .jsonl.gz", p.ArchivePath)
	}
	if _, err := os.Stat(p.ArchivePath + ".writing"); !os.IsNotExist(err) {
		t.Fatalf("temporary .writing file should not remain: err=%v", err)
	}

	// Verify archived JSONL contents match the exact 7 deleted events.
	archived := readGzipJSONL(t, p.ArchivePath)
	wantArchivedSeqs := []int64{
		seqLandedOld, seqClosedOld, seqResolvedOld,
		seqCPUOld, seqTimingOld, seqHeartbeatOld, seqPassOld,
	}
	if len(archived) != len(wantArchivedSeqs) {
		t.Fatalf("archived line count = %d, want %d", len(archived), len(wantArchivedSeqs))
	}
	for i, wantSeq := range wantArchivedSeqs {
		if archived[i].Seq != wantSeq {
			t.Fatalf("archived[%d].seq = %d, want %d", i, archived[i].Seq, wantSeq)
		}
	}

	// Verify remaining rows in events table.
	db2 := openRawSQLite(t, dbPath)
	gotRemaining := remainingSeqs(t, db2)
	wantRemaining := []int64{seqQueueOld, seqNotStartedOld, seqBlockedOld, seqLandedRecent, seqCPURecent}
	if len(gotRemaining) != len(wantRemaining) {
		t.Fatalf("remaining seqs = %v, want %v", gotRemaining, wantRemaining)
	}
	for i := range wantRemaining {
		if gotRemaining[i] != wantRemaining[i] {
			t.Fatalf("remaining[%d] = %d, want %d", i, gotRemaining[i], wantRemaining[i])
		}
	}

	// Verify events_no_delete trigger was restored and still blocks direct deletes.
	if _, err := db2.Exec(`DELETE FROM events WHERE seq = ?`, seqQueueOld); err == nil {
		t.Fatal("expected events_no_delete trigger to block direct DELETE after compact")
	}

	// Verify tillr-store check still passes with integrity ok.
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}
	checkCode, checkOut := run(t, "check", "--store", dbPath)
	if checkCode != 0 {
		t.Fatalf("check after compact exited %d: %s", checkCode, checkOut)
	}
}

func TestCompactPrunesHeavyProgressButPreservesActiveItemReference(t *testing.T) {
	dbPath := setupCompactFixture(t)
	db := openRawSQLite(t, dbPath)

	oldMs := time.Now().UTC().Add(-30 * 24 * time.Hour).UnixMilli()
	insertTestItem(t, db, "item-active", "in-queue", oldMs)
	insertTestItem(t, db, "item-terminal", "landed", oldMs)

	seqHeavy := insertTestEvent(t, db, oldMs, "drain.heavy-progress", strPtr("commit"), strPtr("green-old"), `{"phase":"started"}`)
	seqActive := insertTestEvent(t, db, oldMs, "drain.heavy-progress", strPtr("item"), strPtr("item-active"), `{"phase":"stalled"}`)
	seqTerminal := insertTestEvent(t, db, oldMs, "drain.heavy-progress", strPtr("item"), strPtr("item-terminal"), `{"phase":"ended"}`)
	seqAnchor := insertTestEvent(t, db, oldMs+time.Hour.Milliseconds(), "drain.heartbeat", nil, nil, `{"anchor":true}`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	code, out := run(t, "compact", "--store", dbPath, "--retain-days", "14", "--json")
	if code != 0 {
		t.Fatalf("compact exited %d: %s", code, out)
	}
	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact JSON: %v\n%s", err, out)
	}
	if env.Payload.EligibleCount != 2 || env.Payload.ArchivedCount != 2 || env.Payload.DeletedCount != 2 {
		t.Fatalf("counts: eligible=%d archived=%d deleted=%d, want 2/2/2", env.Payload.EligibleCount, env.Payload.ArchivedCount, env.Payload.DeletedCount)
	}

	archived := readGzipJSONL(t, env.Payload.ArchivePath)
	if len(archived) != 2 || archived[0].Seq != seqHeavy || archived[1].Seq != seqTerminal {
		t.Fatalf("archived seqs = %+v, want [%d, %d]", archived, seqHeavy, seqTerminal)
	}
	remainingDB := openRawSQLite(t, dbPath)
	gotRemaining := remainingSeqs(t, remainingDB)
	wantRemaining := []int64{seqActive, seqAnchor}
	if len(gotRemaining) != len(wantRemaining) {
		t.Fatalf("remaining seqs = %v, want %v", gotRemaining, wantRemaining)
	}
	for i := range wantRemaining {
		if gotRemaining[i] != wantRemaining[i] {
			t.Fatalf("remaining[%d] = %d, want %d", i, gotRemaining[i], wantRemaining[i])
		}
	}
}

func TestCompactNeverDeletesMaxSeqAnchorRow(t *testing.T) {
	dbPath := setupCompactFixture(t)
	db := openRawSQLite(t, dbPath)

	oldMs := time.Now().UTC().Add(-60 * 24 * time.Hour).UnixMilli()
	insertTestItem(t, db, "item-old", "landed", oldMs)

	seq1 := insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-old"), `{"step":1}`)
	seq2 := insertTestEvent(t, db, oldMs, "drain.heartbeat", nil, nil, `{"step":2}`)
	seq3 := insertTestEvent(t, db, oldMs, "drain.process-cpu", nil, nil, `{"step":3}`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	archiveDir := filepath.Join(t.TempDir(), "custom-archive")
	code, out := run(t, "compact", "--store", dbPath, "--retain-days", "14", "--archive-dir", archiveDir, "--json")
	if code != 0 {
		t.Fatalf("compact exited %d: %s", code, out)
	}

	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact JSON: %v\n%s", err, out)
	}
	if env.Payload.ArchivedCount != 2 || env.Payload.DeletedCount != 2 {
		t.Fatalf("expected 2 archived/deleted (preserving MAX(seq)=%d), got archived=%d deleted=%d",
			seq3, env.Payload.ArchivedCount, env.Payload.DeletedCount)
	}

	archived := readGzipJSONL(t, env.Payload.ArchivePath)
	if len(archived) != 2 || archived[0].Seq != seq1 || archived[1].Seq != seq2 {
		t.Fatalf("archived seqs = %+v, want [%d, %d]", archived, seq1, seq2)
	}

	db2 := openRawSQLite(t, dbPath)
	gotRemaining := remainingSeqs(t, db2)
	if len(gotRemaining) != 1 || gotRemaining[0] != seq3 {
		t.Fatalf("remaining seqs = %v, want [%d] (MAX(seq) anchor)", gotRemaining, seq3)
	}
}

func TestCompactDryRunReportsWithoutModifyingDBOrWritingArchives(t *testing.T) {
	dbPath := setupCompactFixture(t)
	db := openRawSQLite(t, dbPath)

	oldMs := time.Now().UTC().Add(-45 * 24 * time.Hour).UnixMilli()
	recentMs := time.Now().UTC().Add(-1 * time.Hour).UnixMilli()
	insertTestItem(t, db, "item-done", "closed", oldMs)
	insertTestItem(t, db, "item-open", "in-queue", oldMs)

	insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-done"), `{}`)
	insertTestEvent(t, db, oldMs, "drain.pass", nil, nil, `{}`)
	insertTestEvent(t, db, oldMs, "item.add", strPtr("item"), strPtr("item-open"), `{}`)
	insertTestEvent(t, db, recentMs, "drain.heartbeat", nil, nil, `{}`)
	walPath := dbPath + "-wal"
	walBefore, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("expected WAL-backed fixture: %v", err)
	}
	walBeforeBytes := walBefore.Size()

	archiveDir := filepath.Join(t.TempDir(), "should-not-exist")
	code, out := run(t, "compact", "--store", dbPath, "--retain-days", "14", "--archive-dir", archiveDir, "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("compact --dry-run exited %d: %s", code, out)
	}

	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding dry-run JSON: %v\n%s", err, out)
	}
	p := env.Payload
	if !p.DryRun {
		t.Fatal("expected dry_run=true")
	}
	if p.EligibleCount != 2 {
		t.Fatalf("eligible_count = %d, want 2", p.EligibleCount)
	}
	retainedSum := p.RetainedBreakdown.Newer + p.RetainedBreakdown.Head + p.RetainedBreakdown.Active + p.RetainedBreakdown.Other
	if p.TotalEvents != p.EligibleEvents+p.RetainedEvents || p.EligibleEvents != p.EligibleCount || retainedSum != p.RetainedEvents {
		t.Fatalf("inventory does not reconcile: total=%d eligible=%d retained=%d breakdown=%d", p.TotalEvents, p.EligibleCount, p.RetainedEvents, retainedSum)
	}
	if p.TotalEvents != 4 || p.RetainedBreakdown.Active != 1 || p.RetainedBreakdown.Newer != 1 || p.DBBytes == 0 || p.PageSize == 0 || p.FreelistBytes != p.FreelistCount*p.PageSize {
		t.Fatalf("unexpected retention inventory: %+v", p)
	}
	if p.ArchivedCount != 0 || p.DeletedCount != 0 {
		t.Fatalf("dry-run should archive/delete 0, got archived=%d deleted=%d", p.ArchivedCount, p.DeletedCount)
	}
	if p.ArchivePath != "" {
		t.Fatalf("dry-run should not set archive_path, got %q", p.ArchivePath)
	}
	if _, err := os.Stat(archiveDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create archive dir %s: err=%v", archiveDir, err)
	}

	walAfter, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("dry-run removed WAL: %v", err)
	}
	if walAfter.Size() != walBeforeBytes {
		t.Fatalf("dry-run changed WAL size (possible checkpoint): before=%d after=%d", walBeforeBytes, walAfter.Size())
	}
	got := remainingSeqs(t, db)
	if len(got) != 4 {
		t.Fatalf("dry-run modified events table: got %d rows, want 4", len(got))
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCompactVacuumReclaimsSpaceAndEnablesIncrementalAutoVacuum(t *testing.T) {
	dbPath := setupCompactFixture(t)
	db := openRawSQLite(t, dbPath)

	oldMs := time.Now().UTC().Add(-40 * 24 * time.Hour).UnixMilli()
	recentMs := time.Now().UTC().Add(-1 * time.Hour).UnixMilli()
	largePayload := `{"blob":"` + strings.Repeat("x", 8192) + `"}`
	for i := 0; i < 60; i++ {
		insertTestEvent(t, db, oldMs, "drain.process-cpu", nil, nil, largePayload)
	}
	insertTestEvent(t, db, recentMs, "drain.heartbeat", nil, nil, `{}`)
	// Checkpoint before measuring so before_bytes includes the large payload pages.
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("checkpoint before compact: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	code, out := run(t, "compact", "--store", dbPath, "--retain-days", "14", "--vacuum", "--json")
	if code != 0 {
		t.Fatalf("compact --vacuum exited %d: %s", code, out)
	}

	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact --vacuum JSON: %v\n%s", err, out)
	}
	p := env.Payload
	if p.DeletedCount != 60 || p.ArchivedCount != 60 {
		t.Fatalf("archived=%d deleted=%d, want 60/60", p.ArchivedCount, p.DeletedCount)
	}
	if p.VacuumMode != "vacuum" {
		t.Fatalf("vacuum_mode = %q, want vacuum", p.VacuumMode)
	}
	if p.AfterBytes >= p.BeforeBytes {
		t.Fatalf("expected DB to shrink with --vacuum: before=%d after=%d", p.BeforeBytes, p.AfterBytes)
	}

	db2 := openRawSQLite(t, dbPath)
	var autoVacuum int
	if err := db2.QueryRow(`PRAGMA auto_vacuum`).Scan(&autoVacuum); err != nil {
		t.Fatalf("reading PRAGMA auto_vacuum: %v", err)
	}
	if autoVacuum != 2 {
		t.Fatalf("PRAGMA auto_vacuum = %d, want 2 (INCREMENTAL)", autoVacuum)
	}
}

func TestCompactTextOutputAndUsageErrors(t *testing.T) {
	if code, _ := run(t, "compact"); code != 2 {
		t.Fatalf("compact without --store exited %d, want 2", code)
	}
	dbPath := setupCompactFixture(t)
	if code, _ := run(t, "compact", "--store", dbPath, "--retain-days", "-1"); code != 2 {
		t.Fatalf("compact with negative --retain-days exited %d, want 2", code)
	}
	code, out := run(t, "compact", "--store", dbPath, "--dry-run")
	if code != 0 {
		t.Fatalf("compact text summary exited %d: %s", code, out)
	}
	if !strings.Contains(string(out), "compact (dry-run):") || !strings.Contains(string(out), "inventory: total_events=") || !strings.Contains(string(out), "payload_bytes: eligible=") || !strings.Contains(string(out), "storage: db_bytes=") {
		t.Fatalf("unexpected text summary:\n%s", out)
	}
}

func TestCompactRelativeStorePath(t *testing.T) {
	dir := t.TempDir()
	bin := storeBin.Path(t)
	relPath := filepath.Join(".tillr", "state.db")
	runInDir := func(args ...string) (int, []byte) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), out
		}
		if err != nil {
			t.Fatalf("running %v: %v", args, err)
		}
		return 0, out
	}
	if code, out := runInDir("init", "--store", relPath); code != 0 {
		t.Fatalf("init exited %d: %s", code, out)
	}
	code, out := runInDir("compact", "--store", relPath, "--dry-run")
	if code != 0 {
		t.Fatalf("compact --dry-run with relative --store %q exited %d: %s", relPath, code, out)
	}
	if !strings.Contains(string(out), "compact (dry-run):") {
		t.Fatalf("unexpected text summary:\n%s", out)
	}
}

func TestCompactTelemetryOnlyRollsUpAndPrunesIdempotently(t *testing.T) {
	dbPath := setupCompactFixture(t)
	stateDB := openRawSQLite(t, dbPath)
	now := time.Now().UTC()
	oldStateMs := now.Add(-30 * 24 * time.Hour).UnixMilli()
	recentStateMs := now.Add(-1 * time.Hour).UnixMilli()
	insertTestEvent(t, stateDB, oldStateMs, "drain.heartbeat", nil, nil, `{"eligible":true}`)
	insertTestEvent(t, stateDB, recentStateMs, "drain.heartbeat", nil, nil, `{"anchor":true}`)
	beforeSeqs := remainingSeqs(t, stateDB)
	if err := stateDB.Close(); err != nil {
		t.Fatalf("closing state.db: %v", err)
	}

	telemetryPath := filepath.Join(filepath.Dir(dbPath), "telemetry.db")
	ctx := context.Background()
	tdb, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		t.Fatalf("opening telemetry.db: %v", err)
	}

	agedBase := now.Add(-48 * time.Hour).Truncate(time.Hour)
	recentTS := now.Add(-10 * time.Minute)
	err = telemetry.Append(ctx, tdb, []telemetry.Sample{
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(1 * time.Minute).UnixMilli(), Value: 100},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(2 * time.Minute).UnixMilli(), Value: 200},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: recentTS.UnixMilli(), Value: 50},
	})
	if err != nil {
		_ = tdb.Close()
		t.Fatalf("appending telemetry samples: %v", err)
	}
	if err := tdb.Close(); err != nil {
		t.Fatalf("closing telemetry.db: %v", err)
	}

	code, out := run(t, "compact", "--store", dbPath, "--telemetry-only", "--json")
	if code != 0 {
		t.Fatalf("compact --telemetry-only exited %d: %s", code, out)
	}
	if strings.Contains(string(out), `"cutoff_at"`) {
		t.Fatalf("expected cutoff_at to be omitted in --telemetry-only --json output:\n%s", out)
	}
	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact --telemetry-only JSON: %v\n%s", err, out)
	}
	if !env.Payload.TelemetryOnly || env.Payload.CutoffAt != nil {
		t.Fatalf("expected telemetry_only=true and cutoff_at=nil, got %+v", env.Payload)
	}
	if env.Payload.Telemetry == nil {
		t.Fatalf("expected telemetry payload in %+v", env.Payload)
	}
	tp := env.Payload.Telemetry
	if !tp.Present || tp.Path != telemetryPath {
		t.Fatalf("unexpected telemetry header: %+v", tp)
	}
	if tp.RolledUp == 0 || tp.PrunedRaw != 2 {
		t.Fatalf("unexpected telemetry compact counts: %+v (want rolled_up>0, pruned_raw=2)", tp)
	}

	// Verify state.db was not modified and no archive/ directory was created.
	stateDBAfter := openRawSQLite(t, dbPath)
	afterSeqs := remainingSeqs(t, stateDBAfter)
	if len(afterSeqs) != len(beforeSeqs) {
		t.Fatalf("state.db seqs changed after --telemetry-only: got %v, want %v", afterSeqs, beforeSeqs)
	}
	for i := range beforeSeqs {
		if afterSeqs[i] != beforeSeqs[i] {
			t.Fatalf("state.db seqs changed after --telemetry-only: got %v, want %v", afterSeqs, beforeSeqs)
		}
	}
	archiveDir := filepath.Join(filepath.Dir(dbPath), "archive")
	if _, err := os.Stat(archiveDir); !os.IsNotExist(err) {
		t.Fatalf("expected no archive/ directory after --telemetry-only, stat err=%v", err)
	}

	// Verify aged samples were pruned, recent sample remains, and 1h rollup has count=2, sum=300.
	rawDB := openRawSQLite(t, telemetryPath)
	var rawCount int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM telemetry_samples`).Scan(&rawCount); err != nil {
		t.Fatalf("counting remaining raw samples: %v", err)
	}
	if rawCount != 1 {
		t.Fatalf("remaining raw samples = %d, want 1", rawCount)
	}
	var rollupCount int64
	var rollupSum float64
	if err := rawDB.QueryRow(
		`SELECT count, sum_value FROM telemetry_rollups WHERE bucket = '1h' AND kind = 'drain.loop-pass' AND subject_key = 'step-a' AND bucket_start_ms = ?`,
		agedBase.UnixMilli(),
	).Scan(&rollupCount, &rollupSum); err != nil {
		t.Fatalf("reading 1h rollup: %v", err)
	}
	if rollupCount != 2 || rollupSum != 300 {
		t.Fatalf("1h rollup = (count=%d, sum=%v), want (2, 300)", rollupCount, rollupSum)
	}

	// Re-run must be idempotent with zero double-counting on the agedBase rollup row.
	code, out = run(t, "compact", "--store", dbPath, "--telemetry-only", "--json")
	if code != 0 {
		t.Fatalf("second compact --telemetry-only exited %d: %s", code, out)
	}
	var env2 compactEnvelope
	if err := json.Unmarshal(out, &env2); err != nil {
		t.Fatalf("decoding second compact --telemetry-only JSON: %v\n%s", err, out)
	}
	if env2.Payload.Telemetry == nil || env2.Payload.Telemetry.PrunedRaw != 0 {
		t.Fatalf("expected pruned_raw=0 on second run, got %+v", env2.Payload.Telemetry)
	}
	if err := rawDB.QueryRow(
		`SELECT count, sum_value FROM telemetry_rollups WHERE bucket = '1h' AND kind = 'drain.loop-pass' AND subject_key = 'step-a' AND bucket_start_ms = ?`,
		agedBase.UnixMilli(),
	).Scan(&rollupCount, &rollupSum); err != nil {
		t.Fatalf("re-reading 1h rollup: %v", err)
	}
	if rollupCount != 2 || rollupSum != 300 {
		t.Fatalf("1h rollup after re-run = (count=%d, sum=%v), want (2, 300)", rollupCount, rollupSum)
	}
}

func TestCompactWithTelemetryFlagAndMissingTelemetryDB(t *testing.T) {
	dbPath := setupCompactFixture(t)
	telemetryPath := filepath.Join(filepath.Dir(dbPath), "telemetry.db")

	code, out := run(t, "compact", "--store", dbPath, "--telemetry", "--json")
	if code != 0 {
		t.Fatalf("compact --telemetry on missing telemetry.db exited %d: %s", code, out)
	}
	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact --telemetry JSON: %v\n%s", err, out)
	}
	if env.Payload.Telemetry == nil || env.Payload.Telemetry.Present {
		t.Fatalf("expected telemetry present=false, got %+v", env.Payload.Telemetry)
	}
	if _, err := os.Stat(telemetryPath); !os.IsNotExist(err) {
		t.Fatalf("expected missing telemetry.db not to be created, stat err=%v", err)
	}

	// Create telemetry.db with an aged sample and verify --dry-run does not mutate it.
	ctx := context.Background()
	tdb, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		t.Fatalf("opening telemetry.db: %v", err)
	}
	err = telemetry.Append(ctx, tdb, []telemetry.Sample{
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: time.Now().UTC().Add(-48 * time.Hour).UnixMilli(), Value: 42},
	})
	_ = tdb.Close()
	if err != nil {
		t.Fatalf("appending sample: %v", err)
	}

	code, out = run(t, "compact", "--store", dbPath, "--telemetry-only", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("compact --telemetry-only --dry-run exited %d: %s", code, out)
	}
	var dryEnv compactEnvelope
	if err := json.Unmarshal(out, &dryEnv); err != nil {
		t.Fatalf("decoding dry-run JSON: %v\n%s", err, out)
	}
	if !dryEnv.Payload.DryRun || dryEnv.Payload.Telemetry == nil || !dryEnv.Payload.Telemetry.Present || dryEnv.Payload.Telemetry.RolledUp != 0 || dryEnv.Payload.Telemetry.PrunedRaw != 0 {
		t.Fatalf("unexpected dry-run telemetry report: %+v", dryEnv.Payload)
	}
	rawDB := openRawSQLite(t, telemetryPath)
	var rawCount int
	if err := rawDB.QueryRow(`SELECT COUNT(*) FROM telemetry_samples`).Scan(&rawCount); err != nil {
		t.Fatalf("counting raw samples after dry-run: %v", err)
	}
	if rawCount != 1 {
		t.Fatalf("dry-run mutated telemetry_samples count to %d, want 1", rawCount)
	}
}

func TestCompactTelemetryInvalidFlagsAndTextOutput(t *testing.T) {
	dbPath := setupCompactFixture(t)
	for _, args := range [][]string{
		{"compact", "--store", dbPath, "--telemetry", "--telemetry-only"},
		{"compact", "--store", dbPath, "--telemetry", "--telemetry-raw-hours", "0"},
		{"compact", "--store", dbPath, "--telemetry-only", "--telemetry-raw-hours", "-1"},
		{"compact", "--store", dbPath, "--telemetry-only", "--telemetry-5m-days", "0"},
		{"compact", "--store", dbPath, "--telemetry-only", "--telemetry-1h-days", "0"},
	} {
		if code, out := run(t, args...); code != 2 {
			t.Fatalf("%v exited %d, want 2: %s", args, code, out)
		}
	}

	code, out := run(t, "compact", "--store", dbPath, "--telemetry-only")
	if code != 0 {
		t.Fatalf("compact --telemetry-only text exited %d: %s", code, out)
	}
	if !strings.Contains(string(out), "compact (applied): telemetry-only") || !strings.Contains(string(out), "telemetry: path=") {
		t.Fatalf("unexpected telemetry-only text output:\n%s", out)
	}
}

func TestCompactTelemetryEmptyDB(t *testing.T) {
	dbPath := setupCompactFixture(t)
	telemetryPath := filepath.Join(filepath.Dir(dbPath), "telemetry.db")
	ctx := context.Background()
	tdb, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		t.Fatalf("opening empty telemetry.db: %v", err)
	}
	if err := tdb.Close(); err != nil {
		t.Fatalf("closing empty telemetry.db: %v", err)
	}

	code, out := run(t, "compact", "--store", dbPath, "--telemetry-only", "--json")
	if code != 0 {
		t.Fatalf("compact --telemetry-only on empty telemetry.db exited %d: %s", code, out)
	}
	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact --telemetry-only JSON: %v\n%s", err, out)
	}
	tp := env.Payload.Telemetry
	if tp == nil || !tp.Present || tp.RolledUp != 0 || tp.PrunedRaw != 0 || tp.Pruned5m != 0 || tp.Pruned1h != 0 {
		t.Fatalf("unexpected empty telemetry report: %+v", tp)
	}
}

func TestCompactWithTelemetryCompactsBothStores(t *testing.T) {
	dbPath := setupCompactFixture(t)
	stateDB := openRawSQLite(t, dbPath)
	now := time.Now().UTC()
	oldStateMs := now.Add(-30 * 24 * time.Hour).UnixMilli()
	recentStateMs := now.Add(-1 * time.Hour).UnixMilli()
	seqOld := insertTestEvent(t, stateDB, oldStateMs, "drain.heartbeat", nil, nil, `{"eligible":true}`)
	seqAnchor := insertTestEvent(t, stateDB, recentStateMs, "drain.heartbeat", nil, nil, `{"anchor":true}`)
	if err := stateDB.Close(); err != nil {
		t.Fatalf("closing state.db: %v", err)
	}

	telemetryPath := filepath.Join(filepath.Dir(dbPath), "telemetry.db")
	ctx := context.Background()
	tdb, err := telemetry.Open(ctx, telemetryPath)
	if err != nil {
		t.Fatalf("opening telemetry.db: %v", err)
	}
	agedBase := now.Add(-48 * time.Hour).Truncate(time.Hour)
	err = telemetry.Append(ctx, tdb, []telemetry.Sample{
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(1 * time.Minute).UnixMilli(), Value: 100},
		{Kind: "drain.loop-pass", SubjectKey: "step-a", TSMillis: agedBase.Add(2 * time.Minute).UnixMilli(), Value: 200},
	})
	if err != nil {
		_ = tdb.Close()
		t.Fatalf("appending telemetry samples: %v", err)
	}
	if err := tdb.Close(); err != nil {
		t.Fatalf("closing telemetry.db: %v", err)
	}

	code, out := run(t, "compact", "--store", dbPath, "--telemetry", "--json")
	if code != 0 {
		t.Fatalf("compact --telemetry exited %d: %s", code, out)
	}
	var env compactEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("decoding compact --telemetry JSON: %v\n%s", err, out)
	}
	p := env.Payload
	if p.TelemetryOnly || p.CutoffAt == nil {
		t.Fatalf("expected telemetry_only=false and non-nil cutoff_at, got %+v", p)
	}
	if p.EligibleCount != 1 || p.ArchivedCount != 1 || p.DeletedCount != 1 {
		t.Fatalf("state.db counts = eligible:%d archived:%d deleted:%d, want 1/1/1", p.EligibleCount, p.ArchivedCount, p.DeletedCount)
	}
	if p.Telemetry == nil || !p.Telemetry.Present || p.Telemetry.RolledUp == 0 || p.Telemetry.PrunedRaw != 2 {
		t.Fatalf("unexpected telemetry report: %+v", p.Telemetry)
	}

	stateDBAfter := openRawSQLite(t, dbPath)
	seqs := remainingSeqs(t, stateDBAfter)
	for _, s := range seqs {
		if s == seqOld {
			t.Fatalf("expected old seq %d to be deleted, remaining=%v", seqOld, seqs)
		}
	}
	if len(seqs) == 0 || seqs[len(seqs)-1] != seqAnchor {
		t.Fatalf("expected anchor seq %d to remain, got %v", seqAnchor, seqs)
	}
}
