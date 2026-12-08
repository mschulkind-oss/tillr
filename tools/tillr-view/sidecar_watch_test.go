package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestAlertsAndControlRoomReadFromSidecarWatchDB(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now().UTC()
	nowMS := now.UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TABLE IF EXISTS alert_item_links; DROP TABLE IF EXISTS alert_episodes`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-sc-1', 'Sidecar item', 'in-queue', ?, 1)`, nowMS)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	st, rs, err := watch.OpenSidecar(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteState(ctx, func(tx watch.StateWriter) error {
		if _, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, settlement_state,
			severity, condition_fingerprint, opened_seq, opened_at,
			last_observed_seq, last_observed_at, observation_count, bundle_json)
			VALUES ('alrt-sc-1', 'r-sc', 'subj-sc', 1, 'open', 'uninvestigated', 'warning', 'fp-sc', 1, ?, 1, ?, 1, '{}')`,
			nowMS, nowMS); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO alert_item_links(alert_id, item_id, relation, linked_at, event_seq) VALUES ('alrt-sc-1', 'item-sc-1', 'filed', ?, 1)`, nowMS)
		return err
	}); err != nil {
		st.Close()
		rs.Close()
		t.Fatal(err)
	}
	_ = st.Close()
	_ = rs.Close()

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		data, err := readAlertsData(r, watch.AlertFilter{}, now)
		if err != nil {
			return err
		}
		if data.Absent || len(data.Episodes) != 1 || data.Episodes[0].AlertID != "alrt-sc-1" {
			t.Fatalf("readAlertsData from sidecar: %+v", data)
		}
		detail, found, err := readAlertDetailData(r, "alrt-sc-1", now)
		if err != nil || !found || detail.Episode.AlertID != "alrt-sc-1" {
			t.Fatalf("readAlertDetailData from sidecar: found=%v err=%v detail=%+v", found, err, detail)
		}
		crAlerts, err := readControlRoomAlertsData(r, []storeItem{{ItemID: "item-sc-1", Title: "Sidecar item", State: "in-queue"}}, nil, now)
		if err != nil || crAlerts.Absent || len(crAlerts.Episodes) != 1 || crAlerts.Episodes[0].AlertID != "alrt-sc-1" {
			t.Fatalf("readControlRoomAlertsData from sidecar: err=%v alerts=%+v", err, crAlerts)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
