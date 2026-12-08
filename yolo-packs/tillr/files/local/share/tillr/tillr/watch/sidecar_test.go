package watch

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSidecarOneTimeIdempotentMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := "alrt-legacy-1"
		seq, err := tx.Append(event.Event{
			At:         time.UnixMilli(now),
			Kind:       openedKind,
			ObjectType: "alert",
			ObjectID:   &id,
			Payload:    []byte(`{"alert_id":"alrt-legacy-1","rule_id":"r1","subject_key":"s1"}`),
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json)
			VALUES ('alrt-legacy-1', 'r1', 's1', 1, 'open', 'warning', 'fp-1', ?, ?, ?, ?, '{}')`,
			seq, now, seq, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO foreground_delivery(owner_handle, seen_seq, shown_seq) VALUES ('foreground', ?, ?)`, seq, seq); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO watch_rule_overrides(rule_id, rule_toml, set_by, set_at) VALUES ('r1', 'id = "r1"', 'op', ?)`, now); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if HasSidecar(storePath) {
		t.Fatal("watch.db should not exist before OpenSidecar")
	}
	if err := WithSidecarReadOnly(ctx, storePath, func(st *SQLiteState, _ *store.Store) error {
		return st.ReadState(ctx, func(rd StateReader) error {
			var count int
			if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE alert_id='alrt-legacy-1'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("read-only legacy fallback: count=%d err=%v", count, err)
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if HasSidecar(storePath) {
		t.Fatal("WithSidecarReadOnly must not create watch.db")
	}

	if err := os.Chmod(storePath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(storePath, 0o600) })

	st1, rs1, err := OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatalf("first OpenSidecar: %v", err)
	}
	if err := st1.ReadState(ctx, func(rd StateReader) error {
		var episodes, cursors, overrides, events int
		_ = rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE alert_id='alrt-legacy-1'`).Scan(&episodes)
		_ = rd.QueryRow(`SELECT COUNT(*) FROM delivery_cursors WHERE owner_handle='foreground'`).Scan(&cursors)
		_ = rd.QueryRow(`SELECT COUNT(*) FROM watch_rule_overrides WHERE rule_id='r1'`).Scan(&overrides)
		_ = rd.QueryRow(`SELECT COUNT(*) FROM watch_events WHERE object_id='alrt-legacy-1'`).Scan(&events)
		if episodes != 1 || cursors != 1 || overrides != 1 || events != 1 {
			t.Fatalf("migrated counts: episodes=%d cursors=%d overrides=%d events=%d", episodes, cursors, overrides, events)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = st1.Close()
	_ = rs1.Close()

	// Second OpenSidecar is idempotent.
	st2, rs2, err := OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatalf("second OpenSidecar: %v", err)
	}
	defer st2.Close()
	defer rs2.Close()
	if err := st2.ReadState(ctx, func(rd StateReader) error {
		var episodes int
		if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes`).Scan(&episodes); err != nil || episodes != 1 {
			t.Fatalf("idempotent migration: episodes=%d err=%v", episodes, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoreReaderStorePath(t *testing.T) {
	var nilReader *store.Reader
	if got := nilReader.StorePath(); got != "" {
		t.Fatalf("nil Reader.StorePath() = %q, want empty", got)
	}

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if got := rd.StorePath(); got != s.Path() {
			t.Fatalf("ReadTx Reader.StorePath() = %q, want %q", got, s.Path())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if got := tx.Reader().StorePath(); got != s.Path() {
			t.Fatalf("WriteTx Tx.Reader().StorePath() = %q, want %q", got, s.Path())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSidecarOpenReadOnlyAndReadSidecarOrStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().UnixMilli()
	storeRule := `
[[rule]]
id = "r-store"
severity = "warning"
[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
[rule.guidance]
summary = "test"
check = ["true"]
do = ["true"]
[rule.reads]
events = ["drain.refusal"]
[rule.when]
group_by = "global"
match = 'event.kind == "drain.refusal"'
pattern = "count_in_window"
threshold = 1
window = "60s"
`
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json)
			VALUES ('alrt-ro-1', 'r-store', 's1', 1, 'open', 'warning', 'fp-ro', 1, ?, 1, ?, '{}')`, now, now); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO watch_rule_overrides(rule_id, rule_toml, set_by, set_at) VALUES ('r-store', ?, 'op', ?)`, storeRule, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Before watch.db exists: OpenSidecarReadOnly reads legacy rows in memory without creating watch.db.
	roMem, rsMem, err := OpenSidecarReadOnly(ctx, storePath)
	if err != nil {
		t.Fatalf("OpenSidecarReadOnly without watch.db: %v", err)
	}
	if HasSidecar(storePath) {
		t.Fatal("OpenSidecarReadOnly must not create watch.db")
	}
	if err := roMem.ReadState(ctx, func(rd StateReader) error {
		var count int
		if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE alert_id='alrt-ro-1'`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("in-memory legacy alert_episodes count=%d err=%v", count, err)
		}
		rules, err := ReadStoredRules(rd)
		if err != nil || len(rules) != 1 || rules[0].ID != "r-store" {
			t.Fatalf("ReadStoredRules from OpenSidecarReadOnly: rules=%+v err=%v", rules, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = roMem.Close()
	_ = rsMem.Close()

	// ReadSidecarOrStore without watch.db uses fallback.
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		usedFallback := false
		if err := ReadSidecarOrStore(ctx, storePath, rd, func(q StateQuerier) error {
			usedFallback = true
			var count int
			if err := q.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE alert_id='alrt-ro-1'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("fallback count=%d err=%v", count, err)
			}
			return nil
		}); err != nil {
			return err
		}
		if !usedFallback {
			t.Fatal("expected ReadSidecarOrStore to use fallback when watch.db is absent")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Create watch.db and add a sidecar-only alert + store-mode override.
	st, rs, err := OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json)
			VALUES ('alrt-sc-2', 'r-store', 's2', 1, 'open', 'warning', 'fp-sc', 2, ?, 2, ?, '{}')`, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	_ = rs.Close()

	// OpenSidecarReadOnly with watch.db sees sidecar rows.
	roDisk, rsDisk, err := OpenSidecarReadOnly(ctx, storePath)
	if err != nil {
		t.Fatalf("OpenSidecarReadOnly with watch.db: %v", err)
	}
	if err := roDisk.ReadState(ctx, func(rd StateReader) error {
		var count int
		if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE alert_id='alrt-sc-2'`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("sidecar alert_episodes count=%d err=%v", count, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = roDisk.Close()
	_ = rsDisk.Close()

	// ReadSidecarOrStore with watch.db reads watch.db with sidecar=true (so store-mode rules parse without [rule.source]).
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return ReadSidecarOrStore(ctx, storePath, rd, func(q StateQuerier) error {
			var count int
			if err := q.QueryRow(`SELECT COUNT(*) FROM alert_episodes WHERE alert_id='alrt-sc-2'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("ReadSidecarOrStore sidecar count=%d err=%v", count, err)
			}
			rules, err := ReadStoredRules(q)
			if err != nil || len(rules) != 1 || rules[0].ID != "r-store" {
				t.Fatalf("ReadStoredRules via ReadSidecarOrStore: rules=%+v err=%v", rules, err)
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
}

func TestSidecarCrossDBAlertAndQuietReads(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Millisecond)
	nowMs := now.UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			seat TEXT NOT NULL DEFAULT '',
			waiting_on TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0,
			event_seq INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-fix-1', 'Fix item', 'in-queue', ?, 1)`, nowMs)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	st, rs, err := OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	defer rs.Close()

	if err := st.WriteState(ctx, func(tx StateWriter) error {
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, tracking_item_id)
			VALUES ('alrt-cross-1', 'r-cross', 's1', 1, 'open', 'warning', 'fp-cross', 1, ?, 1, ?, '{}', 'item-fix-1')`, nowMs, nowMs); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO alert_item_links(alert_id, item_id, relation, linked_by, linked_at, event_seq) VALUES ('alrt-cross-1', 'item-fix-1', 'fix', 'op', ?, 1)`, nowMs)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadState(ctx, func(watchRD StateReader) error {
		return rs.ReadTx(ctx, func(itemRD *store.Reader) error {
			ledger, err := ReadAlertEpisodesAcross(watchRD, itemRD, AlertFilter{})
			if err != nil {
				t.Fatalf("ReadAlertEpisodesAcross: %v", err)
			}
			if len(ledger.Episodes) != 1 || ledger.Episodes[0].AlertID != "alrt-cross-1" || !ledger.Episodes[0].QuietActive {
				t.Fatalf("ReadAlertEpisodesAcross got %+v", ledger.Episodes)
			}

			detail, err := ReadAlertEpisodeAcross(watchRD, itemRD, "alrt-cross-1")
			if err != nil {
				t.Fatalf("ReadAlertEpisodeAcross: %v", err)
			}
			if !detail.Found || !detail.Episode.QuietActive || len(detail.Episode.LinkedItems) != 1 {
				t.Fatalf("ReadAlertEpisodeAcross got %+v", detail)
			}

			quiet, err := AlertQuietActiveAcross(watchRD, itemRD, QuietEpisode{
				AlertID: "alrt-cross-1",
				State:   "open",
			}, "item-fix-1", now.Add(time.Minute), QuietConfig{})
			if err != nil || !quiet {
				t.Fatalf("AlertQuietActiveAcross = %v, err = %v; want true, nil", quiet, err)
			}

			// Without items table (watchRD alone), quiet is false.
			quietNoItems, err := AlertQuietActiveAcross(watchRD, watchRD, QuietEpisode{
				AlertID: "alrt-cross-1",
				State:   "open",
			}, "item-fix-1", now.Add(time.Minute), QuietConfig{})
			if err != nil || quietNoItems {
				t.Fatalf("AlertQuietActiveAcross without items = %v, err = %v; want false, nil", quietNoItems, err)
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenSQLiteStateReadOnlyWALWithoutSHM(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "watch.db")

	// Write a row in WAL mode with wal_autocheckpoint=0 so the row lives in -wal,
	// then remove -shm so OpenSQLiteStateReadOnly exercises the WAL-without-SHM copy path.
	st, err := OpenSQLiteState(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode = WAL; PRAGMA wal_autocheckpoint = 0; INSERT INTO watch_meta(key, value) VALUES ('wal_only', 'yes');`); err != nil {
		t.Fatal(err)
	}
	// Copy main + -wal to a separate dir without -shm before closing db.
	snapDir := t.TempDir()
	snapPath := filepath.Join(snapDir, "watch.db")
	mainBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath, mainBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	walBytes, err := os.ReadFile(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath+"-wal", walBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	ro, err := OpenSQLiteStateReadOnly(ctx, snapPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStateReadOnly WAL-without-SHM: %v", err)
	}
	if err := ro.ReadState(ctx, func(rd StateReader) error {
		var val string
		if err := rd.QueryRow(`SELECT value FROM watch_meta WHERE key = 'wal_only'`).Scan(&val); err != nil || val != "yes" {
			t.Fatalf("WAL-only row: val=%q err=%v", val, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = ro.Close()

	// Error path: if -wal exists without -shm and cannot be read (e.g. it is a directory),
	// OpenSQLiteStateReadOnly must fail instead of silently serving stale main DB data.
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, "watch.db")
	if err := os.WriteFile(badPath, mainBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(badPath+"-wal", 0o700); err != nil {
		t.Fatal(err)
	}
	if roBad, err := OpenSQLiteStateReadOnly(ctx, badPath); err == nil {
		_ = roBad.Close()
		t.Fatal("expected OpenSQLiteStateReadOnly to fail when -wal cannot be read")
	}
}

func TestSidecarEvaluatorAndRuleStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	_ = s.Close()

	st, rs, err := OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	defer rs.Close()

	// RuleStore add/tune/reset in sidecar mode (Store != nil && State != nil).
	ruleStore := RuleStore{
		Store: rs,
		State: st,
		Clock: func() time.Time { return now },
	}
	storeRuleDoc := []byte(`
[[rule]]
id = "sidecar-override"
severity = "warning"
[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
[rule.guidance]
summary = "test"
check = ["true"]
do = ["true"]
[rule.reads]
events = ["drain.refusal"]
[rule.when]
group_by = "global"
match = 'event.kind == "drain.refusal"'
pattern = "count_in_window"
threshold = 1
window = "60s"
`)
	if err := ruleStore.Add(ctx, "cli", storeRuleDoc, "op"); err != nil {
		t.Fatalf("RuleStore.Add: %v", err)
	}
	if err := ruleStore.Tune(ctx, "sidecar-override", []string{`severity="high"`}, "op"); err != nil {
		t.Fatalf("RuleStore.Tune: %v", err)
	}
	if err := ruleStore.Reset(ctx, "sidecar-override", "op"); err != nil {
		t.Fatalf("RuleStore.Reset: %v", err)
	}

	// Sidecar Evaluator with an out-of-scope git_refs rule (which would fail requireRoot if not filtered)
	// and an in-scope escalation rule.
	outOfScopeRules, err := LoadRuleDocument("test", []byte(`
[[rule]]
id = "other-charter-git"
severity = "warning"
scope = "charter:other"
[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
[rule.guidance]
summary = "test"
check = ["true"]
do = ["true"]
[rule.reads]
events = ["drain.refusal"]
projections = ["git_refs"]
[rule.when]
group_by = "global"
match = 'event.kind == "drain.refusal"'
pattern = "count_in_window"
threshold = 1
window = "60s"
`))
	if err != nil {
		t.Fatal(err)
	}
	inScopeRule := testLoopFaultRule(t)
	inScopeRule.Reads = Reads{Events: []string{"drain.refusal"}}
	inScopeRule.When.Match = mustExpr(t, `event.kind == "drain.refusal"`)
	rules := []Rule{inScopeRule, outOfScopeRules[0]}

	var noticeCount int
	var readDuringNotifyErr error
	eval := &Evaluator{
		Store:         rs,
		State:         st,
		Rules:         rules,
		Clock:         func() time.Time { return now },
		OwnerAttached: func(string) bool { return false },
		OwnerNotifier: func(_ context.Context, _ notify.OwnerEscalationNotice) error {
			noticeCount++
			// Verify WriteState lock is released before OwnerNotifier runs.
			readDuringNotifyErr = st.ReadState(ctx, func(rd StateReader) error {
				var c int
				return rd.QueryRow(`SELECT COUNT(*) FROM alert_escalations`).Scan(&c)
			})
			return nil
		},
	}

	// Baseline pass before fault event.
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatalf("EvaluateRules baseline: %v", err)
	}

	// Append a fault event to state.db, then make state.db read-only on disk before evaluating.
	wStore, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := wStore.WriteTx(ctx, func(tx *store.Tx) error {
		id := "loop"
		_, err := tx.Append(event.Event{
			At:         now,
			Kind:       "drain.refusal",
			ObjectType: "drain",
			ObjectID:   &id,
			Payload:    []byte(`{"reason":"panic"}`),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = wStore.Close()

	if err := os.Chmod(storePath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(storePath, 0o600) })

	results, err := eval.EvaluateRules(ctx)
	if err != nil {
		t.Fatalf("EvaluateRules with read-only state.db: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}

	// Advance past Rung 3 escalation threshold to exercise post-commit OwnerNotifier dispatch.
	now = now.Add(20 * time.Minute)
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatalf("EvaluateRules rung 3: %v", err)
	}
	if noticeCount == 0 {
		t.Fatal("expected OwnerNotifier to be called at Rung 3")
	}
	if readDuringNotifyErr != nil {
		t.Fatalf("ReadState inside OwnerNotifier failed (lock held?): %v", readDuringNotifyErr)
	}

	// CheckRules and ReadStatusWithOptions in sidecar mode.
	if err := eval.CheckRules(ctx); err != nil {
		t.Fatalf("CheckRules: %v", err)
	}
	status, err := eval.ReadStatusWithOptions(ctx, nil, StatusOptions{})
	if err != nil || len(status.Rules) != 2 {
		t.Fatalf("ReadStatusWithOptions: status=%+v err=%v", status, err)
	}
}

func TestSidecarPlanEscalationsReadsLoopEventsFromStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	appendEscalationEvent(t, s, "drain.build-started", "drain", "loop", map[string]any{}, now)
	appendEscalationEvent(t, s, "drain.loop-ended", "drain", "loop", map[string]any{}, now.Add(time.Second))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	st, rs, err := OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	defer rs.Close()

	if err := st.WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, escalation_rung)
			VALUES ('alrt-fixer-1', 'drain-trunk-fixer-filed', 'item-fixer-1', 1, 'open', 'warning', 'fp-1', 1, ?, 1, ?, '{}', 0)`,
			now.UnixMilli(), now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	eval := Evaluator{
		Store: rs,
		State: st,
		Clock: func() time.Time { return now.Add(2 * time.Second) },
	}
	rules := []Rule{{
		ID:       "drain-trunk-fixer-filed",
		Enabled:  true,
		Severity: "warning",
		Delivery: Delivery{Remediation: "escalate", Receiver: "operator-session"},
	}}

	var transitions []escalationTransition
	if err := st.ReadState(ctx, func(rd StateReader) error {
		var err error
		transitions, err = eval.planEscalations(rd, rules, now.Add(2*time.Second))
		return err
	}); err != nil {
		t.Fatalf("planEscalations: %v", err)
	}
	if len(transitions) != 1 {
		t.Fatalf("expected 1 escalation transition, got %d", len(transitions))
	}
	if transitions[0].TargetRung != 2 || transitions[0].Reason != "loop-unhealthy" {
		t.Fatalf("expected TargetRung=2 Reason=loop-unhealthy, got %+v", transitions[0])
	}
}
