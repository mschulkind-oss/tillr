package alertroute

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func seedEpisode(t *testing.T, s *store.Store, id, rule, state, settlement string, seq int) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES (?, ?, 'global', 1, ?, 'warning', 'fp', ?, 1, ?, 1, '{}', ?)`, id, rule, state, seq, seq, settlement)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouteFilesDeduplicatedItemsForUninvestigatedResolvedAlerts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seedEpisode(t, s, "alrt-routed", "rule-a", "resolved", "uninvestigated", 1)
	seedEpisode(t, s, "alrt-skipped-rule", "rule-triage", "resolved", "uninvestigated", 2)
	seedEpisode(t, s, "alrt-open", "rule-a", "open", "uninvestigated", 3)
	seedEpisode(t, s, "alrt-investigated", "rule-a", "resolved", "investigated", 4)
	seedEpisode(t, s, "alrt-settled", "rule-a", "resolved", "settled", 5)

	filed, err := Route(ctx, s, now, map[string]bool{"rule-triage": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 || filed[0].AlertID != "alrt-routed" || filed[0].ItemID == "" {
		t.Fatalf("filed = %+v, want one item for alrt-routed", filed)
	}

	var linked int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE alert_id='alrt-routed' AND item_id=? AND relation='filed'`, filed[0].ItemID).Scan(&linked)
	}); err != nil {
		t.Fatal(err)
	}
	if linked != 1 {
		t.Fatalf("alert link rows = %d, want 1", linked)
	}

	// The linked alert drops out of the next read, so a second pass files nothing.
	again, err := Route(ctx, s, now.Add(time.Minute), map[string]bool{"rule-triage": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("second pass filed %+v, want none", again)
	}
	var items int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items)
	}); err != nil {
		t.Fatal(err)
	}
	if items != 1 {
		t.Fatalf("items = %d, want 1", items)
	}
}

func TestWordsAskForInvestigationOnTheAlert(t *testing.T) {
	w := Words(watch.UnroutedEpisode{AlertID: "alrt-1", RuleID: "r", SubjectKey: "k", Severity: "warning"})
	if !strings.Contains(w, "tillr watch investigate alrt-1") {
		t.Fatalf("words do not ask for an investigation record:\n%s", w)
	}
}
