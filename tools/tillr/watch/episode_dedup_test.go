package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanOpenOrReuseUnit(t *testing.T) {
	r := Rule{
		ID:       "dedup-rule",
		When:     When{Pattern: PredicateMatch},
		Delivery: Delivery{Receiver: "foreground"},
	}
	newest := observation{Seq: 42, fingerprint: "fp-new"}
	sil := SilenceRecord{SilenceID: "sil-1", RuleID: "dedup-rule", VarsJSON: `{}`}
	silences := silenceEvalState{active: []SilenceRecord{sil}}

	t.Run("no prior opens episode 1", func(t *testing.T) {
		got := planOpenOrReuse(priorEpisodeSnapshot{}, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionNew || got.NextEpisodeNum != 1 || got.NextOccurrenceCount != 1 || got.NewState != "open" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("resolved uninvestigated reuses in place", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 1, State: "resolved",
			SettlementState: "uninvestigated", ResolvedReason: "condition-cleared",
			ResolvedSeq: 20, OccurrenceCount: 3,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionReuse || got.NextEpisodeNum != 1 || got.NextOccurrenceCount != 4 || got.NewState != "open" || got.ResetSettlement || !got.ClearAcked {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("resolved investigating resets settlement and clears acked", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 1, State: "resolved",
			SettlementState: "investigating", ResolvedReason: "condition-cleared",
			ResolvedSeq: 20, OccurrenceCount: 1,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionReuse || !got.ResetSettlement || !got.ClearAcked || got.NextOccurrenceCount != 2 {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("resolved investigated preserves investigation", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 1, State: "resolved",
			SettlementState: "investigated", ResolvedReason: "condition-cleared",
			ResolvedSeq: 20, OccurrenceCount: 2,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionReuse || got.ResetSettlement || got.NextOccurrenceCount != 3 {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("resolved settled opens episode_num + 1", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 2, State: "resolved",
			SettlementState: "settled", ResolvedReason: "condition-cleared",
			ResolvedSeq: 20, OccurrenceCount: 5,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionNew || got.NextEpisodeNum != 3 || got.NextOccurrenceCount != 1 {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("suppressive item-terminal skips at or before resolved_seq", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 1, State: "resolved",
			SettlementState: "uninvestigated", ResolvedReason: "item-landed",
			ResolvedSeq: 42, OccurrenceCount: 2,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionSkip {
			t.Fatalf("got %+v, want skip", got)
		}
	})

	t.Run("suppressive item-terminal opens new episode after resolved_seq", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 1, State: "resolved",
			SettlementState: "uninvestigated", ResolvedReason: "item-closed",
			ResolvedSeq: 41, OccurrenceCount: 2,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silenceEvalState{})
		if got.Action != openActionNew || got.NextEpisodeNum != 2 || got.NextOccurrenceCount != 1 {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("reuse with active silence transitions to silenced", func(t *testing.T) {
		prev := priorEpisodeSnapshot{
			Exists: true, AlertID: "alrt-1", EpisodeNum: 1, State: "resolved",
			SettlementState: "uninvestigated", ResolvedReason: "condition-cleared",
			ResolvedSeq: 20, OccurrenceCount: 2,
		}
		got := planOpenOrReuse(prev, r, newest, `{}`, silences)
		if got.Action != openActionReuse || got.NewState != "silenced" || got.Silence == nil || got.NextOccurrenceCount != 3 {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestEpisodeDedupTenOccurrencesAckResetAndSettleStore(t *testing.T) {
	register(t, "watch-test.fact")
	register(t, "watch-test.clear")
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	s := watchStore(t)
	seedItemsTable(t, s)
	watchSQL(t, s, `INSERT INTO items(item_id, state, event_seq) VALUES ('item-fix', 'in-queue', 0)`)

	r := Rule{
		ID:       "dedup-store",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact", "watch-test.clear"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour, ClearWhen: mustExpr(t, `event.kind == "watch-test.clear"`)},
		Delivery: Delivery{Receiver: "foreground"},
	}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	evaluateLifecycle(t, &e)

	// 1st firing.
	watchFact(t, s, now, `{"n":1}`)
	evaluateLifecycle(t, &e)

	var alertID string
	var openedSeq, openedAt int64
	lifecycleRead(t, s, `SELECT alert_id, opened_seq, opened_at FROM alert_episodes WHERE rule_id='dedup-store'`, &alertID, &openedSeq, &openedAt)

	// Link investigation + item on the alert so we verify preservation across reuse.
	if err := e.Investigate(ctx, alertID, "op", "intermittent slowness", "log seq 1"); err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	watchSQL(t, s, `UPDATE alert_episodes SET tracking_item_id='item-fix' WHERE alert_id=?`, alertID)
	watchSQL(t, s, `INSERT INTO alert_item_links(alert_id, item_id, relation, linked_at, linked_by, note, event_seq) VALUES (?, 'item-fix', 'filed', ?, 'op', 'linked', 1)`, alertID, now.UnixMilli())

	// Clear and re-fire 9 more times (total 10 occurrences).
	for i := 2; i <= 10; i++ {
		now = now.Add(time.Minute)
		watchFactKind(t, s, now, "watch-test.clear", `{}`)
		evaluateLifecycle(t, &e)

		now = now.Add(time.Minute)
		watchFact(t, s, now, `{}`)
		evaluateLifecycle(t, &e)
	}

	var count, epNum, occCount, obsCount int64
	var gotID, gotState, gotSettlement, gotInvBy, gotInvCause, gotTrack string
	var gotOpenedSeq, gotOpenedAt int64
	lifecycleRead(t, s, `SELECT COUNT(*) FROM alert_episodes WHERE rule_id='dedup-store'`, &count)
	if count != 1 {
		t.Fatalf("episode row count = %d, want 1", count)
	}
	lifecycleRead(t, s, `SELECT alert_id, episode_num, occurrence_count, observation_count, state, settlement_state, opened_seq, opened_at, COALESCE(investigated_by,''), COALESCE(investigation_cause,''), COALESCE(tracking_item_id,'') FROM alert_episodes WHERE rule_id='dedup-store'`,
		&gotID, &epNum, &occCount, &obsCount, &gotState, &gotSettlement, &gotOpenedSeq, &gotOpenedAt, &gotInvBy, &gotInvCause, &gotTrack)
	if gotID != alertID || epNum != 1 || occCount != 10 || obsCount != 10 || gotState != "open" {
		t.Fatalf("got id=%s ep=%d occ=%d obs=%d state=%s", gotID, epNum, occCount, obsCount, gotState)
	}
	if gotOpenedSeq != openedSeq || gotOpenedAt != openedAt {
		t.Fatalf("opened_seq/at changed: (%d,%d) != (%d,%d)", gotOpenedSeq, gotOpenedAt, openedSeq, openedAt)
	}
	if gotSettlement != "investigated" || gotInvBy != "op" || gotInvCause != "intermittent slowness" || gotTrack != "item-fix" {
		t.Fatalf("investigation/tracking not preserved: sst=%q by=%q cause=%q track=%q", gotSettlement, gotInvBy, gotInvCause, gotTrack)
	}

	// Verify event history: 1 opened, 9 resolved, 9 reopened with cause=recurred-after-clear and occurrence_count=2..10.
	var openedEvents, resolvedEvents, reopenedEvents int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id=? AND kind='watch.alert.opened'`, alertID).Scan(&openedEvents); err != nil {
			return err
		}
		if err := rd.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id=? AND kind='watch.alert.resolved'`, alertID).Scan(&resolvedEvents); err != nil {
			return err
		}
		rows, err := rd.Query(`SELECT payload FROM events WHERE object_id=? AND kind='watch.alert.reopened' ORDER BY seq`, alertID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				return err
			}
			reopenedEvents++
			if body["cause"] != "recurred-after-clear" {
				t.Fatalf("reopened event cause = %v, want recurred-after-clear", body["cause"])
			}
			wantOcc := float64(reopenedEvents + 1)
			if body["occurrence_count"] != wantOcc {
				t.Fatalf("reopened event occurrence_count = %v, want %v", body["occurrence_count"], wantOcc)
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if openedEvents != 1 || resolvedEvents != 9 || reopenedEvents != 9 {
		t.Fatalf("events opened=%d resolved=%d reopened=%d, want 1/9/9", openedEvents, resolvedEvents, reopenedEvents)
	}

	// Ack -> clear -> re-fire resets investigating to uninvestigated and clears acked_*.
	e2 := Evaluator{Store: s, Rules: []Rule{Rule{
		ID:       "dedup-ack",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact", "watch-test.clear"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour, ClearWhen: mustExpr(t, `event.kind == "watch-test.clear"`)},
		Delivery: Delivery{Receiver: "foreground"},
	}}, Clock: func() time.Time { return now }}
	evaluateLifecycle(t, &e2)
	now = now.Add(time.Minute)
	watchFact(t, s, now, `{}`)
	evaluateLifecycle(t, &e2)
	var ackID string
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE rule_id='dedup-ack'`, &ackID)
	ackNote := "acking once"
	if err := e2.Ack(ctx, ackID, "op", &ackNote); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	now = now.Add(time.Minute)
	watchFactKind(t, s, now, "watch-test.clear", `{}`)
	evaluateLifecycle(t, &e2)
	now = now.Add(time.Minute)
	watchFact(t, s, now, `{}`)
	evaluateLifecycle(t, &e2)
	var ackState, ackSst string
	var ackBy sql.NullString
	var ackSeq sql.NullInt64
	var ackOcc int64
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, acked_by, acked_seq, occurrence_count FROM alert_episodes WHERE alert_id=?`, ackID).
			Scan(&ackState, &ackSst, &ackBy, &ackSeq, &ackOcc)
	}); err != nil {
		t.Fatal(err)
	}
	if ackState != "open" || ackSst != "uninvestigated" || ackBy.Valid || ackSeq.Valid || ackOcc != 2 {
		t.Fatalf("ack reset failed: state=%s sst=%s ackBy=%v ackSeq=%v occ=%d", ackState, ackSst, ackBy, ackSeq, ackOcc)
	}

	// Settling then clearing & re-firing opens episode_num + 1.
	if err := e.Settle(ctx, alertID, SettleOptions{By: "op", Outcome: "fix-fault", ItemID: "item-fix"}); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	now = now.Add(time.Minute)
	watchFactKind(t, s, now, "watch-test.clear", `{}`)
	evaluateLifecycle(t, &e)
	now = now.Add(time.Minute)
	watchFact(t, s, now, `{}`)
	evaluateLifecycle(t, &e)

	var totalRows, ep2Num, ep2Occ int64
	var ep2ID string
	lifecycleRead(t, s, `SELECT COUNT(*) FROM alert_episodes WHERE rule_id='dedup-store'`, &totalRows)
	lifecycleRead(t, s, `SELECT alert_id, episode_num, occurrence_count FROM alert_episodes WHERE rule_id='dedup-store' ORDER BY episode_num DESC LIMIT 1`, &ep2ID, &ep2Num, &ep2Occ)
	if totalRows != 2 || ep2ID == alertID || ep2Num != 2 || ep2Occ != 1 {
		t.Fatalf("settled->refire got total=%d ep2ID=%s ep2Num=%d ep2Occ=%d", totalRows, ep2ID, ep2Num, ep2Occ)
	}
}

func TestEpisodeDedupMemoryStateParity(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	src := &memoryObservationSource{}
	r := Rule{
		ID:       "mem-dedup",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"test.fire", "test.clear"}},
		When: When{
			Pattern:   PredicateMatch,
			GroupBy:   "global",
			Threshold: 1,
			Window:    time.Hour,
			ClearWhen: mustExpr(t, `event.kind == "test.clear"`),
		},
		Delivery: Delivery{Receiver: "foreground"},
	}
	e := Evaluator{Source: src, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatalf("initial EvaluateRules: %v", err)
	}
	push := func(kind string) {
		src.append(kind, now, map[string]any{})
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatalf("EvaluateRules: %v", err)
		}
	}

	push("test.fire")
	if len(e.mem.episodes) != 1 {
		t.Fatalf("episodes = %d, want 1", len(e.mem.episodes))
	}
	firstID := e.mem.episodes[0].alertID
	for i := 2; i <= 10; i++ {
		now = now.Add(time.Minute)
		push("test.clear")
		now = now.Add(time.Minute)
		push("test.fire")
	}
	if len(e.mem.episodes) != 1 {
		t.Fatalf("episodes = %d, want 1", len(e.mem.episodes))
	}
	ep := e.mem.episodes[0]
	if ep.alertID != firstID || ep.episodeNum != 1 || ep.occurrenceCount != 10 || ep.state != "open" {
		t.Fatalf("mem episode = %+v", ep)
	}

	// Ack -> clear -> re-fire resets investigating to uninvestigated and clears acked_*.
	memAckNote := "ack once"
	if err := e.Ack(ctx, firstID, "op", &memAckNote); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	now = now.Add(time.Minute)
	push("test.clear")
	now = now.Add(time.Minute)
	push("test.fire")
	if ep.settlementState != "uninvestigated" || ep.ackedBy.Valid || ep.occurrenceCount != 11 {
		t.Fatalf("mem ack reset failed: sst=%s ackBy=%v occ=%d", ep.settlementState, ep.ackedBy, ep.occurrenceCount)
	}

	// Investigate + Settle -> clear -> re-fire opens episode 2.
	if err := e.Investigate(ctx, firstID, "op", "cause", "ev"); err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	if err := e.Settle(ctx, firstID, SettleOptions{By: "op", Outcome: OutcomeExternalFix, Ref: "pr#1", Reason: "fixed"}); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	now = now.Add(time.Minute)
	push("test.clear")
	now = now.Add(time.Minute)
	push("test.fire")
	if len(e.mem.episodes) != 2 || e.mem.episodes[1].episodeNum != 2 || e.mem.episodes[1].occurrenceCount != 1 {
		t.Fatalf("mem settled->refire episodes = %d", len(e.mem.episodes))
	}
}

func TestPreMigrationReadOnlyAndHistoricalDuplicates(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)

	// 1. Pre-migration standalone state missing occurrence_count must degrade cleanly on read-only status & ReadAlertEpisodes.
	statePath := filepath.Join(t.TempDir(), "legacy.db")
	st, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		if _, err := tx.Exec(`DROP TABLE alert_episodes`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE alert_episodes (
			alert_id TEXT PRIMARY KEY,
			rule_id TEXT NOT NULL,
			subject_key TEXT NOT NULL,
			episode_num INTEGER NOT NULL,
			state TEXT NOT NULL,
			severity TEXT NOT NULL,
			condition_fingerprint TEXT NOT NULL,
			opened_seq INTEGER NOT NULL,
			opened_at INTEGER NOT NULL,
			last_observed_seq INTEGER NOT NULL,
			last_observed_at INTEGER NOT NULL,
			observation_count INTEGER NOT NULL DEFAULT 1,
			acked_by TEXT,
			acked_note TEXT,
			acked_at INTEGER,
			silence_until_ms INTEGER,
			silence_on_fingerprint TEXT,
			resolved_seq INTEGER,
			resolved_at INTEGER,
			resolved_reason TEXT,
			bundle_json TEXT NOT NULL
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, bundle_json)
			VALUES ('alrt-pre', 'r1', 's1', 1, 'open', 'warning', 'fp', 1, ?, 1, ?, 1, '{}')`, now.UnixMilli(), now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	ro, err := OpenSQLiteStateReadOnly(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	eRO := Evaluator{State: ro, Source: &memoryObservationSource{}, Clock: func() time.Time { return now }}
	status, err := eRO.ReadStatusWithOptions(ctx, nil, StatusOptions{})
	if err != nil {
		t.Fatalf("ReadStatusWithOptions on pre-migration store: %v", err)
	}
	if len(status.Alerts) != 1 || status.Alerts[0].OccurrenceCount != 1 {
		t.Fatalf("alerts = %+v", status.Alerts)
	}
	var ledger AlertLedger
	if err := ro.ReadState(ctx, func(rd StateReader) error {
		var err error
		ledger, err = ReadAlertEpisodes(rd, AlertFilter{})
		return err
	}); err != nil {
		t.Fatalf("ReadAlertEpisodes on pre-migration store: %v", err)
	}
	if len(ledger.Episodes) != 1 || ledger.Episodes[0].OccurrenceCount != 1 {
		t.Fatalf("ledger = %+v", ledger.Episodes)
	}

	// 2. Pre-upgrade duplicate unsettled rows are retained without deletion and surfaced via historical_duplicates.
	s := watchStore(t)
	watchSQL(t, s, `INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, resolved_seq, resolved_at, resolved_reason, bundle_json, settlement_state)
		VALUES
		('alrt-dup-1', 'r-dup', 'k-dup', 1, 'resolved', 'warning', 'fp1', 1, 1000, 1, 1000, 2, 2000, 'condition-cleared', '{}', 'uninvestigated'),
		('alrt-dup-2', 'r-dup', 'k-dup', 2, 'resolved', 'warning', 'fp2', 3, 3000, 3, 3000, 4, 4000, 'condition-cleared', '{}', 'uninvestigated'),
		('alrt-dup-3', 'r-dup', 'k-dup', 3, 'open', 'warning', 'fp3', 5, 5000, 5, 5000, NULL, NULL, NULL, '{}', 'uninvestigated')`)
	e := Evaluator{Store: s, Clock: func() time.Time { return now }}
	unsettledStatus, err := e.ReadStatusWithOptions(ctx, nil, StatusOptions{OnlyUnsettled: true})
	if err != nil {
		t.Fatalf("ReadStatusWithOptions OnlyUnsettled: %v", err)
	}
	if unsettledStatus.Summary.HistoricalDuplicates != 2 {
		t.Fatalf("HistoricalDuplicates = %d, want 2", unsettledStatus.Summary.HistoricalDuplicates)
	}
	if len(unsettledStatus.Alerts) != 1 || unsettledStatus.Alerts[0].ID != "alrt-dup-3" || unsettledStatus.Alerts[0].HistoricalDuplicates != 2 {
		t.Fatalf("unsettled alerts = %+v", unsettledStatus.Alerts)
	}
	// All 3 rows remain in alert_episodes without deletion.
	var totalDupRows int
	lifecycleRead(t, s, `SELECT COUNT(*) FROM alert_episodes WHERE rule_id='r-dup'`, &totalDupRows)
	if totalDupRows != 3 {
		t.Fatalf("totalDupRows = %d, want 3", totalDupRows)
	}
}
