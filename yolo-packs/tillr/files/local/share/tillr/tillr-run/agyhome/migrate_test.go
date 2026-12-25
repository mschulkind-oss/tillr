package agyhome

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestIsTillrWorkerConversation(t *testing.T) {
	tests := []struct {
		name  string
		ws    string
		title string
		prev  string
		want  bool
	}{
		{"item worktree", `["file:///workspace/.tillr/items/item-request-abc/worktree"]`, "Build something", "", true},
		{"pool lane", `["file:///workspace/.tillr/items/.pool-lanes/slot-3"]`, "", "", true},
		{"durable lanes", `["file:///workspace/.yolo/durable/git-lean-high/lanes/.pool-lanes/slot-4"]`, "", "", true},
		{"probe", `["file:///workspace"]`, "", "Reply with one word: ok. Do not use any tools.", true},
		{"alert triage", `["file:///workspace"]`, "", "# alrt-e4fe66e811a4e57e0f9a5650c7b36369 — Alert triage", true},
		{"outside work", `["file:///workspace"]`, "", "# Outside-work batch triage for item-1", true},
		{"item title", `["file:///workspace"]`, "# item-request-abc — fix bug", "", true},
		{"fixer title", `["file:///workspace"]`, "# fixer-main-123 — fix trunk", "", true},
		{"desk title", `["file:///workspace"]`, "# desk-foo — plan", "", true},
		{"sync title", `["file:///workspace"]`, "# sync-design-bar", "", true},
		{"cannot resume", `["file:///workspace"]`, "The adapter declares cannot-resume. Continue...", "", true},
		{"interactive", `["file:///workspace"]`, "Harness Handoff Latest Pi Session", "pick up from latest pi session", false},
		{"interactive untitled", `["file:///workspace"]`, "", "let's inspect the drain", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTillrWorkerConversation(tc.ws, tc.title, tc.prev); got != tc.want {
				t.Fatalf("IsTillrWorkerConversation(%q, %q, %q) = %v, want %v", tc.ws, tc.title, tc.prev, got, tc.want)
			}
		})
	}
}

func seedTestDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ddl := `
CREATE TABLE conversation_summaries (
	conversation_id text PRIMARY KEY,
	title text NOT NULL DEFAULT "",
	preview text NOT NULL DEFAULT "",
	step_count integer NOT NULL DEFAULT 0,
	last_modified_time datetime NOT NULL,
	workspace_uris text NOT NULL,
	status text NOT NULL DEFAULT "",
	source text NOT NULL DEFAULT "",
	project_id text NOT NULL DEFAULT "",
	agent_name text NOT NULL DEFAULT "",
	parent_conversation_id text NOT NULL DEFAULT "",
	nesting_depth integer NOT NULL DEFAULT 0,
	battle_id text NOT NULL DEFAULT "",
	winning_conversation_id text NOT NULL DEFAULT "",
	not_fully_idle numeric NOT NULL DEFAULT false,
	killed numeric NOT NULL DEFAULT false,
	last_user_input_time datetime NOT NULL,
	last_user_input_step_index integer NOT NULL DEFAULT -1,
	app_data_dir text NOT NULL DEFAULT "",
	raw_summary blob,
	group_id text NOT NULL DEFAULT ""
);
CREATE INDEX idx_conversation_summaries_last_user_input_time ON conversation_summaries(last_user_input_time);
CREATE INDEX idx_conversation_summaries_last_modified_time ON conversation_summaries(last_modified_time);
CREATE TABLE conversation_parents (conversation_id TEXT PRIMARY KEY, parent_id TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE search_schema_version (version INTEGER PRIMARY KEY);
CREATE VIRTUAL TABLE conversations_fts USING fts5(
	conversation_id UNINDEXED,
	chunk_index UNINDEXED,
	chunk_first_step UNINDEXED,
	chunk_last_step UNINDEXED,
	last_modified_time UNINDEXED,
	step_count UNINDEXED,
	last_step_created_at UNINDEXED,
	archived UNINDEXED,
	user_step_byte_offsets UNINDEXED,
	agent_step_byte_offsets UNINDEXED,
	title,
	workspace,
	project,
	user_body,
	agent_body,
	tokenize = 'unicode61 remove_diacritics 2',
	prefix = '1 2 3'
);
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatalf("seed schema: %v", err)
	}
	return db
}

func insertSummaryRow(t *testing.T, db *sql.DB, id, title, preview, ws, status string, notIdle int, appDataDir string) {
	t.Helper()
	_, err := db.Exec(`
