package watch

import (
	"fmt"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func seedOperatorAlert(t *testing.T, s *store.Store, id, state string, unsettledAt time.Time) {
	t.Helper()
	ms := unsettledAt.UnixMilli()
	watchSQL(t, s, `INSERT INTO alert_episodes(
		alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
		opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, variables_json,
		settlement_state, escalated_to, unsettled_at
	) VALUES (?, 'r1', ?, 1, ?, 'warning', 'fp', 1, ?, 1, ?, '{}', '{}', 'uninvestigated', 'operator-session', ?)`,
		id, id, state, ms, ms, ms)
}

// Resolved unsettled episodes never remind, even when escalated to the
// operator session, but stay visible to status --unsettled --include-resolved.
func TestUnsettledRemindersExcludeFiftyResolvedHistoricalEpisodes(t *testing.T) {
	ctx := t.Context()
	s := watchStore(t)
	now := time.Unix(1700000000, 0).UTC()
	for i := 0; i < 50; i++ {
		seedOperatorAlert(t, s, fmt.Sprintf("alrt-res-%02d", i), "resolved", now.Add(-3*time.Hour))
	}
	e := Evaluator{Store: s, Clock: func() time.Time { return now }}
	rem, err := e.UnsettledReminders(ctx, "operator-session", 15*time.Minute)
	if err != nil || len(rem) != 0 {
		t.Fatalf("resolved episodes reminded: %d, %v", len(rem), err)
	}

	st, err := e.ReadStatusWithOptions(ctx, func(string) (bool, error) { return false, nil }, StatusOptions{OnlyUnsettled: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.Summary.LiveUnsettled != 0 || st.Summary.HistoricalUnsettled != 50 || st.Summary.Unsettled != 50 || len(st.Alerts) != 0 {
		t.Fatalf("default listing: summary=%+v alerts=%d", st.Summary, len(st.Alerts))
	}
	st, err = e.ReadStatusWithOptions(ctx, func(string) (bool, error) { return false, nil }, StatusOptions{OnlyUnsettled: true, IncludeResolved: true})
	if err != nil || len(st.Alerts) != 50 {
		t.Fatalf("include-resolved listing: %d alerts, %v", len(st.Alerts), err)
	}
}

// Five live alerts opened at staggered times come out as one batch per
// remindAfter interval, and an immediate notice does not consult the cooldown.
func TestUnsettledRemindersCoalesceStaggeredLiveAlertsIntoOneBatch(t *testing.T) {
	ctx := t.Context()
	s := watchStore(t)
	t0 := time.Unix(1700000000, 0).UTC()
	for i := 0; i < 5; i++ {
		seedOperatorAlert(t, s, fmt.Sprintf("alrt-live-%d", i), "open", t0.Add(time.Duration(i)*2*time.Minute))
	}
	now := t0.Add(30 * time.Minute)
	e := Evaluator{Store: s, Clock: func() time.Time { return now }}
	remind := 15 * time.Minute

	rem, err := e.UnsettledReminders(ctx, "operator-session", remind)
	if err != nil || len(rem) != 5 {
		t.Fatalf("first batch = %d, %v; want all 5 together", len(rem), err)
	}
	ids := make([]string, 0, len(rem))
	for _, r := range rem {
		ids = append(ids, r.AlertID)
	}
	if err := e.MarkReminded(ctx, "operator-session", ids); err != nil {
		t.Fatal(err)
	}

	// A sixth alert whose own interval has elapsed does not break the cooldown.
	seedOperatorAlert(t, s, "alrt-live-late", "open", t0)
	now = t0.Add(30*time.Minute + 14*time.Minute)
	if rem, err := e.UnsettledReminders(ctx, "operator-session", remind); err != nil || len(rem) != 0 {
		t.Fatalf("reminded inside cooldown: %d, %v", len(rem), err)
	}
	now = t0.Add(30*time.Minute + 15*time.Minute)
	rem, err = e.UnsettledReminders(ctx, "operator-session", remind)
	if err != nil || len(rem) != 6 {
		t.Fatalf("second batch = %d, %v; want all 6 together", len(rem), err)
	}
}
