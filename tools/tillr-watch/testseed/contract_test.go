package testseed_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-watch/testseed"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractTestseedSeedsAllTables(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := testseed.SeedAlertEpisodes(tx, testseed.AlertEpisode{
			AlertID: "alrt-1", RuleID: "rule-1", SubjectKey: "subj-1",
			ConditionFingerprint: "fp-1", OpenedSeq: 1, OpenedAt: 1000,
			LastObservedSeq: 1, LastObservedAt: 1000,
		}); err != nil {
			return err
		}
		if err := testseed.SeedAlertItemLinks(tx, testseed.AlertItemLink{
			AlertID: "alrt-1", ItemID: "item-1", Relation: "filed", LinkedAt: 1000, EventSeq: 1,
		}); err != nil {
			return err
		}
		return testseed.SeedWatchSilences(tx, testseed.WatchSilence{
			SilenceID: "sil-1", RuleID: "rule-1", VarsJSON: `{"item":"item-1"}`,
			TrackingItemID: "item-1", CreatedBy: "operator", CreatedAt: 1000,
			Reason: "known", InvestigationCause: "cause", InvestigationEvidence: "evidence",
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTestseedIsInitFree(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "initfree.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var tableCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('alert_episodes', 'alert_item_links', 'watch_silences')`).Scan(&tableCount)
	}); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Fatalf("importing testseed registered %d watch tables on store.Open; expected 0 (init-free)", tableCount)
	}

	if _, err := event.Lookup("watch.alert.opened"); err == nil {
		t.Fatal(`importing testseed registered event "watch.alert.opened" via init(); expected init-free`)
	}
}
