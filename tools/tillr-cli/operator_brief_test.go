package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
	_ "modernc.org/sqlite"
)

type briefTemplateFile struct {
	rel  string
	mode fs.FileMode
	data []byte
}

var (
	briefRepoOnce  sync.Once
	briefRepoFiles []briefTemplateFile
	briefRepoHead  string
	briefRepoErr   error

	briefStoreOnce  sync.Once
	briefStoreBytes []byte
	briefStoreErr   error
)

func initBriefGitRepo(t *testing.T) (string, string) {
	t.Helper()
	briefRepoOnce.Do(func() {
		tmplDir, err := os.MkdirTemp("", "tillr-brief-repo-*")
		if err != nil {
			briefRepoErr = err
			return
		}
		defer os.RemoveAll(tmplDir)

		runGit := func(args ...string) (string, error) {
			cmd := exec.Command("git", append([]string{"-C", tmplDir}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out)), nil
		}
		for _, args := range [][]string{
			{"init", "-b", "main"},
			{"config", "user.name", "Test User"},
			{"config", "user.email", "test@example.com"},
		} {
			if _, err := runGit(args...); err != nil {
				briefRepoErr = err
				return
			}
		}
		if err := os.WriteFile(filepath.Join(tmplDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
			briefRepoErr = err
			return
		}
		if _, err := runGit("add", "README.md"); err != nil {
			briefRepoErr = err
			return
		}
		if _, err := runGit("commit", "-m", "initial commit"); err != nil {
			briefRepoErr = err
			return
		}
		head, err := runGit("rev-parse", "HEAD")
		if err != nil {
			briefRepoErr = err
			return
		}
		briefRepoHead = head

		briefRepoErr = filepath.WalkDir(tmplDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(tmplDir, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			briefRepoFiles = append(briefRepoFiles, briefTemplateFile{
				rel:  rel,
				mode: info.Mode().Perm(),
				data: data,
			})
			return nil
		})
	})
	if briefRepoErr != nil {
		t.Fatalf("init brief git repo template: %v", briefRepoErr)
	}

	dir := t.TempDir()
	for _, f := range briefRepoFiles {
		dst := filepath.Join(dir, f.rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, f.data, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir, briefRepoHead
}

func seedEmptyBriefStore(t *testing.T, storePath string) {
	t.Helper()
	briefStoreOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-brief-store-*")
		if err != nil {
			briefStoreErr = err
			return
		}
		defer os.RemoveAll(dir)
		p := filepath.Join(dir, "state.db")
		s, err := store.Open(context.Background(), p, true)
		if err != nil {
			briefStoreErr = err
			return
		}
		if err := s.Close(); err != nil {
			briefStoreErr = err
			return
		}
		tmplDB, err := sql.Open("sqlite", "file:"+p)
		if err != nil {
			briefStoreErr = err
			return
		}
		_, ckptErr := tmplDB.Exec(`PRAGMA journal_mode=DELETE`)
		_ = tmplDB.Close()
		if ckptErr != nil {
			briefStoreErr = ckptErr
			return
		}
		briefStoreBytes, briefStoreErr = os.ReadFile(p)
	})
	if briefStoreErr != nil {
		t.Fatalf("seed brief store template: %v", briefStoreErr)
	}
	if err := os.WriteFile(storePath, briefStoreBytes, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorBriefEmptyStoreAndGitHealth(t *testing.T) {
	t.Parallel()
	repo, head := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	seedEmptyBriefStore(t, storePath)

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
	t.Parallel()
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
	t.Parallel()
	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	seedEmptyBriefStore(t, storePath)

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
	seedEmptyBriefStore(t, storePath)
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	now := time.Now().UTC()
	nowMS := now.UnixMilli()
	// Without Linux procfs the brief cannot verify a recorded owner as live.
	owner := &presence.Owner{PID: 1234, Start: "1", Domain: "other-boot:pid"}
	wantRunning, wantPID := false, 0
	if runtime.GOOS == "linux" {
		owner, err = presence.CurrentOwner()
		if err != nil {
			t.Fatalf("CurrentOwner: %v", err)
		}
		wantRunning, wantPID = true, owner.PID
	}
	ownerJSON, _ := json.Marshal(owner)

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
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat, express, waiting_on) VALUES (?, ?, 'in-queue', ?, ?, ?, ?)`,
				it.id, it.id, nowMS-60000, it.seat, it.exp, it.wait); err != nil {
				return err
			}
			if it.state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, it.state, it.id); err != nil {
					return err
				}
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

	qBefore := store.SQLQueriesIssued()
	rBefore := store.SQLRowsRead()
	evBefore := store.EventRowsRead()
	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath, "--rules", rulesDir}, &stdout, &stderr)
	queries := store.SQLQueriesIssued() - qBefore
	rowsRead := store.SQLRowsRead() - rBefore
	eventRowsRead := store.EventRowsRead() - evBefore
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("populated brief: code=%d stderr=%q", code, stderr.String())
	}
	if queries <= 0 || queries > 200 {
		t.Fatalf("populated brief issued %d SQL queries, want 1..200", queries)
	}
	if rowsRead > 300 {
		t.Fatalf("populated brief read %d SQL rows, want <= 300", rowsRead)
	}
	if eventRowsRead > 50 {
		t.Fatalf("populated brief read %d event rows, want <= 50", eventRowsRead)
	}

	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal populated brief: %v\n%s", err, stdout.String())
	}
	if got.Loop.Running != wantRunning || got.Loop.PID != wantPID || !got.Loop.StoreHealthy {
		t.Fatalf("unexpected loop: %+v (want running=%t pid=%d)", got.Loop, wantRunning, wantPID)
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

func TestOperatorBriefAlertProjectionSummaryLinksAndQuiet(t *testing.T) {
	t.Parallel()
	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rulesDir := filepath.Join(repo, "config", "tillr", "watch")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	seedEmptyBriefStore(t, storePath)
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	nowMS := time.Now().UTC().UnixMilli()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		ddls := []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, updated_at INTEGER NOT NULL, seat TEXT NOT NULL DEFAULT '', express INTEGER NOT NULL DEFAULT 0, waiting_on TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE IF NOT EXISTS alert_episodes (alert_id TEXT PRIMARY KEY, rule_id TEXT NOT NULL, subject_key TEXT NOT NULL, episode_num INTEGER NOT NULL, state TEXT NOT NULL, severity TEXT NOT NULL, condition_fingerprint TEXT NOT NULL, opened_seq INTEGER NOT NULL, opened_at INTEGER NOT NULL, last_observed_seq INTEGER NOT NULL, last_observed_at INTEGER NOT NULL, observation_count INTEGER NOT NULL DEFAULT 1, occurrence_count INTEGER NOT NULL DEFAULT 1, tracking_item_id TEXT, bundle_json TEXT NOT NULL, variables_json TEXT NOT NULL DEFAULT '{}', settlement_state TEXT NOT NULL DEFAULT 'uninvestigated', escalated_to TEXT, escalation_rung INTEGER NOT NULL DEFAULT 0, quiet_wake_cause TEXT, triage_state TEXT NOT NULL DEFAULT 'untriaged')`,
			`CREATE TABLE IF NOT EXISTS alert_item_links (alert_id TEXT NOT NULL, item_id TEXT NOT NULL, relation TEXT NOT NULL, linked_at INTEGER NOT NULL, linked_by TEXT, note TEXT, event_seq INTEGER NOT NULL, PRIMARY KEY (alert_id, item_id))`,
		}
		for _, ddl := range ddls {
			if _, err := tx.Exec(ddl); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('item-quiet-active', 'quiet', 'in-queue', ?)`, nowMS-5000); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, waiting_on) VALUES ('item-woken-blocked', 'woken', 'in-queue', ?, 'owner-answer')`, nowMS-5000); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-woken-blocked'`); err != nil {
			return err
		}
		// 1. Live escalated alert with explicit escalation_rung = 3.
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state, escalated_to, escalation_rung) VALUES ('al-esc', 'rule-esc', 'subj-esc', 1, 'open', 'high', 'fp-esc', 1, ?, 1, ?, '{}', 'uninvestigated', 'owner', 3)`, nowMS-10000, nowMS-10000); err != nil {
			return err
		}
		// 2. Live quiet auto-item alert linked ONLY via alert_item_links (tracking_item_id is NULL).
		// Must be counted in live_unsettled_count (NOT historical_unsettled_count).
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, tracking_item_id, bundle_json, settlement_state) VALUES ('al-quiet', 'rule-auto', 'subj-quiet', 1, 'open', 'medium', 'fp-quiet', 2, ?, 2, ?, NULL, '{}', 'investigating')`, nowMS-8000, nowMS-8000); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO alert_item_links(alert_id, item_id, relation, linked_at, event_seq) VALUES ('al-quiet', 'item-quiet-active', 'filed', ?, 2)`, nowMS-8000); err != nil {
			return err
		}
		// 3. Live auto-item alert woken because linked item is blocked.
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, tracking_item_id, bundle_json, settlement_state, quiet_wake_cause) VALUES ('al-woken', 'rule-auto', 'subj-woken', 1, 'open', 'medium', 'fp-woken', 3, ?, 3, ?, 'item-woken-blocked', '{}', 'uninvestigated', 'linked-item-blocked')`, nowMS-6000, nowMS-6000); err != nil {
			return err
		}
		// 4. Historical unsettled alert (state = 'resolved', settlement_state = 'uninvestigated').
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state) VALUES ('al-hist', 'rule-hist', 'subj-hist', 1, 'resolved', 'low', 'fp-hist', 4, ?, 4, ?, '{}', 'uninvestigated')`, nowMS-4000, nowMS-4000); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed alerts: %v", err)
	}
	s.Close()

	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath, "--rules", rulesDir}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("brief failed: code=%d stderr=%q", code, stderr.String())
	}
	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Alerts.LiveUnsettledCount != 3 {
		t.Fatalf("live_unsettled_count = %d, want 3 (live quiet auto-item must not be miscounted as historical)", got.Alerts.LiveUnsettledCount)
	}
	if got.Alerts.HistoricalUnsettledCount != 1 {
		t.Fatalf("historical_unsettled_count = %d, want 1", got.Alerts.HistoricalUnsettledCount)
	}
	if len(got.Alerts.Escalated) != 1 || got.Alerts.Escalated[0].AlertID != "al-esc" || got.Alerts.Escalated[0].Rung != 3 {
		t.Fatalf("unexpected escalated alerts: %+v", got.Alerts.Escalated)
	}
	if len(got.Alerts.AutoItems) != 2 {
		t.Fatalf("auto_items len = %d, want 2: %+v", len(got.Alerts.AutoItems), got.Alerts.AutoItems)
	}
	byID := map[string]briefAutoItemAlert{}
	for _, ai := range got.Alerts.AutoItems {
		byID[ai.AlertID] = ai
	}
	q := byID["al-quiet"]
	if q.ItemID != "item-quiet-active" || q.ItemState != "in-queue" || !q.Quiet || q.QuietWakeCause != "" {
		t.Fatalf("al-quiet mismatch: %+v", q)
	}
	w := byID["al-woken"]
	if w.ItemID != "item-woken-blocked" || w.ItemState != "blocked" || w.Quiet || w.QuietWakeCause != "linked-item-blocked" {
		t.Fatalf("al-woken mismatch: %+v", w)
	}
}

func TestOperatorBriefWaitingOnJSONParsing(t *testing.T) {
	t.Parallel()
	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	seedEmptyBriefStore(t, storePath)
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	nowMS := time.Now().UTC().UnixMilli()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, updated_at INTEGER NOT NULL, seat TEXT NOT NULL DEFAULT '', express INTEGER NOT NULL DEFAULT 0, waiting_on TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		rows := []struct {
			id, wait string
		}{
			{"item-json-owner", `{"waiter":"owner","reason":"needs owner ruling"}`},
			{"item-json-dep", `{"waiter":"item:fixer-123","reason":"waiting for trunk fixer"}`},
			{"item-json-known-reason", `{"waiter":"","reason":"trunk-broken"}`},
			{"item-json-custom", `{"waiter":"","reason":"unlisted-custom-reason"}`},
			{"item-plain", `trunk-broken`},
		}
		for i, r := range rows {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat, waiting_on) VALUES (?, ?, 'in-queue', ?, 'build', ?)`,
				r.id, r.id, nowMS-int64(1000*(len(rows)-i)), r.wait); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = ?`, r.id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed items: %v", err)
	}
	s.Close()

	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("brief failed: code=%d stderr=%q", code, stderr.String())
	}
	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	byID := map[string]briefBottleneck{}
	for _, b := range got.Queue.Bottlenecks {
		byID[b.ItemID] = b
		if strings.HasPrefix(b.ItemID, "item-json-") && b.Mover == holdrules.Unknown.Mover {
			t.Fatalf("structured waiting_on emitted Unknown mover %q for %s: %+v", b.Mover, b.ItemID, b)
		}
	}
	if b := byID["item-json-owner"]; b.Reason != "needs owner ruling" || b.Mover != "owner" {
		t.Fatalf("item-json-owner = %+v, want reason='needs owner ruling' mover='owner'", b)
	}
	if b := byID["item-json-dep"]; b.Reason != "waiting for trunk fixer" || b.Mover != "item:fixer-123" {
		t.Fatalf("item-json-dep = %+v, want reason='waiting for trunk fixer' mover='item:fixer-123'", b)
	}
	wantTrunkMover := holdrules.For("trunk-broken").Mover
	if b := byID["item-json-known-reason"]; b.Reason != "trunk-broken" || b.Mover != wantTrunkMover {
		t.Fatalf("item-json-known-reason = %+v, want reason='trunk-broken' mover=%q", b, wantTrunkMover)
	}
	if b := byID["item-json-custom"]; b.Reason != "unlisted-custom-reason" || b.Mover != "drain" {
		t.Fatalf("item-json-custom = %+v, want reason='unlisted-custom-reason' mover='drain'", b)
	}
	if b := byID["item-plain"]; b.Reason != "trunk-broken" || b.Mover != wantTrunkMover {
		t.Fatalf("item-plain = %+v, want reason='trunk-broken' mover=%q", b, wantTrunkMover)
	}
}

func TestOperatorBriefLargeStoreLatency(t *testing.T) {
	repo, head := initBriefGitRepo(t)
	if out, err := exec.Command("git", "-C", repo, "update-ref", "refs/tillr/green", head).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rulesDir := filepath.Join(repo, "config", "tillr", "watch")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	seedEmptyBriefStore(t, storePath)

	// Seed 500k+ historical events and historical runs directly via database/sql for fast setup.
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA synchronous = OFF; PRAGMA temp_store = MEMORY`); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	nowMS := now.UnixMilli()
	oldMS := now.Add(-24 * time.Hour).UnixMilli()

	sqlTx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ddls := []string{
		`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, updated_at INTEGER NOT NULL, seat TEXT NOT NULL DEFAULT '', express INTEGER NOT NULL DEFAULT 0, waiting_on TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, item_id TEXT, run_id TEXT)`,
		`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, lane_id TEXT, started_at INTEGER)`,
		`CREATE TABLE IF NOT EXISTS alert_episodes (alert_id TEXT PRIMARY KEY, rule_id TEXT NOT NULL, subject_key TEXT NOT NULL, episode_num INTEGER NOT NULL, state TEXT NOT NULL, severity TEXT NOT NULL, condition_fingerprint TEXT NOT NULL, opened_seq INTEGER NOT NULL, opened_at INTEGER NOT NULL, last_observed_seq INTEGER NOT NULL, last_observed_at INTEGER NOT NULL, observation_count INTEGER NOT NULL DEFAULT 1, occurrence_count INTEGER NOT NULL DEFAULT 1, tracking_item_id TEXT, bundle_json TEXT NOT NULL, variables_json TEXT NOT NULL DEFAULT '{}', settlement_state TEXT NOT NULL DEFAULT 'uninvestigated', escalated_to TEXT, escalation_rung INTEGER NOT NULL DEFAULT 0, quiet_wake_cause TEXT, triage_state TEXT NOT NULL DEFAULT 'untriaged')`,
	}
	for _, ddl := range ddls {
		if _, err := sqlTx.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}

	// Insert 500,000 historical events (mix of item.update, gate.verdict, land.landing, drain.heavy-progress)
	// in a single SQLite recursive CTE so setup does not spend seconds in per-row Go/SQLite round-trips.
	const histCount = 500000
	if _, err := sqlTx.Exec(`
		WITH RECURSIVE cnt(i) AS (
			SELECT 0
			UNION ALL
			SELECT i + 1 FROM cnt WHERE i < ?
		)
		INSERT INTO events(kind, ts, object_type, object_id, payload)
		SELECT
			CASE i % 4
				WHEN 0 THEN 'item.update'
				WHEN 1 THEN 'gate.verdict'
				WHEN 2 THEN 'land.landing'
				ELSE 'drain.heavy-progress'
			END,
			?,
			'item',
			'item-hist',
			CASE i % 4
				WHEN 0 THEN '{"state":"landed"}'
				WHEN 1 THEN '{"result":"fail","duration_ms":60000}'
				WHEN 2 THEN '{"result":"squash-conflict"}'
				ELSE '{"phase":"ended","outcome":"red"}'
			END
		FROM cnt`, histCount-1, oldMS); err != nil {
		t.Fatal(err)
	}

	// Insert 5,000 historical runs.
	if _, err := sqlTx.Exec(`
		WITH RECURSIVE cnt(i) AS (
			SELECT 0
			UNION ALL
			SELECT i + 1 FROM cnt WHERE i < 4999
		)
		INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
		SELECT 'run-' || i, 'item-hist', 'lane-1', 'test', 'finished', ?, ?
		FROM cnt`, oldMS, oldMS); err != nil {
		t.Fatal(err)
	}

	// Insert active blocked item with obstacle hold, active alert, and recent 1h events.
	if _, err := sqlTx.Exec(`INSERT INTO items(item_id, title, state, updated_at, seat, waiting_on) VALUES ('item-blocked-owner', 'blocked', 'in-queue', ?, 'build', '{"waiter":"owner","reason":"needs token"}')`, nowMS-30000); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlTx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-blocked-owner'`); err != nil {
		t.Fatal(err)
	}
	hold := obstacles.NewHold("item-blocked-owner", "run-blocked", "access", map[string]string{
		"MISSING":  "API token",
		"EVIDENCE": "401",
	}, nil, head, nil)
	holdPayload, _ := json.Marshal(hold)
	if _, err := sqlTx.Exec(`INSERT INTO events(kind, ts, object_type, object_id, payload) VALUES (?, ?, 'item', 'item-blocked-owner', ?)`, obstacles.HeldKind, nowMS-30000, string(holdPayload)); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlTx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state) VALUES ('al-large-1', 'drain-store-busy', 'store', 1, 'open', 'high', 'fp-l1', 1, ?, 1, ?, '{}', 'uninvestigated')`, nowMS-5000, nowMS-5000); err != nil {
		t.Fatal(err)
	}
	recentEvts := []struct {
		kind    string
		ts      int64
		payload string
	}{
		{"gate.verdict", nowMS - 120000, `{"result":"pass","duration_ms":180000}`},
		{"land.landing", nowMS - 60000, `{"result":"landed"}`},
		{"drain.heavy-progress", nowMS - 180000, `{"phase":"ended","outcome":"red"}`},
		{"drain.heavy-progress", nowMS - 60000, `{"phase":"ended","outcome":"green"}`},
	}
	for _, ev := range recentEvts {
		if _, err := sqlTx.Exec(`INSERT INTO events(kind, ts, object_type, payload) VALUES (?, ?, 'test', ?)`, ev.kind, ev.ts, ev.payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := sqlTx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	start := time.Now()
	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath, "--rules", rulesDir}, &stdout, &stderr)
	elapsed := time.Since(start)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("large store brief failed: code=%d elapsed=%s stderr=%q", code, elapsed, stderr.String())
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("large store brief took %s, want < 500ms", elapsed)
	}

	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !got.Loop.StoreHealthy {
		t.Fatalf("expected store_healthy=true, got %+v", got.Loop)
	}
	if got.EventHeadSeq < histCount {
		t.Fatalf("event_head_seq = %d, want >= %d", got.EventHeadSeq, histCount)
	}
	if got.WastedWork1H.RegateCount != 0 || got.WastedWork1H.SquashConflicts != 0 || got.WastedWork1H.GateMinutesPerLanding != 3.0 || got.WastedWork1H.TrunkRedMinutes != 2.0 {
		t.Fatalf("wasted_work_1h included historical events or miscalculated: %+v", got.WastedWork1H)
	}
	if len(got.AuthorityQueue.OwnerWaits) != 1 || got.AuthorityQueue.OwnerWaits[0].ID != "item-blocked-owner" {
		t.Fatalf("unexpected owner_waits: %+v", got.AuthorityQueue.OwnerWaits)
	}
	if len(got.Alerts.Escalated) != 1 || got.Alerts.Escalated[0].AlertID != "al-large-1" {
		t.Fatalf("unexpected alerts: %+v", got.Alerts)
	}
}

func TestOperatorBriefIdleWithReadyMinutes(t *testing.T) {
	t.Parallel()
	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(tillrDir, "state.db")
	rulesDir := t.TempDir()
	seedEmptyBriefStore(t, storePath)

	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		appendEvt := func(kind string, at time.Time) {
			if _, err := tx.Append(event.Event{
				Kind:       kind,
				ObjectType: "session",
				ObjectID:   ptrStr("sess-1"),
				At:         at,
				Payload:    []byte(`{"session_id":"sess-1","free_slots":1,"active_slots":1,"slot_limit":2}`),
			}); err != nil {
				t.Fatal(err)
			}
		}
		// Started 70m ago (10m before 1h cutoff), cleared 45m ago -> 15m inside window.
		appendEvt("drain.slot-idle", now.Add(-70*time.Minute))
		appendEvt("drain.slot-idle-cleared", now.Add(-45*time.Minute))
		// Re-entered 10m ago and still open -> +10m = 25m total.
		appendEvt("drain.slot-idle", now.Add(-10*time.Minute))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	telemetryDB, err := telemetry.Open(context.Background(), filepath.Join(tillrDir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Append(context.Background(), telemetryDB, []telemetry.Sample{{Kind: "drain.slot-idle", TSMillis: now.Add(-5 * time.Minute).UnixMilli(), Payload: `{"free_slots":1}`}}); err != nil {
		_ = telemetryDB.Close()
		t.Fatal(err)
	}
	if err := telemetryDB.Close(); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath, "--rules", rulesDir}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("brief failed: code=%d stderr=%q", code, stderr.String())
	}
	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.WastedWork1H.IdleWithReadyMinutes < 4.9 || got.WastedWork1H.IdleWithReadyMinutes > 5.2 {
		t.Fatalf("idle_with_ready_minutes = %v, want ~5.0 from telemetry.db", got.WastedWork1H.IdleWithReadyMinutes)
	}
}

func TestOperatorBriefMeasuresItemsWorktreeAndScratchBytes(t *testing.T) {
	t.Parallel()
	repo, _ := initBriefGitRepo(t)
	tillrDir := filepath.Join(repo, ".tillr")
	storePath := filepath.Join(tillrDir, "state.db")
	rulesDir := filepath.Join(repo, "config", "tillr", "watch")

	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	// Modern default lane root is .tillr/items (when .tillr/lanes does not exist).
	wtFile := filepath.Join(tillrDir, "items", "item-1", "worktree", "payload.bin")
	scFile := filepath.Join(tillrDir, "items", "item-1", "scratch", "run.log")
	if err := os.MkdirAll(filepath.Dir(wtFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(scFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wtFile, make([]byte, 1234), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scFile, make([]byte, 567), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runOperatorBrief([]string{"--json", "--root", repo, "--store", storePath, "--rules", rulesDir}, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("brief failed: code=%d stderr=%q", code, stderr.String())
	}
	var got operatorBrief
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Capacity.WorktreeBytes != 1234+567 {
		t.Fatalf("capacity.worktree_bytes = %d, want %d", got.Capacity.WorktreeBytes, 1234+567)
	}
}
