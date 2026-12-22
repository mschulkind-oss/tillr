package watch

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func insertStoreBusyEpisode(t *testing.T, s *store.Store, lastObserved time.Time) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(alertEpisodesDDL); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json)
			VALUES ('alrt-store-busy', 'drain-store-busy', 'global', 1, 'open', 'critical', 'fp', 1, ?, 1, ?, '{}')`,
			lastObserved.UnixMilli(), lastObserved.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func readerOf(t *testing.T, s *store.Store, fn func(rd StateQuerier)) {
	t.Helper()
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		fn(rd)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLoopHealthIgnoresHistoricalStoreBusyEpisode(t *testing.T) {
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	insertStoreBusyEpisode(t, s, now.Add(-4*24*time.Hour))
	appendEscalationEvent(t, s, "drain.build-started", "drain", "loop", map[string]any{"role": "drain"}, now.Add(-time.Hour))
	readerOf(t, s, func(rd StateQuerier) {
		if !isLoopHealthyForEscalation(rd, rd, now) {
			t.Fatal("a recovered historical drain-store-busy episode made the loop unhealthy")
		}
	})
}

func TestLoopHealthEscalatesCurrentStoreBusyEpisode(t *testing.T) {
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	insertStoreBusyEpisode(t, s, now.Add(-time.Minute))
	appendEscalationEvent(t, s, "drain.build-started", "drain", "loop", map[string]any{"role": "drain"}, now.Add(-time.Hour))
	readerOf(t, s, func(rd StateQuerier) {
		if isLoopHealthyForEscalation(rd, rd, now) {
			t.Fatal("a current drain-store-busy episode did not make the loop unhealthy")
		}
	})
}

// stageFixerRun writes one workflow run the way the run store does: the row is
// staged with state running, then its machine_state moves to running.
func stageFixerRun(t *testing.T, s *store.Store, runID, itemID string, startedAt time.Time) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, machine_state, started_at, finished_at) VALUES (?, ?, 'lane', 'pi', 'running', 'staged', ?, 0)`,
			runID, itemID, startedAt.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE runs SET machine_state = 'running' WHERE run_id = ?`, runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func insertInQueueFixer(t *testing.T, s *store.Store, itemID string, updatedAt time.Time) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, state, seat, updated_at) VALUES (?, 'in-queue', 'build', ?)`,
			itemID, updatedAt.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func projectFixers(t *testing.T, s *store.Store, now time.Time) []ActiveFixerSummary {
	t.Helper()
	var fixers []ActiveFixerSummary
	var err error
	readerOf(t, s, func(rd StateQuerier) { _, fixers, err = readTrunkStatusAndFixers(rd, now) })
	if err != nil {
		t.Fatal(err)
	}
	return fixers
}

func TestFixerProjectionSilentLiveRunStillStalls(t *testing.T) {
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	fixerID := "fixer-main-silent00000001"
	insertInQueueFixer(t, s, fixerID, now.Add(-2*time.Hour))
	stageFixerRun(t, s, "run-silent", fixerID, now.Add(-2*time.Hour))

	f := findFixer(t, projectFixers(t, s, now), fixerID)
	if !f.Started || !f.Stalled {
		t.Fatalf("silent live run for 2h: want started=true stalled=true, got %+v", f)
	}
}

func TestFixerProjectionProgressingRunStartedLongAgoIsNotStalled(t *testing.T) {
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	fixerID := "fixer-main-long00000001"
	runID := "run-fixer-main-long00000001-a1-n1"
	insertInQueueFixer(t, s, fixerID, now.Add(-3*time.Hour))
	stageFixerRun(t, s, runID, fixerID, now.Add(-2*time.Hour))
	appendEscalationEvent(t, s, "run.activity", "run", runID, map[string]any{"run_id": runID, "item_id": fixerID, "lane_id": "lane"}, now.Add(-time.Minute))

	f := findFixer(t, projectFixers(t, s, now), fixerID)
	if !f.Started || f.Stalled {
		t.Fatalf("run progressing one minute ago reported started=%v stalled=%v", f.Started, f.Stalled)
	}
}

func TestFixerProjectionFailedRunStillStalls(t *testing.T) {
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	fixerID := "fixer-main-failed00000001"
	insertInQueueFixer(t, s, fixerID, now.Add(-time.Minute))
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, machine_state, started_at, finished_at) VALUES ('run-failed', ?, 'lane', 'pi', 'exited', 'failed', ?, ?)`,
			fixerID, now.Add(-time.Minute).UnixMilli(), now.Add(-time.Second).UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f := findFixer(t, projectFixers(t, s, now), fixerID)
	if !f.Started || !f.Stalled {
		t.Fatalf("failed latest run: want started=true stalled=true, got %+v", f)
	}
}

func findFixer(t *testing.T, fixers []ActiveFixerSummary, id string) ActiveFixerSummary {
	t.Helper()
	for _, f := range fixers {
		if f.ItemID == id {
			return f
		}
	}
	t.Fatalf("fixer %s not in projection: %+v", id, fixers)
	return ActiveFixerSummary{}
}

// A failed fixer read must escalate as its own reason, never fall into the
// missing-fixer path that would read as "the fixer never started".
func TestRung1FixerReadErrorEscalatesAsReadFailed(t *testing.T) {
	s := setupEscalationStore(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	c := escalationCandidate{SubjectKey: "fixer-main-readerr0000001", OpenedAt: now.Add(-time.Minute).UnixMilli()}
	readerOf(t, s, func(rd StateQuerier) {
		healthy, reason := evaluateRung1FixerHealth(rd, rd, c, nil, context.DeadlineExceeded, now)
		if healthy || reason != "fixer-read-failed" {
			t.Fatalf("fixer read error: want unhealthy fixer-read-failed, got healthy=%v reason=%q", healthy, reason)
		}
	})
}
