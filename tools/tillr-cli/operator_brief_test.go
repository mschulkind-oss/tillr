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
	"time"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/event"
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

func ptrStr(s string) *string { return &s }

func TestOperatorBriefPopulatedStoreAndLatency(t *testing.T) {
	repo, baseSHA := initBriefGitRepo(t)
	// Point refs/tillr/green at baseSHA, then advance HEAD by 1 commit.
	if out, err := exec.Command("git", "-C", repo, "update-ref", "refs/tillr/green", baseSHA).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, "file2.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "add", "file2.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", repo, "commit", "-m", "second").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	tipOut, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	tipSHA := strings.TrimSpace(string(tipOut))

	// Write watch rules for remediation classification.
	rulesDir := filepath.Join(repo, "config", "tillr", "watch")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ruleEsc := `
[rule]
id = "drain-store-busy"
scope = "drain"
severity = "high"

[rule.reads]
events = ["drain.pass"]

[rule.when]
type = "predicate_match"
match = { kind = "drain.pass" }

[rule.guidance]
summary = "Store is busy."

[rule.delivery]
remediation = "escalate"
`
	ruleAuto := `
[rule]
id = "fast-gate-run-slow"
scope = "gate"
severity = "medium"

[rule.reads]
events = ["gate.verdict"]

[rule.when]
type = "predicate_match"
match = { kind = "gate.verdict" }

[rule.guidance]
summary = "Fast gate check slow."

[rule.delivery]
remediation = "auto-item"
`
	if err := os.WriteFile(filepath.Join(rulesDir, "esc.toml"), []byte(ruleEsc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "auto.toml"), []byte(ruleAuto), 0o644); err != nil {
		t.Fatal(err)
	}

	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	now := time.Now().UTC()
	nowMS := now.UnixMilli()
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatalf("CurrentOwner: %v", err)
	}
	ownerJSON, _ := json.Marshal(here)

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		ddls := []string{
			`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, started_at INTEGER NOT NULL, refreshed_at INTEGER NOT NULL, next_pass_at INTEGER NOT NULL, loop_owner TEXT, lanes TEXT, stop_requested INTEGER, ended_at INTEGER)`,
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, updated_at INTEGER NOT NULL, seat TEXT NOT NULL DEFAULT '', express INTEGER NOT NULL DEFAULT 0, waiting_on TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE IF NOT EXISTS lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, item_id TEXT, run_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, lane_id TEXT, started_at INTEGER)`,
			`CREATE TABLE IF NOT EXISTS alert_episodes (alert_id TEXT PRIMARY KEY, rule_id TEXT NOT NULL, subject_key TEXT NOT NULL, episode_num INTEGER NOT NULL, state TEXT NOT NULL, severity TEXT NOT NULL, condition_fingerprint TEXT NOT NULL, opened_seq INTEGER NOT NULL, opened_at INTEGER NOT NULL, last_observed_seq INTEGER NOT NULL, last_observed_at INTEGER NOT NULL, observation_count INTEGER NOT NULL DEFAULT 1, occurrence_count INTEGER NOT NULL DEFAULT 1, tracking_item_id TEXT, bundle_json TEXT NOT NULL, variables_json TEXT NOT NULL DEFAULT '{}', settlement_state TEXT NOT NULL DEFAULT 'uninvestigated', escalated_to TEXT, triage_state TEXT NOT NULL DEFAULT 'untriaged')`,
		}
		for _, ddl := range ddls {
			if _, err := tx.Exec(ddl); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, lanes, stop_requested) VALUES (?, ?, ?, ?, ?, ?, 0)`,
			"sess-1", nowMS-10000, nowMS-2000, nowMS+3000, string(ownerJSON), `["lane-1","lane-2"]`); err != nil {
			return err
		}
		items := []struct {
			id, state, seat, wait string
			exp                   int
		}{
			{"fixer-main-abc", "in-queue", "build", "", 1},
			{"item-blocked", "blocked", "build", "trunk-broken", 0},
			{"slow-check-go-affected", "in-queue", "build", "", 0},
			{"item-landed", "landed", "build", "", 0},
			{"item-access", "blocked", "build", "obstacle-access", 0},
		}
		for _, it := range items {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat, express, waiting_on) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				it.id, it.id, it.state, nowMS-60000, it.seat, it.exp, it.wait); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, tracking_item_id, bundle_json, settlement_state) VALUES (?, ?, ?, 1, 'open', 'high', 'fp1', 1, ?, 1, ?, NULL, '{}', 'uninvestigated')`,
			"alert-esc-1", "drain-store-busy", "store", nowMS-5000, nowMS-5000); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, tracking_item_id, bundle_json, settlement_state) VALUES (?, ?, ?, 1, 'open', 'medium', 'fp2', 2, ?, 2, ?, 'slow-check-go-affected', '{}', 'investigating')`,
			"alert-auto-1", "fast-gate-run-slow", "go-affected", nowMS-5000, nowMS-5000); err != nil {
			return err
		}

		// Record obstacle hold (D-OD13 access wait).
		hold := obstacles.NewHold("item-access", "run-access", "access", map[string]string{
			"MISSING":  "API token",
			"EVIDENCE": "401 unauthorized",
		}, nil, baseSHA, nil)
		holdPayload, _ := json.Marshal(hold)
		if _, err := tx.Append(event.Event{
			Kind:       obstacles.HeldKind,
			At:         time.UnixMilli(nowMS - 30000).UTC(),
			ObjectType: "item",
			ObjectID:   ptrStr("item-access"),
			Payload:    holdPayload,
		}); err != nil {
			return err
		}

		// Record 1h wasted work events.
		evts := []struct {
			kind    string
			ts      int64
			payload string
		}{
			{"gate.verdict", nowMS - 200000, `{"result":"fail","duration_ms":60000}`},
			{"gate.verdict", nowMS - 120000, `{"result":"pass","duration_ms":120000}`},
			{"land.landing", nowMS - 100000, `{"result":"landed"}`},
			{"land.landing", nowMS - 90000, `{"result":"squash-conflict"}`},
			{"drain.heavy-progress", nowMS - 180000, `{"phase":"ended","outcome":"red"}`},
			{"drain.heavy-fault", nowMS - 60000, `{"tip":"` + tipSHA + `","error":"disk full"}`},
		}
		for _, ev := range evts {
			if _, err := tx.Exec(`INSERT INTO events(kind, ts, object_type, payload) VALUES (?, ?, 'test', ?)`,
				ev.kind, ev.ts, ev.payload); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	s.Close()

	start := time.Now()
	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath, "--rules", rulesDir}, &stdout, &stderr)
	elapsed := time.Since(start)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("populated brief: code=%d stderr=%q", code, stderr.String())
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("populated brief took %s, want < 500ms", elapsed)
	}

	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal populated brief: %v\n%s", err, stdout.String())
	}
	if !got.Loop.Running || got.Loop.PID != here.PID || !got.Loop.StoreHealthy {
		t.Fatalf("unexpected loop: %+v (want running=true pid=%d)", got.Loop, here.PID)
	}
	if got.Trunk.TipSHA != tipSHA || got.Trunk.GreenSHA != baseSHA || got.Trunk.CommitsUnproved != 1 {
		t.Fatalf("unexpected trunk: %+v", got.Trunk)
	}
	if len(got.Trunk.ActiveFixers) != 1 || got.Trunk.ActiveFixers[0].ItemID != "fixer-main-abc" {
		t.Fatalf("unexpected active_fixers: %+v", got.Trunk.ActiveFixers)
	}
	if got.Capacity.OrdinaryLimit != 2 {
		t.Fatalf("ordinary_limit = %d, want 2", got.Capacity.OrdinaryLimit)
	}
	if got.Queue.Counts.InQueue != 2 || got.Queue.Counts.Blocked != 2 || got.Queue.Counts.Landed != 1 {
		t.Fatalf("unexpected queue counts: %+v", got.Queue.Counts)
	}
	if len(got.Queue.Bottlenecks) != 2 {
		t.Fatalf("bottlenecks = %+v, want 2", got.Queue.Bottlenecks)
	}
	if len(got.Alerts.Escalated) != 1 || got.Alerts.Escalated[0].RuleID != "drain-store-busy" {
		t.Fatalf("unexpected escalated alerts: %+v", got.Alerts.Escalated)
	}
	if len(got.Alerts.AutoItems) != 1 || !got.Alerts.AutoItems[0].Quiet || got.Alerts.AutoItems[0].ItemID != "slow-check-go-affected" {
		t.Fatalf("unexpected auto_items alerts: %+v", got.Alerts.AutoItems)
	}
	if len(got.AuthorityQueue.OwnerWaits) != 1 || got.AuthorityQueue.OwnerWaits[0].ID != "item-access" || got.AuthorityQueue.OwnerWaits[0].Kind != "access" {
		t.Fatalf("unexpected owner_waits: %+v", got.AuthorityQueue.OwnerWaits)
	}
	if len(got.AuthorityQueue.WhaleActions) == 0 || got.AuthorityQueue.WhaleActions[0].Kind != "invariant-remedy" || got.AuthorityQueue.WhaleActions[0].ID != "heavy-fault:heavy" || got.AuthorityQueue.WhaleActions[0].SuggestedCommand == "" {
		t.Fatalf("unexpected whale_actions: %+v", got.AuthorityQueue.WhaleActions)
	}
	if got.WastedWork1H.RegateCount != 1 || got.WastedWork1H.SquashConflicts != 1 || got.WastedWork1H.GateMinutesPerLanding != 3.0 || got.WastedWork1H.TrunkRedMinutes <= 0 {
		t.Fatalf("unexpected wasted_work_1h: %+v", got.WastedWork1H)
	}
}
