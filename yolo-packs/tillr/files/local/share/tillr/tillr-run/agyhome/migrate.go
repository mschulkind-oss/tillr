// Package agyhome isolates tillr's Antigravity CLI (agy) worker sessions out of
// the user's primary $HOME/.gemini/antigravity-cli into an isolated worker home
// (${XDG_STATE_HOME:-$HOME/.local/state}/tillr/agy-home/.gemini/antigravity-cli/,
// or $TILLR_AGY_HOME/.gemini/antigravity-cli/) with an idempotent, lossless
// migration of historical worker sessions.
package agyhome

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/record"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

const sentinelFileName = ".migrate-v2.done"
const lockFileName = ".migrate.lock"

// Options configures a lossless tillr agy worker session migration.
type Options struct {
	SourceDir            string
	DestDir              string
	ActiveConversationID string
	DryRun               bool
	Force                bool
}

// Result reports the outcome of Migrate.
type Result struct {
	Candidates      int    `json:"candidates"`
	Migrated        int    `json:"migrated"`
	SkippedActive   int    `json:"skipped_active"`
	FilesMoved      int    `json:"files_moved"`
	SourceDir       string `json:"source_dir"`
	DestDir         string `json:"dest_dir"`
	DryRun          bool   `json:"dry_run"`
	SentinelSkipped bool   `json:"sentinel_skipped,omitempty"`
}

var workerTitlePrefixes = []string{
	"Reply with one word: ok. Do not use any tools.",
	"# alrt-",
	"# Outside-work batch triage for ",
	"# item-",
	"# fixer-",
	"# desk-",
	"# sync-",
	"The adapter declares cannot-resume.",
}

// IsTillrWorkerConversation reports whether a conversation_summaries row belongs
// to a headless tillr worker or probe rather than an interactive user session.
func IsTillrWorkerConversation(workspaceURIs, title, preview string) bool {
	if strings.Contains(workspaceURIs, "/.tillr/items/") ||
		strings.Contains(workspaceURIs, "/.pool-lanes/") ||
		(strings.Contains(workspaceURIs, "/.yolo/durable/") && strings.Contains(workspaceURIs, "/lanes/")) {
		return true
	}
	trimmedTitle := strings.TrimSpace(title)
	trimmedPreview := strings.TrimSpace(preview)
	for _, prefix := range workerTitlePrefixes {
		if strings.HasPrefix(trimmedTitle, prefix) || strings.HasPrefix(trimmedPreview, prefix) {
			return true
		}
	}
	return false
}

// ResolveWorkerHome returns the isolated worker HOME directory for agy:
// $TILLR_AGY_HOME if set, else ${XDG_STATE_HOME:-$HOME/.local/state}/tillr/agy-home.
func ResolveWorkerHome(origHome string) string {
	if override := strings.TrimSpace(os.Getenv("TILLR_AGY_HOME")); override != "" {
		return override
	}
	if xdgState := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdgState != "" {
		return filepath.Join(xdgState, "tillr", "agy-home")
	}
	if strings.TrimSpace(origHome) != "" {
		return filepath.Join(origHome, ".local", "state", "tillr", "agy-home")
	}
	return ""
}

// ResolveDefaults fills unset SourceDir, DestDir, and ActiveConversationID from
// the process environment.
func ResolveDefaults(opts Options) Options {
	var home string
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
		home = h
	}
	if strings.TrimSpace(opts.SourceDir) == "" && home != "" {
		opts.SourceDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	if strings.TrimSpace(opts.DestDir) == "" {
		if workerHome := ResolveWorkerHome(home); workerHome != "" {
			opts.DestDir = filepath.Join(workerHome, ".gemini", "antigravity-cli")
		}
	}
	if strings.TrimSpace(opts.ActiveConversationID) == "" {
		opts.ActiveConversationID = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	}
	return opts
}