INSERT INTO conversation_summaries (
	conversation_id, title, preview, step_count, last_modified_time, workspace_uris,
	status, not_fully_idle, last_user_input_time, app_data_dir, raw_summary
) VALUES (?, ?, ?, 3, '2026-12-18T12:00:00Z', ?, ?, ?, '2026-12-18T12:00:00Z', ?, X'0102')
`, id, title, preview, ws, status, notIdle, appDataDir)
	if err != nil {
		t.Fatalf("insertSummaryRow(%s): %v", id, err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_parents (conversation_id, parent_id) VALUES (?, '')`, id); err != nil {
		t.Fatalf("insert parent(%s): %v", id, err)
	}
	if _, err := db.Exec(`INSERT INTO conversations_fts (conversation_id, title, workspace) VALUES (?, ?, ?)`, id, title, ws); err != nil {
		t.Fatalf("insert fts(%s): %v", id, err)
	}
}

func writeConvArtifacts(t *testing.T, dir, id, marker string) {
	t.Helper()
	brainDir := filepath.Join(dir, "brain", id)
	convDir := filepath.Join(dir, "conversations")
	annDir := filepath.Join(dir, "annotations")
	for _, d := range []string{brainDir, convDir, annDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(brainDir, "meta.txt"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(convDir, id+".pb"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{".db", ".db-wal", ".db-shm"} {
		if err := os.WriteFile(filepath.Join(convDir, id+ext), []byte(marker+ext), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(annDir, id+".pb"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateLosslessAndIdempotent(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "unified-home", ".gemini", "antigravity-cli")
	dstDir := filepath.Join(root, "durable", "agent-homes", "tillr", ".gemini", "antigravity-cli")

	srcDB := seedTestDB(t, srcDir)
	defer srcDB.Close()

	// 1. Idle tillr lane worker -> should migrate.
	insertSummaryRow(t, srcDB, "conv-worker-1", "# item-request-1 — fix bug", "", `["file:///workspace/.tillr/items/item-request-1/worktree"]`, "idle", 0, srcDir)
	writeConvArtifacts(t, srcDir, "conv-worker-1", "worker-1")

	// 2. Idle alert triage on /workspace -> should migrate.
	insertSummaryRow(t, srcDB, "conv-worker-2", "", "# alrt-123 — Alert triage", `["file:///workspace"]`, "idle", 0, srcDir)
	writeConvArtifacts(t, srcDir, "conv-worker-2", "worker-2")

	// 3. Active worker -> should be skipped.
	insertSummaryRow(t, srcDB, "conv-worker-active", "# item-request-2 — running", "", `["file:///workspace/.pool-lanes/slot-1"]`, "active", 1, srcDir)
	writeConvArtifacts(t, srcDir, "conv-worker-active", "worker-active")

	// 4. Interactive session -> must stay in source.
	insertSummaryRow(t, srcDB, "conv-interactive", "Interactive Session", "help me debug", `["file:///workspace"]`, "idle", 0, srcDir)
	writeConvArtifacts(t, srcDir, "conv-interactive", "interactive")

	// Pre-populate a file in dstDir for conv-worker-2 to ensure existing dest files are never clobbered.
	if err := os.MkdirAll(filepath.Join(dstDir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "conversations", "conv-worker-2.pb"), []byte("existing-dest"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dry run mutates nothing.
	var dryBuf bytes.Buffer
	if code := RunCLI([]string{"--source", srcDir, "--dest", dstDir, "--dry-run", "--json"}, &dryBuf, &dryBuf); code != 0 {
		t.Fatalf("dry-run CLI failed (%d): %s", code, dryBuf.String())
	}
	var dryRes Result
	if err := json.Unmarshal(dryBuf.Bytes(), &dryRes); err != nil {
		t.Fatalf("unmarshal dry-run: %v", err)
	}
	if dryRes.Candidates != 2 || dryRes.SkippedActive != 1 || dryRes.Migrated != 0 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "conversations", "conv-worker-1.pb")); err != nil {
		t.Fatalf("dry-run removed source file: %v", err)
	}

	// Real run moves conv-worker-1 and conv-worker-2, skips active, preserves interactive.
	res, err := Migrate(context.Background(), Options{SourceDir: srcDir, DestDir: dstDir})
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.Candidates != 2 || res.Migrated != 2 || res.SkippedActive != 1 {
		t.Fatalf("unexpected migrate result: %+v", res)
	}

	// Check source DB rows.
	var srcCount int
	if err := srcDB.QueryRow(`SELECT COUNT(*) FROM conversation_summaries`).Scan(&srcCount); err != nil || srcCount != 2 {
		t.Fatalf("src rows = %d (err=%v), want 2 (active + interactive)", srcCount, err)
	}

	// Check dest DB rows and rewritten app_data_dir.
	dstDB, err := sql.Open("sqlite", filepath.Join(dstDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dstDB.Close()

	var dstCount int
	if err := dstDB.QueryRow(`SELECT COUNT(*) FROM conversation_summaries`).Scan(&dstCount); err != nil || dstCount != 2 {
		t.Fatalf("dst rows = %d (err=%v), want 2", dstCount, err)
	}
	var appDir string
	if err := dstDB.QueryRow(`SELECT app_data_dir FROM conversation_summaries WHERE conversation_id = 'conv-worker-1'`).Scan(&appDir); err != nil || appDir != dstDir {
		t.Fatalf("app_data_dir = %q (err=%v), want %q", appDir, err, dstDir)
	}

	// Verify existing dest file was not overwritten.
	gotExisting, err := os.ReadFile(filepath.Join(dstDir, "conversations", "conv-worker-2.pb"))
	if err != nil || string(gotExisting) != "existing-dest" {
		t.Fatalf("existing dest file clobbered: %q (err=%v)", string(gotExisting), err)
	}

	// Verify moved brain + conversation (.pb and .db/.db-wal/.db-shm) + annotation for conv-worker-1.
	if _, err := os.Stat(filepath.Join(dstDir, "brain", "conv-worker-1", "meta.txt")); err != nil {
		t.Fatalf("missing moved brain dir: %v", err)
	}
	for _, ext := range []string{".pb", ".db", ".db-wal", ".db-shm"} {
		if _, err := os.Stat(filepath.Join(dstDir, "conversations", "conv-worker-1"+ext)); err != nil {
			t.Fatalf("missing moved conversation %s: %v", ext, err)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "conversations", "conv-worker-1"+ext)); !os.IsNotExist(err) {
			t.Fatalf("source conversation %s still exists: %v", ext, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dstDir, "annotations", "conv-worker-1.pb")); err != nil {
		t.Fatalf("missing moved annotation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "brain", "conv-worker-1")); !os.IsNotExist(err) {
		t.Fatalf("source brain dir still exists: %v", err)
	}

	// Sentinel was not written because skippedActive == 1; now mark active idle and re-run.
	if _, err := srcDB.Exec(`UPDATE conversation_summaries SET status = 'idle', not_fully_idle = 0 WHERE conversation_id = 'conv-worker-active'`); err != nil {
		t.Fatal(err)
	}
	res2, err := Migrate(context.Background(), Options{SourceDir: srcDir, DestDir: dstDir})
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if res2.Migrated != 1 || res2.SkippedActive != 0 {
		t.Fatalf("second migrate result = %+v, want migrated=1 skipped=0", res2)
	}

	// Third run hits sentinel and skips immediately.
	res3, err := Migrate(context.Background(), Options{SourceDir: srcDir, DestDir: dstDir})
	if err != nil {
		t.Fatalf("third Migrate: %v", err)
	}
	if !res3.SentinelSkipped {
		t.Fatalf("expected SentinelSkipped on third run, got %+v", res3)
	}
}

func TestMigrateSyncsNewerSourceColumnsIntoExistingDestDB(t *testing.T) {
	root := t.TempDir()
	srcDir := filepath.Join(root, "unified-home", ".gemini", "antigravity-cli")
	dstDir := filepath.Join(root, "durable", "agent-homes", "tillr", ".gemini", "antigravity-cli")

	srcDB := seedTestDB(t, srcDir)
	defer srcDB.Close()
	if _, err := srcDB.Exec(`ALTER TABLE conversation_summaries ADD COLUMN non_top_level INTEGER DEFAULT 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := srcDB.Exec(`ALTER TABLE conversation_summaries ADD COLUMN pinned INTEGER DEFAULT 0`); err != nil {
		t.Fatal(err)
	}
	insertSummaryRow(t, srcDB, "conv-schema-drift", "# item-request-99 — drift", "", `["file:///workspace/.tillr/items/item-request-99/worktree"]`, "idle", 0, srcDir)
	writeConvArtifacts(t, srcDir, "conv-schema-drift", "drift")

	// Pre-create destDB with the older schema lacking non_top_level and pinned.
	dstDB := seedTestDB(t, dstDir)
	if err := dstDB.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := Migrate(context.Background(), Options{SourceDir: srcDir, DestDir: dstDir})
	if err != nil {
		t.Fatalf("Migrate with schema drift: %v", err)
	}
	if res.Migrated != 1 {
		t.Fatalf("Migrated = %d, want 1", res.Migrated)
	}
	var srcCount int
	if err := srcDB.QueryRow(`SELECT COUNT(*) FROM conversation_summaries`).Scan(&srcCount); err != nil || srcCount != 0 {
		t.Fatalf("srcCount = %d (err=%v), want 0", srcCount, err)
	}
}
