package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr/store"
)

func TestUnsettledWatchAlertsCommandRunsWithoutRoot(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Date(2026, 11, 28, 22, 30, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint,
			opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json,
			settlement_state
		) VALUES (
			'alrt-old', 'drain-trunk-fixer-proved-queued', 'fixer-main-1', 1, 'open', 'warning', 'fp1',
			1, ?, 1, ?, '{}', 'uninvestigated'
		)`, now.Add(-15*time.Minute).UnixMilli(), now.Add(-15*time.Minute).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var active []alarms.Alarm
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, now, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].Kind != alarms.UnsettledWatchAlerts {
		t.Fatalf("alarms = %+v, want one %s", active, alarms.UnsettledWatchAlerts)
	}

	const prefix = "tillr watch "
	idx := strings.Index(active[0].Command, prefix)
	if idx < 0 {
		t.Fatalf("alarm command %q missing %q", active[0].Command, prefix)
	}
	// Extract the printed `tillr watch <subcommand> <flags...>` up to " and ".
	rest := active[0].Command[idx+len(prefix):]
	if cut := strings.Index(rest, " and "); cut >= 0 {
		rest = rest[:cut]
	}
	args := append(strings.Fields(rest), "--store", s.Path())

	watchBin := filepath.Join(t.TempDir(), "tillr-watch")
	build := exec.Command("go", "build", "-C", filepath.Join("..", "tillr-watch"), "-o", watchBin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build tillr-watch: %v\n%s", err, out)
	}

	cmd := exec.Command(watchBin, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("running %q (%v): %v\nstdout: %s\nstderr: %s", active[0].Command, args, err, stdout.String(), stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "alert alrt-old ") {
		t.Fatalf("stdout missing unsettled alert alrt-old:\n%s", stdout.String())
	}
}