// Migrate idempotently and losslessly moves historical tillr worker sessions from
// SourceDir into DestDir without deleting any session data.
func Migrate(ctx context.Context, opts Options) (Result, error) {
	opts = ResolveDefaults(opts)
	res := Result{
		SourceDir: opts.SourceDir,
		DestDir:   opts.DestDir,
		DryRun:    opts.DryRun,
	}
	if opts.SourceDir == "" || opts.DestDir == "" {
		return res, nil
	}
	srcReal := evalSymlinksOrClean(opts.SourceDir)
	dstReal := evalSymlinksOrClean(opts.DestDir)
	if srcReal == dstReal {
		return res, nil
	}
	srcDBPath := filepath.Join(opts.SourceDir, "conversation_summaries.db")
	if _, err := os.Stat(srcDBPath); err != nil {
		if os.IsNotExist(err) {
			return res, nil
		}
		return res, fmt.Errorf("stat source db: %w", err)
	}

	destRoot := filepath.Dir(filepath.Dir(opts.DestDir)) // <bucket> above .gemini/antigravity-cli
	sentinelPath := filepath.Join(destRoot, sentinelFileName)

	if !opts.DryRun && !opts.Force {
		if err := os.MkdirAll(destRoot, 0o755); err != nil {
			return res, fmt.Errorf("create dest bucket dir: %w", err)
		}
		unlock, err := acquireFileLock(filepath.Join(destRoot, lockFileName))
		if err != nil {
			return res, fmt.Errorf("lock migration: %w", err)
		}
		defer unlock()

		if _, err := os.Stat(sentinelPath); err == nil {
			res.SentinelSkipped = true
			return res, nil
		}
	}

	srcDB, err := sql.Open("sqlite", srcDBPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return res, fmt.Errorf("open source db: %w", err)
	}
	defer srcDB.Close()

	cols, err := tableColumns(ctx, srcDB, "conversation_summaries")
	if err != nil {
		return res, err
	}
	if len(cols) == 0 {
		return res, nil
	}

	candidates, skippedActive, err := loadCandidates(ctx, srcDB, cols, opts.ActiveConversationID)
	if err != nil {
		return res, err
	}
	res.Candidates = len(candidates)
	res.SkippedActive = skippedActive

	if opts.DryRun {
		return res, nil
	}
	if len(candidates) == 0 {
		if skippedActive == 0 {
			if err := writeSentinel(sentinelPath); err != nil {
				return res, err
			}
		}
		return res, nil
	}

	if err := ensureDestDirs(opts.DestDir); err != nil {
		return res, err
	}

	destDBPath := filepath.Join(opts.DestDir, "conversation_summaries.db")
	destDB, err := sql.Open("sqlite", destDBPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return res, fmt.Errorf("open dest db: %w", err)
	}
	defer destDB.Close()

	if err := ensureDestSchema(ctx, srcDB, destDB); err != nil {
		return res, err
	}

	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.id
		moved, moveErr := moveConversationFiles(opts.SourceDir, opts.DestDir, c.id)
		if moveErr != nil {
			return res, fmt.Errorf("move files for %s: %w", c.id, moveErr)
		}
		res.FilesMoved += moved
	}

	if err := insertDestRows(ctx, srcDB, destDB, cols, candidates, opts.SourceDir, opts.DestDir); err != nil {
		return res, err
	}
	if err := deleteSourceRows(ctx, srcDB, ids); err != nil {
		return res, err
	}
	res.Migrated = len(candidates)

	if skippedActive == 0 {
		if err := writeSentinel(sentinelPath); err != nil {
			return res, err
		}
	}
	return res, nil
}

// RunCLI executes the `tillr-run migrate-agy-home` command.
func RunCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate-agy-home", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts Options
	var jsonOut bool
	fs.StringVar(&opts.SourceDir, "source", "", "source antigravity-cli directory (default: $HOME/.gemini/antigravity-cli)")
	fs.StringVar(&opts.DestDir, "dest", "", "destination antigravity-cli directory (default: ${XDG_STATE_HOME:-$HOME/.local/state}/tillr/agy-home/.gemini/antigravity-cli)")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "report candidate counts without moving files or modifying databases")
	fs.BoolVar(&opts.Force, "force", false, "ignore the migration sentinel and re-scan source database")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON result")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: tillr-run migrate-agy-home [--source DIR] [--dest DIR] [--dry-run] [--force] [--json]")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return record.ExitOK
		}
		return record.ExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}

	res, err := Migrate(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(stderr, "migrate-agy-home: %v\n", err)
		return record.ExitInternal
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(stderr, "encode json: %v\n", err)
			return record.ExitInternal
		}
		return record.ExitOK
	}
	fmt.Fprintf(stdout, "migrate-agy-home: candidates=%d migrated=%d skipped_active=%d files_moved=%d dry_run=%v sentinel_skipped=%v\n",
		res.Candidates, res.Migrated, res.SkippedActive, res.FilesMoved, res.DryRun, res.SentinelSkipped)
	return record.ExitOK
}

