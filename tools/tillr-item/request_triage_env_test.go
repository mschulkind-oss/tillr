package main_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// seedTriageAlert puts one open alert episode in the store, as the watcher does before a
// triage run is started for it.
func seedTriageAlert(t *testing.T, s *store.Store, alertID string, at time.Time) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES (?, 'rule-triage', 'subj-triage', 1, 'open', 'high', 'fp-triage', 1, ?, 1, ?, '{}', 'uninvestigated')`,
			alertID, at.UnixMilli(), at.UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("seed triage alert: %v", err)
	}
}

// TestRequestCLITriageRunFilesWhenEnvNamesAlert pins D-IRAS4 in
// docs/design/item-request-alert-sidecar-link.md: a triage run exports its alert ID as
// TILLR_ITEM_ID, and that ID names no stored item. The request must file without the default
// dependency, link the live alert, and say on standard error what it skipped.
func TestRequestCLITriageRunFilesWhenEnvNamesAlert(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-triage-env-root")
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	const alertID = "alrt-triage-env-1"
	seedTriageAlert(t, s, alertID, now)
	t.Setenv("TILLR_ITEM_ID", alertID)

	code, stdout, stderr := requestRunStreams(t, "Repair the triaged alert.\n",
		"--store", path, "--root", root, "--title", "Repair triaged alert",
		"--alert", alertID, "--filed-by", "tillr-triage", "--now", now.Format(time.RFC3339),
	)
	if code != 0 {
		t.Fatalf("triage request exited %d: stdout=%s stderr=%s", code, stdout, stderr)
	}
	var env struct {
		Payload struct {
			BlockedBy    []string `json:"blocked_by"`
			LinkedAlerts []string `json:"linked_alerts"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal request output: %v\n%s", err, stdout)
	}
	if len(env.Payload.BlockedBy) != 0 {
		t.Fatalf("blocked_by = %v, want empty: %s", env.Payload.BlockedBy, stdout)
	}
	if len(env.Payload.LinkedAlerts) != 1 || env.Payload.LinkedAlerts[0] != alertID {
		t.Fatalf("linked_alerts = %v, want [%s]", env.Payload.LinkedAlerts, alertID)
	}
	if !strings.Contains(stderr, "notice:") || !strings.Contains(stderr, alertID) {
		t.Fatalf("stderr does not notice the skipped default %q: %q", alertID, stderr)
	}
}

// TestRequestCLIExplicitBlockedByNamingNoItemStillRefused pins the other half of D-IRAS4: an
// explicit --blocked-by that names no stored item is refused with nothing written, even when
// TILLR_ITEM_ID names the same missing value.
func TestRequestCLIExplicitBlockedByNamingNoItemStillRefused(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-explicit-missing-root")
	now := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	const missing = "alrt-triage-env-2"
	seedTriageAlert(t, s, missing, now)
	t.Setenv("TILLR_ITEM_ID", missing)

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
		"--store", path, "--root", root, "--title", "Explicit missing dependency",
		"--blocked-by", missing, "--alert", missing, "--filed-by", "tillr-triage",
		"--now", now.Format(time.RFC3339),
	)
	if code == 0 || !strings.Contains(out, "edge-target-missing") {
		t.Fatalf("expected edge-target-missing for explicit --blocked-by, got %d: %s", code, out)
	}
	if after := itemCount(); after != before {
		t.Fatalf("refused request filed an item: items %d -> %d", before, after)
	}
}
