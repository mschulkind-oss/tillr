package alarms

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestAlarmsReadUnsettledWatchAlertsFromSidecarWatchDB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Remove alert_episodes from state.db so only sidecar watch.db holds alerts.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TABLE IF EXISTS alert_episodes`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	st, rs, err := watch.OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	openedAt := now.Add(-10 * time.Minute).UnixMilli()
	if err := st.WriteState(ctx, func(tx watch.StateWriter) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity,
			condition_fingerprint, opened_seq, opened_at, unsettled_at,
			last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES ('alrt-sidecar-1', 'r-sidecar', 'subj-1', 1, 'open', 'warning', 'fp', 1, ?, ?, 1, ?, '{}', 'uninvestigated')`,
			openedAt, openedAt, openedAt)
		return err
	}); err != nil {
		st.Close()
		rs.Close()
		t.Fatal(err)
	}
	_ = st.Close()
	_ = rs.Close()

	var got []Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = Read(r, now, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, a := range got {
		if a.Kind == UnsettledWatchAlerts {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected %s alarm from sidecar watch.db, got %+v", UnsettledWatchAlerts, got)
	}
}