type summaryCandidate struct {
	id     string
	values []any
}

func evalSymlinksOrClean(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

func acquireFileLock(lockPath string) (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}

func writeSentinel(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create sentinel parent: %w", err)
	}
	return os.WriteFile(path, []byte("v1\n"), 0o644)
}

func ensureDestDirs(destDir string) error {
	for _, sub := range []string{"annotations", "bin", "brain", "cache", "conversations", "log"} {
		if err := os.MkdirAll(filepath.Join(destDir, sub), 0o755); err != nil {
			return fmt.Errorf("create dest subdir %s: %w", sub, err)
		}
	}
	return nil
}

func tableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&count)
	return count > 0, err
}

func tableColumns(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	exists, err := tableExists(ctx, db, table)
	if err != nil || !exists {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, quoteIdent(table)))
	if err != nil {
		return nil, fmt.Errorf("pragma table_info(%s): %w", table, err)
	}
	defer rows.Close()

	var cols []string
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func loadCandidates(ctx context.Context, srcDB *sql.DB, cols []string, activeID string) ([]summaryCandidate, int, error) {
	colIdx := make(map[string]int, len(cols))
	quotedCols := make([]string, len(cols))
	for i, c := range cols {
		colIdx[c] = i
		quotedCols[i] = quoteIdent(c)
	}
	idIdx, okID := colIdx["conversation_id"]
	if !okID {
		return nil, 0, errors.New("conversation_summaries missing conversation_id column")
	}

	rows, err := srcDB.QueryContext(ctx, `SELECT `+strings.Join(quotedCols, ", ")+` FROM conversation_summaries`)
	if err != nil {
		return nil, 0, fmt.Errorf("query conversation_summaries: %w", err)
	}
	defer rows.Close()

	var candidates []summaryCandidate
	var skippedActive int
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, 0, err
		}
		id := asString(raw[idIdx])
		ws := asStringAt(raw, colIdx, "workspace_uris")
		title := asStringAt(raw, colIdx, "title")
		preview := asStringAt(raw, colIdx, "preview")
		if !IsTillrWorkerConversation(ws, title, preview) {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(asStringAt(raw, colIdx, "status")))
		notIdle := asBoolIntAt(raw, colIdx, "not_fully_idle")
		if (activeID != "" && id == activeID) || status == "active" || notIdle {
			skippedActive++
			continue
		}
		candidates = append(candidates, summaryCandidate{id: id, values: raw})
	}
	return candidates, skippedActive, rows.Err()
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return ""
	}
}

func asStringAt(row []any, idx map[string]int, col string) string {
	i, ok := idx[col]
	if !ok {
		return ""
	}
	return asString(row[i])
}

func asBoolIntAt(row []any, idx map[string]int, col string) bool {
	i, ok := idx[col]
	if !ok || row[i] == nil {
		return false
	}
	switch x := row[i].(type) {
	case int64:
		return x != 0
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	default:
		return false
	}
}

