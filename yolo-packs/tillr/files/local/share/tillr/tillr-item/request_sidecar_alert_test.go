package main_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// seedSidecarAlert puts one open alert into the watch.db sidecar beside path and nowhere
// else. The store gets no alert_episodes row, so the link must go through the sidecar.
func seedSidecarAlert(t *testing.T, path, alertID string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	st, s, err := watch.OpenSidecar(ctx, path)
	if err != nil {
		t.Fatalf("open sidecar: %v", err)
	}
	defer s.Close()
	defer st.Close()
	if err := st.WriteState(ctx, func(tx watch.StateWriter) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES (?, 'rule-side', 'subj-side', 1, 'open', 'high', 'fp-side', 1, ?, 1, ?, '{}', 'uninvestigated')`,
			alertID, at.UnixMilli(), at.UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("seed sidecar alert: %v", err)
	}
}

// sidecarLinkCount answers how many alert_item_links rows name alertID in watch.db.
func sidecarLinkCount(t *testing.T, path, alertID string) int {
	t.Helper()
	ctx := context.Background()
	st, s, err := watch.OpenSidecarReadOnly(ctx, path)
	if err != nil {
		t.Fatalf("open sidecar read-only: %v", err)
	}
	defer s.Close()
	defer st.Close()
	var n int
	if err := st.ReadState(ctx, func(rd watch.StateReader) error {
		return rd.QueryRow(`SELECT count(*) FROM alert_item_links WHERE alert_id = ?`, alertID).Scan(&n)
	}); err != nil {
		t.Fatalf("count links: %v", err)
	}
	return n
}

func TestRequestCLILinksSidecarOnlyAlert(t *testing.T) {
	path, _ := placeFixture(t, "a")
	root := scratch(t, "request-sidecar-root")
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	seedSidecarAlert(t, path, "alrt-side-1", now)

	// The store has no episode for the alert, so only the sidecar lookup can accept it.
	code, out := requestRun(t, "Fix sidecar alert.\n",
		"--store", path, "--root", root, "--title", "Fix sidecar alert",
		"--alert", "alrt-side-1", "--now", now.Format(time.RFC3339),
	)
	if code != 0 {
		t.Fatalf("request with sidecar-only alert failed (%d): %s", code, out)
	}
	var env struct {
		Payload struct {
			LinkedAlerts []string `json:"linked_alerts"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal request output: %v\n%s", err, out)
	}
	if len(env.Payload.LinkedAlerts) != 1 || env.Payload.LinkedAlerts[0] != "alrt-side-1" {
		t.Fatalf("unexpected linked_alerts: %+v", env.Payload.LinkedAlerts)
	}
	if n := sidecarLinkCount(t, path, "alrt-side-1"); n != 1 {
		t.Fatalf("want one filed link in watch.db, got %d", n)
	}

	// Re-running the identical request repairs or confirms the link without a second row.
	code, out = requestRun(t, "Fix sidecar alert.\n",
		"--store", path, "--root", root, "--title", "Fix sidecar alert",
		"--alert", "alrt-side-1", "--now", now.Format(time.RFC3339),
	)
	if code != 0 {
		t.Fatalf("identical re-run failed (%d): %s", code, out)
	}
	if n := sidecarLinkCount(t, path, "alrt-side-1"); n != 1 {
		t.Fatalf("re-run must leave exactly one filed link, got %d", n)
	}
}

func TestRequestCLISidecarRefusesUnknownAlertWithoutWrites(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-sidecar-missing-root")
	now := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	seedSidecarAlert(t, path, "alrt-side-2", now)

	itemCount := func() int {
		var n int
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			return tx.Reader().QueryRow(`SELECT count(*) FROM items`).Scan(&n)
		}); err != nil {
			t.Fatalf("count items: %v", err)
		}
		return n
	}
	before := itemCount()

	code, out := requestRun(t, "Should not file.\n",
		"--store", path, "--root", root, "--title", "Missing sidecar alert",
		"--alert", "alrt-side-2", "--alert", "alrt-nowhere", "--now", now.Format(time.RFC3339),
	)
	if code == 0 || !strings.Contains(out, "alert-not-found") || !strings.Contains(out, "alrt-nowhere") {
		t.Fatalf("expected alert-not-found naming alrt-nowhere, got %d: %s", code, out)
	}
	if after := itemCount(); after != before {
		t.Fatalf("refused request filed an item: items %d -> %d", before, after)
	}
	if n := sidecarLinkCount(t, path, "alrt-side-2"); n != 0 {
		t.Fatalf("refused request linked the known alert: %d rows", n)
	}
}

// TestRequestCLIWithoutAlertIgnoresUnreadableSidecar pins that a request filed without
// --alert never opens the sidecar: a watch.db beside the store that is not a database
// cannot refuse an unrelated request.
func TestRequestCLIWithoutAlertIgnoresUnreadableSidecar(t *testing.T) {
	path, _ := placeFixture(t, "a")
	root := scratch(t, "request-unreadable-sidecar-root")
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if err := os.WriteFile(watch.SidecarPath(path), []byte("this is not a sqlite database, not even close"), 0o644); err != nil {
		t.Fatalf("write unreadable sidecar: %v", err)
	}

	code, out := requestRun(t, "Unrelated request.\n",
		"--store", path, "--root", root, "--title", "Unrelated request",
		"--now", now.Format(time.RFC3339),
	)
	if code != 0 {
		t.Fatalf("request without --alert refused by unreadable sidecar (%d): %s", code, out)
	}
}
