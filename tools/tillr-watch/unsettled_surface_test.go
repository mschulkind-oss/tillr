package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr/record"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchStatusUnsettledAndSilenceLines(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()
	openedAt := time.Now().UTC().Add(-14 * time.Minute)
	untilAt := time.Now().UTC().Add(2 * time.Hour)

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, variables_json,
			settlement_state, silence_id, silence_until_ms
		) VALUES
			('alrt-open', 'refusals', 'item-a', 1, 'open', 'warning', 'fp1', 1, ?, 1, ?, '{}', '{"item_id":"item-a"}', 'uninvestigated', NULL, NULL),
			('alrt-res-unsettled', 'refusals', 'item-b', 1, 'resolved', 'warning', 'fp2', 2, ?, 2, ?, '{}', '{"item_id":"item-b"}', 'investigated', NULL, NULL),
			('alrt-silenced', 'refusals', 'item-c', 1, 'silenced', 'warning', 'fp3', 3, ?, 3, ?, '{}', '{"item_id":"item-c"}', 'settled', 'sil-1', ?)`,
			openedAt.UnixMilli(), openedAt.UnixMilli(),
			openedAt.UnixMilli(), openedAt.UnixMilli(),
			openedAt.UnixMilli(), openedAt.UnixMilli(), untilAt.UnixMilli(),
		); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO watch_silences(
			silence_id, rule_id, vars_json, tracking_item_id, created_by, created_at,
			reason, investigation_cause, investigation_evidence, silence_until_ms
		) VALUES ('sil-1', 'refusals', '{"item_id":"item-c"}', 'item-fix', 'operator-session', ?, 'known flake', 'cause', 'ev', ?)`,
			openedAt.UnixMilli(), untilAt.UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status: code=%d stderr=%q", code, &stderr)
	}
	text := out.String()
	if !strings.HasPrefix(text, "summary unsettled=2 live_unsettled=1 historical_unsettled=1 (uninvestigated=1 investigating=0 investigated=1) settled=1 active_silences=1\n") {
		t.Fatalf("missing summary header:\n%s", text)
	}
	if !strings.Contains(text, `alert alrt-open `) || !strings.Contains(text, `settlement=uninvestigated unsettled_for=`) {
		t.Fatalf("missing open unsettled alert:\n%s", text)
	}
	if !strings.Contains(text, `silence sil-1 rule=refusals vars={"item_id":"item-c"} item="item-fix" by="operator-session" until=`) || !strings.Contains(text, ` matched_alerts=1`) {
		t.Fatalf("missing active silence line:\n%s", text)
	}

	out.Reset()
	if code := run(ctx, []string{"status", "--unsettled", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status --unsettled: code=%d stderr=%q", code, &stderr)
	}
	unsettledText := out.String()
	if !strings.HasPrefix(unsettledText, "summary unsettled=2 live_unsettled=1 historical_unsettled=1 (uninvestigated=1 investigating=0 investigated=1) settled=1 active_silences=1\n") {
		t.Fatalf("missing summary header on --unsettled:\n%s", unsettledText)
	}
	if !strings.Contains(unsettledText, "alert alrt-open ") || strings.Contains(unsettledText, "alert alrt-res-unsettled ") {
		t.Fatalf("--unsettled must list live alerts only:\n%s", unsettledText)
	}
	if !strings.Contains(unsettledText, "1 historical unsettled alert(s) hidden (resolved); add --include-resolved") {
		t.Fatalf("--unsettled must end with the historical footer:\n%s", unsettledText)
	}

	out.Reset()
	if code := run(ctx, []string{"status", "--unsettled", "--include-resolved", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status --unsettled --include-resolved: code=%d stderr=%q", code, &stderr)
	}
	if text := out.String(); !strings.Contains(text, "alert alrt-open ") || !strings.Contains(text, "alert alrt-res-unsettled ") || strings.Contains(text, "hidden (resolved)") {
		t.Fatalf("--include-resolved must list resolved unsettled alerts without the footer:\n%s", text)
	}
	if strings.Contains(unsettledText, "alert alrt-silenced ") || strings.Contains(unsettledText, "rule refusals") {
		t.Fatalf("--unsettled should omit settled alerts and rule lines:\n%s", unsettledText)
	}

	out.Reset()
	if code := run(ctx, []string{"status", "--unsettled", "--include-resolved", "--json", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status --unsettled --json: code=%d stderr=%q", code, &stderr)
	}
	var report struct {
		Summary struct {
			Unsettled      int `json:"unsettled"`
			Settled        int `json:"settled"`
			ActiveSilences int `json:"active_silences"`
		} `json:"summary"`
		Alerts []struct {
			ID         string `json:"alert_id"`
			State      string `json:"state"`
			Settlement string `json:"settlement"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, &out)
	}
	if report.Summary.Unsettled != 2 || report.Summary.Settled != 1 || report.Summary.ActiveSilences != 1 || len(report.Alerts) != 2 {
		t.Fatalf("unexpected --unsettled --json report: %+v", report)
	}
}

func TestWatchWaitUnsettledReminderAndFooter(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	// Load rule baseline and fire one alert.
	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 {
		t.Fatalf("baseline eval: %d %s", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	// First wait delivers the opening notice with all 4 command templates.
	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("first wait: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	first := out.String()
	var through int64
	if _, err := fmt.Sscanf(first, "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected TILLR_WATCH_NOTICE: %s", first)
	}
	for _, want := range []string{"  ack: ", "  investigate: ", "  settle: ", "  silence: "} {
		if !strings.Contains(first, want) {
			t.Fatalf("notice footer missing %q:\n%s", want, first)
		}
	}

	// Confirm seen_seq at t+5m: before 15m remind_after, wait times out quietly.
	clockNow = now.Add(5 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "TILLR_WATCH_NOTICE") {
		t.Fatalf("wait at 5m should time out quietly: code=%d out=%q err=%q", code, &out, &stderr)
	}

	// At t+16m: seen_seq alone does not suppress the UNSETTLED reminder.
	clockNow = now.Add(16 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("wait at 16m should emit reminder: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	remOut := out.String()
	if !strings.Contains(remOut, "TILLR_WATCH_UNSETTLED 1 unsettled reminder(s)") ||
		!strings.Contains(remOut, "UNSETTLED [alert ") ||
		!strings.Contains(remOut, "settlement=uninvestigated") ||
		!strings.Contains(remOut, "  silence: ") {
		t.Fatalf("unexpected reminder output:\n%s", remOut)
	}

	// Immediately at t+17m: MarkReminded suppresses tight-loop repeats.
	clockNow = now.Add(17 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || strings.Contains(out.String(), "UNSETTLED") {
		t.Fatalf("wait at 17m should not repeat reminder: code=%d out=%q err=%q", code, &out, &stderr)
	}

	// Mark settled; at t+40m no reminder fires.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state='settled'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clockNow = now.Add(40 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || strings.Contains(out.String(), "UNSETTLED") {
		t.Fatalf("settled alert must not remind: code=%d out=%q err=%q", code, &out, &stderr)
	}
}

func TestWatchStatusReopenedShowsOpenedAndUnsettledAt(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	openedAt := now.Add(-5 * time.Hour)
	reopenedAt := now.Add(-10 * time.Minute)

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
			opened_seq, opened_at, unsettled_at, last_observed_seq, last_observed_at, bundle_json, variables_json,
			settlement_state
		) VALUES (
			'alrt-reopened', 'refusals', 'item-r', 1, 'open', 'warning', 'fp-r',
			1, ?, ?, 2, ?, '{}', '{"item_id":"item-r"}', 'uninvestigated'
		)`,
			openedAt.UnixMilli(), reopenedAt.UnixMilli(), reopenedAt.UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"status", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status: code=%d stderr=%q", code, &stderr)
	}
	text := out.String()
	wantOpened := "opened=" + openedAt.Format(time.RFC3339Nano)
	wantUnsettledAt := "unsettled_at=" + reopenedAt.Format(time.RFC3339Nano)
	if !strings.Contains(text, wantOpened) {
		t.Fatalf("status missing first opening time %q:\n%s", wantOpened, text)
	}
	if !strings.Contains(text, wantUnsettledAt) {
		t.Fatalf("status missing unsettled_at %q:\n%s", wantUnsettledAt, text)
	}
	if !strings.Contains(text, "unsettled_for=10m") {
		t.Fatalf("status should count unsettled_for from reopening (10m):\n%s", text)
	}

	out.Reset()
	if code := run(ctx, []string{"status", "--json", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status --json: code=%d stderr=%q", code, &stderr)
	}
	var report struct {
		Alerts []struct {
			ID           string `json:"alert_id"`
			Opened       string `json:"opened"`
			UnsettledAt  string `json:"unsettled_at"`
			UnsettledFor string `json:"unsettled_for"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal status JSON: %v\n%s", err, &out)
	}
	if len(report.Alerts) != 1 ||
		report.Alerts[0].Opened != openedAt.Format(time.RFC3339Nano) ||
		report.Alerts[0].UnsettledAt != reopenedAt.Format(time.RFC3339Nano) ||
		report.Alerts[0].UnsettledFor != "10m" {
		t.Fatalf("unexpected JSON alerts: %+v", report.Alerts)
	}
}

func TestWatchStatusUnsettledWithoutRootWithShippedGitRefRules(t *testing.T) {
	s, _ := fixture(t, false)
	ctx := t.Context()

	// Confirm the shipped rules include one that reads Git refs.
	shipped, err := loadRuntimeCLIRules("", "", s.Path(), false)
	if err != nil {
		t.Fatal(err)
	}
	hasGitRefRule := false
	for _, r := range shipped {
		if r.ID == "drain-trunk-fixer-proved-queued" && r.Enabled && len(r.Reads.Projections) > 0 {
			hasGitRefRule = true
			break
		}
	}
	if !hasGitRefRule {
		t.Fatalf("expected shipped rules to include drain-trunk-fixer-proved-queued reading Git refs")
	}

	openedAt := time.Now().UTC().Add(-15 * time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, variables_json,
			settlement_state
		) VALUES (
			'alrt-unsettled', 'drain-trunk-fixer-proved-queued', 'fixer-main-1', 1, 'open', 'warning', 'fp-1',
			1, ?, 1, ?, '{}', '{}', 'uninvestigated'
		)`, openedAt.UnixMilli(), openedAt.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"status", "--unsettled", "--store", s.Path()}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status --unsettled without --root: code=%d stderr=%q", code, &stderr)
	}
	if !strings.Contains(out.String(), "alert alrt-unsettled ") {
		t.Fatalf("status --unsettled output missing stored unsettled alert:\n%s", out.String())
	}
}

func TestWatchWaitResolvedUnsettledDoesNotRemind(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 {
		t.Fatalf("baseline eval: %d %s", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks); code != 0 {
		t.Fatalf("first wait: code=%d stderr=%q", code, &stderr)
	}
	var through int64
	if _, err := fmt.Sscanf(out.String(), "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected TILLR_WATCH_NOTICE: %s", &out)
	}

	// The episode resolves (for example its item landed) but stays unsettled.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET state='resolved', resolved_reason='item-landed'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clockNow = now.Add(5 * time.Hour)
	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || strings.Contains(out.String(), "UNSETTLED") {
		t.Fatalf("resolved unsettled alert must not remind: code=%d out=%q err=%q", code, &out, &stderr)
	}
}

func TestWatchWaitReminderOnlyRearmEmitsSeenThrough(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 {
		t.Fatalf("baseline eval: %d %s", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks); code != 0 {
		t.Fatalf("first wait: code=%d stderr=%q", code, &stderr)
	}
	var through int64
	if _, err := fmt.Sscanf(out.String(), "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected TILLR_WATCH_NOTICE: %s", &out)
	}

	// Confirm the initial notice so only the unsettled reminder will fire later.
	clockNow = now.Add(5 * time.Minute)
	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks); code != record.ExitNegative {
		t.Fatalf("confirm wait: code=%d out=%q stderr=%q", code, &out, &stderr)
	}

	// Append a non-alert event so latest store seq exceeds shown_seq.
	fact(t, s, `{"item_id":"item-other-no-alert"}`)
	var latestSeq int64
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&latestSeq)
	}); err != nil {
		t.Fatal(err)
	}
	if latestSeq <= through {
		t.Fatalf("expected latest store seq (%d) > shown_seq (%d)", latestSeq, through)
	}

	// Reminder-only wake must emit --seen-through <latestSeq> on its re-arm line.
	clockNow = now.Add(16 * time.Minute)
	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks); code != 0 || stderr.Len() != 0 {
		t.Fatalf("reminder wait: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	remOut := out.String()
	if !strings.Contains(remOut, "TILLR_WATCH_UNSETTLED 1 unsettled reminder(s)") {
		t.Fatalf("expected reminder-only output:\n%s", remOut)
	}
	wantFlag := fmt.Sprintf("--seen-through %d", latestSeq)
	idx := strings.LastIndex(remOut, "re-arm: ")
	if idx < 0 {
		t.Fatalf("reminder output missing re-arm line:\n%s", remOut)
	}
	rearmLine := strings.TrimSpace(remOut[idx:])
	if !strings.Contains(rearmLine, wantFlag) {
		t.Fatalf("reminder-only re-arm line = %q, want %q", rearmLine, wantFlag)
	}

	// Re-arming immediately with --seen-through <latestSeq> (which is > shown_seq)
	// must succeed cleanly without failing with "exceeds shown_seq".
	clockNow = now.Add(17 * time.Minute)
	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", fmt.Sprint(latestSeq), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 {
		t.Fatalf("re-arm with --seen-through > shown_seq: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	if !strings.Contains(out.String(), wantFlag) {
		t.Fatalf("quiet timeout re-arm line missing %q:\n%s", wantFlag, out.String())
	}
}

func TestWatchWaitAcceptsSeenThroughAboveShownSeq(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	// Fresh store: shown_seq is 0, no notices ever printed. Passing any valid
	// non-negative --seen-through must succeed cleanly and preserve it on re-arm.
	var out, stderr bytes.Buffer
	code := run(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", "42", "--timeout", "30ms", "--no-notify"}, &out, &stderr)
	if code != record.ExitNegative || stderr.Len() != 0 {
		t.Fatalf("wait with --seen-through 42 on fresh store: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	if !strings.Contains(out.String(), "--seen-through 42") {
		t.Fatalf("timeout re-arm missing --seen-through 42:\n%s", out.String())
	}

	// And --seen-through 0 on an empty store also emits --seen-through 0.
	out.Reset()
	stderr.Reset()
	code = run(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", "0", "--timeout", "30ms", "--no-notify"}, &out, &stderr)
	if code != record.ExitNegative || stderr.Len() != 0 {
		t.Fatalf("wait with --seen-through 0: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	if !strings.Contains(out.String(), "--seen-through ") {
		t.Fatalf("timeout re-arm missing --seen-through:\n%s", out.String())
	}
}

func TestWatchWaitDeduplicatesUnsettledAlertsAcrossRestarts(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 {
		t.Fatalf("baseline eval: %d %s", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	// Initial wait delivers the unconfirmed Pending notice and records last_reminder_batch_at.
	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--unsettled-remind-after", "30m", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("initial wait: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	var through int64
	if _, err := fmt.Sscanf(out.String(), "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected TILLR_WATCH_NOTICE: %s", &out)
	}

	// D-GW6/D-TW14: restarting without --seen-through re-delivers unconfirmed Pending notices.
	clockNow = now.Add(2 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--unsettled-remind-after", "30m", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "TILLR_WATCH_NOTICE 1 pending") {
		t.Fatalf("unconfirmed restart should re-deliver Pending notice: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	// Confirm via --seen-through at t+5m; within 30m window, wait times out quietly.
	clockNow = now.Add(5 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--unsettled-remind-after", "30m", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "TILLR_WATCH_NOTICE") {
		t.Fatalf("confirmed restart at 5m should time out quietly: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	// Subsequent restart at t+20m (still within 30m of t+2m) does not re-emit, even without --seen-through.
	clockNow = now.Add(20 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--unsettled-remind-after", "30m", "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "TILLR_WATCH_NOTICE") {
		t.Fatalf("restart at 20m within 30m window should not re-emit: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	// At t+33m (past 30m since t+2m), wait emits the unsettled reminder once.
	clockNow = now.Add(33 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--unsettled-remind-after", "30m", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "TILLR_WATCH_UNSETTLED 1 unsettled reminder(s)") {
		t.Fatalf("restart at 33m should emit unsettled reminder: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	// Repeated restarts within 30m of the t+33m reminder do not re-emit it.
	for _, offset := range []time.Duration{34 * time.Minute, 50 * time.Minute} {
		clockNow = now.Add(offset)
		out.Reset()
		stderr.Reset()
		code = runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--unsettled-remind-after", "30m", "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
		if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "TILLR_WATCH_NOTICE") {
			t.Fatalf("restart at %v within 30m of reminder should not re-emit: code=%d stderr=%q out=%q", offset, code, &stderr, &out)
		}
	}
}

func TestWatchWaitStateDeduplicatesUnsettledAlertsAcrossRestarts(t *testing.T) {
	src := useStateSource(t)
	dir := t.TempDir()
	rules := stateRules(t, dir)
	state := filepath.Join(dir, "watch.db")
	ctx := t.Context()

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--state", state, "--rules", rules}, &out, &stderr); code != 0 {
		t.Fatalf("baseline state eval: code=%d stderr=%q", code, &stderr)
	}
	src.add("test.failed", "pkg-a")

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--state", state, "--rules", rules, "--unsettled-remind-after", "30m", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("initial state wait: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	var through int64
	if _, err := fmt.Sscanf(out.String(), "WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected WATCH_NOTICE: %s", &out)
	}

	// Confirm and restart within 30m: quiet timeout, no re-emission.
	clockNow = now.Add(5 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--state", state, "--rules", rules, "--unsettled-remind-after", "30m", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "WATCH_NOTICE") {
		t.Fatalf("state restart at 5m should time out quietly: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	clockNow = now.Add(20 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--state", state, "--rules", rules, "--unsettled-remind-after", "30m", "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "WATCH_NOTICE") {
		t.Fatalf("state restart at 20m within 30m should not re-emit: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	// Past 30m: emits WATCH_UNSETTLED once, then suppresses subsequent restarts within 30m.
	clockNow = now.Add(31 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--state", state, "--rules", rules, "--unsettled-remind-after", "30m", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "WATCH_UNSETTLED 1 unsettled reminder(s)") {
		t.Fatalf("state restart at 31m should emit unsettled reminder: code=%d stderr=%q out=%q", code, &stderr, &out)
	}

	clockNow = now.Add(35 * time.Minute)
	out.Reset()
	stderr.Reset()
	code = runWithWaitHooks(ctx, []string{"wait", "--state", state, "--rules", rules, "--unsettled-remind-after", "30m", "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") || strings.Contains(out.String(), "WATCH_NOTICE") {
		t.Fatalf("state restart at 35m within 30m of reminder should not re-emit: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
}