func ensureDestSchema(ctx context.Context, srcDB, destDB *sql.DB) error {
	for _, item := range []struct {
		typ  string
		name string
	}{
		{"table", "conversation_summaries"},
		{"table", "conversation_parents"},
		{"table", "search_schema_version"},
		{"table", "conversations_fts"},
		{"index", "idx_conversation_summaries_last_user_input_time"},
		{"index", "idx_conversation_summaries_last_modified_time"},
	} {
		exists, err := tableExists(ctx, destDB, item.name)
		if err != nil {
			return err
		}
		if exists {
			if item.typ == "table" && (item.name == "conversation_summaries" || item.name == "conversation_parents") {
				if err := syncTableColumns(ctx, srcDB, destDB, item.name); err != nil {
					return err
				}
			}
			continue
		}
		var ddl sql.NullString
		err = srcDB.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = ? AND name = ?`, item.typ, item.name).Scan(&ddl)
		if errors.Is(err, sql.ErrNoRows) || !ddl.Valid || strings.TrimSpace(ddl.String) == "" {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := destDB.ExecContext(ctx, makeCreateIfNotExists(ddl.String)); err != nil {
			return fmt.Errorf("create %s %s in dest: %w", item.typ, item.name, err)
		}
	}
	return nil
}

func syncTableColumns(ctx context.Context, srcDB, destDB *sql.DB, table string) error {
	destCols, err := tableColumns(ctx, destDB, table)
	if err != nil {
		return err
	}
	has := make(map[string]bool, len(destCols))
	for _, c := range destCols {
		has[c] = true
	}
	rows, err := srcDB.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, quoteIdent(table)))
	if err != nil {
		return err
	}
	defer rows.Close()
	type colDef struct {
		name string
		typ  string
		dflt sql.NullString
	}
	var missing []colDef
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if !has[name] {
			missing = append(missing, colDef{name: name, typ: typ, dflt: dflt})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range missing {
		stmt := fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s`, quoteIdent(table), quoteIdent(col.name))
		if strings.TrimSpace(col.typ) != "" {
			stmt += " " + col.typ
		}
		if col.dflt.Valid && strings.TrimSpace(col.dflt.String) != "" {
			stmt += " DEFAULT " + col.dflt.String
		}
		if _, err := destDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add column %s.%s in dest: %w", table, col.name, err)
		}
	}
	return nil
}

func makeCreateIfNotExists(ddl string) string {
	trimmed := strings.TrimSpace(ddl)
	upper := strings.ToUpper(trimmed)
	for _, prefix := range []string{"CREATE TABLE ", "CREATE VIRTUAL TABLE ", "CREATE INDEX "} {
		if strings.HasPrefix(upper, prefix) && !strings.Contains(upper, "IF NOT EXISTS") {
			return trimmed[:len(prefix)] + "IF NOT EXISTS " + trimmed[len(prefix):]
		}
	}
	return trimmed
}

func insertDestRows(ctx context.Context, srcDB, destDB *sql.DB, cols []string, candidates []summaryCandidate, srcDir, dstDir string) error {
	tx, err := destDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin dest tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	quotedCols := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	appDataDirIdx := -1
	for i, c := range cols {
		quotedCols[i] = quoteIdent(c)
		placeholders[i] = "?"
		if c == "app_data_dir" {
			appDataDirIdx = i
		}
	}
	stmtSQL := fmt.Sprintf(`INSERT OR IGNORE INTO conversation_summaries (%s) VALUES (%s)`,
		strings.Join(quotedCols, ", "), strings.Join(placeholders, ", "))
	stmt, err := tx.PrepareContext(ctx, stmtSQL)
	if err != nil {
		return fmt.Errorf("prepare dest insert: %w", err)
	}
	defer stmt.Close()

	srcReal := evalSymlinksOrClean(srcDir)
	for _, c := range candidates {
		vals := make([]any, len(c.values))
		copy(vals, c.values)
		if appDataDirIdx >= 0 {
			cur := asString(vals[appDataDirIdx])
			if cur != "" && (cur == srcDir || evalSymlinksOrClean(cur) == srcReal) {
				vals[appDataDirIdx] = dstDir
			}
		}
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return fmt.Errorf("insert summary %s: %w", c.id, err)
		}
	}

	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.id
	}
	if err := copyAuxiliaryRows(ctx, srcDB, tx, "conversation_parents", ids); err != nil {
		return err
	}
	if err := copyAuxiliaryRows(ctx, srcDB, tx, "conversations_fts", ids); err != nil {
		return err
	}
	return tx.Commit()
}

