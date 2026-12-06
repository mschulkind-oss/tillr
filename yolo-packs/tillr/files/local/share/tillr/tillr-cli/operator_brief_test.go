package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func initBriefGitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial commit")
	head := runGit("rev-parse", "HEAD")
	return dir, head
}

func TestOperatorBriefEmptyStoreAndGitHealth(t *testing.T) {
	repo, head := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	s.Close()

	// 1. Without refs/tillr/green: trunk.health == "unproved", exit 0, no null arrays.
	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("empty brief (unproved): code=%d stderr=%q", code, stderr.String())
	}
	rawJSON := stdout.String()
	if strings.Contains(rawJSON, ": null") {
		t.Fatalf("JSON output contains null array/field:\n%s", rawJSON)
	}
	var doc map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal brief json: %v\n%s", err, rawJSON)
	}
	if int(doc["schema_version"].(float64)) != 1 || int(doc["contract_version"].(float64)) != 1 {
		t.Fatalf("unexpected versions: %v / %v", doc["schema_version"], doc["contract_version"])
	}
	trunk := doc["trunk"].(map[string]any)
	if trunk["health"] != "unproved" || trunk["tip_sha"] != head || trunk["green_sha"] != "" {
		t.Fatalf("unexpected trunk: %+v (want health=unproved, tip=%s)", trunk, head)
	}

	// 2. With refs/tillr/green == HEAD: trunk.health == "green".
	cmd := exec.Command("git", "-C", repo, "update-ref", "refs/tillr/green", head)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref: %v\n%s", err, out)
	}
	stdout.Reset()
	stderr.Reset()
	code = runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("empty brief (green): code=%d stderr=%q", code, stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal green brief: %v", err)
	}
	trunk = doc["trunk"].(map[string]any)
	if trunk["health"] != "green" || trunk["green_sha"] != head {
		t.Fatalf("unexpected green trunk: %+v", trunk)
	}

	// 3. Human-readable text renders all 6 sections in exact triage_order.
	stdout.Reset()
	stderr.Reset()
	code = runOperatorBrief([]string{"--root", repo, "--store", storePath}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("text brief: code=%d stderr=%q", code, stderr.String())
	}
	text := stdout.String()
	order := []string{
		"escalate_meta_alarms",
		"trunk_and_fixers",
		"owner_waits",
		"whale_actions",
		"queue_bottlenecks",
		"capacity_scaling",
	}
	lastIdx := -1
	for _, sec := range order {
		idx := strings.Index(text, sec)
		if idx < 0 {
			t.Fatalf("text output missing section %q:\n%s", sec, text)
		}
		if idx <= lastIdx {
			t.Fatalf("section %q out of triage_order (idx=%d <= last=%d):\n%s", sec, idx, lastIdx, text)
		}
		lastIdx = idx
	}
}

func TestOperatorBriefDegradedModeLockedAndUnreadable(t *testing.T) {
	repo, head := initBriefGitRepo(t)
	if out, err := exec.Command("git", "-C", repo, "update-ref", "refs/tillr/green", head).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}

	// Case A: Missing/unreadable store exits 2 with store-independent fields populated.
	missingStore := filepath.Join(repo, ".tillr", "missing.db")
	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", missingStore}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("missing store: code=%d, want 2", code)
	}
	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal degraded json: %v\n%s", err, stdout.String())
	}
	if got.Loop.StoreHealthy || got.Loop.StoreError == "" {
		t.Fatalf("expected store_healthy=false and store_error set, got %+v", got.Loop)
	}
	if got.Trunk.TipSHA != head || got.Trunk.GreenSHA != head {
		t.Fatalf("expected git SHAs populated in degraded mode, got %+v", got.Trunk)
	}

	// Case B: Locked store (non-WAL rollback DB with active BEGIN EXCLUSIVE) times out at 2s and exits 2.
	lockedStore := filepath.Join(t.TempDir(), "locked.db")
	db, err := sql.Open("sqlite", "file:"+lockedStore)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE events (seq INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`ROLLBACK`)

	stdout.Reset()
	stderr.Reset()
	code = runOperatorBrief([]string{"--json", "--root", repo, "--store", lockedStore}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("locked store: code=%d, want 2 (stderr=%q)", code, stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal locked degraded json: %v\n%s", err, stdout.String())
	}
	if got.Loop.StoreHealthy || got.Loop.StoreError == "" {
		t.Fatalf("expected store_healthy=false and store_error set on locked store, got %+v", got.Loop)
	}
	if got.Trunk.TipSHA != head || got.Trunk.GreenSHA != head {
		t.Fatalf("expected git SHAs populated on locked store, got %+v", got.Trunk)
	}
}

func TestOperatorBriefReadOnlyEnforcement(t *testing.T) {
	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Record tables before running brief.
	db, err := sql.Open("sqlite", "file:"+storePath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tablesBefore := listTables(t, db)

	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("brief on empty store: code=%d stderr=%q", code, stderr.String())
	}

	tablesAfter := listTables(t, db)
	if strings.Join(tablesBefore, ",") != strings.Join(tablesAfter, ",") {
		t.Fatalf("brief mutated schema tables: before=%v after=%v", tablesBefore, tablesAfter)
	}
}

func listTables(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}