func copyAuxiliaryRows(ctx context.Context, srcDB *sql.DB, destTx *sql.Tx, table string, ids []string) error {
	srcCols, err := tableColumns(ctx, srcDB, table)
	if err != nil || len(srcCols) == 0 {
		return err
	}
	// Verify dest table exists by querying sqlite_master on the tx.
	var count int
	if err := destTx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil || count == 0 {
		return err
	}
	destRows, err := destTx.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, quoteIdent(table)))
	if err != nil {
		return err
	}
	destHas := map[string]bool{}
	for destRows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt sql.NullString
		var pk int
		if scanErr := destRows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); scanErr != nil {
			_ = destRows.Close()
			return scanErr
		}
		destHas[name] = true
	}
	if rowsErr := destRows.Err(); rowsErr != nil {
		_ = destRows.Close()
		return rowsErr
	}
	_ = destRows.Close()

	var cols []string
	for _, c := range srcCols {
		if destHas[c] {
			cols = append(cols, c)
		}
	}
	if len(cols) == 0 {
		return nil
	}
	quoted := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quoteIdent(c)
		placeholders[i] = "?"
	}
	selectSQL := fmt.Sprintf(`SELECT %s FROM %s WHERE conversation_id = ?`, strings.Join(quoted, ", "), quoteIdent(table))
	insertSQL := fmt.Sprintf(`INSERT OR IGNORE INTO %s (%s) VALUES (%s)`, quoteIdent(table), strings.Join(quoted, ", "), strings.Join(placeholders, ", "))
	insStmt, err := destTx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return err
	}
	defer insStmt.Close()

	for _, id := range ids {
		rows, err := srcDB.QueryContext(ctx, selectSQL, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			raw := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range raw {
				ptrs[i] = &raw[i]
			}
			if scanErr := rows.Scan(ptrs...); scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			if _, execErr := insStmt.ExecContext(ctx, raw...); execErr != nil {
				_ = rows.Close()
				return execErr
			}
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			_ = rows.Close()
			return rowsErr
		}
		_ = rows.Close()
	}
	return nil
}

func deleteSourceRows(ctx context.Context, srcDB *sql.DB, ids []string) error {
	tx, err := srcDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin source delete tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, table := range []string{"conversation_summaries", "conversation_parents", "conversations_fts"} {
		exists, err := tableExists(ctx, srcDB, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		stmt, err := tx.PrepareContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE conversation_id = ?`, quoteIdent(table)))
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := stmt.ExecContext(ctx, id); err != nil {
				_ = stmt.Close()
				return err
			}
		}
		_ = stmt.Close()
	}
	return tx.Commit()
}

func moveConversationFiles(srcDir, dstDir, id string) (int, error) {
	moved := 0
	for _, pair := range [][2]string{
		{filepath.Join(srcDir, "brain", id), filepath.Join(dstDir, "brain", id)},
		{filepath.Join(srcDir, "conversations", id+".pb"), filepath.Join(dstDir, "conversations", id+".pb")},
		{filepath.Join(srcDir, "conversations", id+".db"), filepath.Join(dstDir, "conversations", id+".db")},
		{filepath.Join(srcDir, "conversations", id+".db-wal"), filepath.Join(dstDir, "conversations", id+".db-wal")},
		{filepath.Join(srcDir, "conversations", id+".db-shm"), filepath.Join(dstDir, "conversations", id+".db-shm")},
	} {
		didMove, err := movePath(pair[0], pair[1])
		if err != nil {
			return moved, err
		}
		if didMove {
			moved++
		}
	}

	annSrcDir := filepath.Join(srcDir, "annotations")
	if entries, err := os.ReadDir(annSrcDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), id) {
				didMove, moveErr := movePath(filepath.Join(annSrcDir, e.Name()), filepath.Join(dstDir, "annotations", e.Name()))
				if moveErr != nil {
					return moved, moveErr
				}
				if didMove {
					moved++
				}
			}
		}
	}
	return moved, nil
}

func movePath(src, dst string) (bool, error) {
	if _, err := os.Lstat(src); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if _, err := os.Lstat(dst); err == nil {
		// Never overwrite or delete an existing destination entry.
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	if err := os.Rename(src, dst); err == nil {
		return true, nil
	} else if !isCrossDevice(err) {
		return false, err
	}
	if err := copyPath(src, dst); err != nil {
		return false, err
	}
	if err := os.RemoveAll(src); err != nil {
		return false, err
	}
	return true, nil
}

func isCrossDevice(err error) bool {
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return errors.Is(linkErr.Err, syscall.EXDEV)
	}
	return errors.Is(err, syscall.EXDEV)
}

func copyPath(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyPath(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
