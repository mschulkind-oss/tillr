package drain

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/holdrelease"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type holdReleaseSteps struct {
	laneSteps
	mu            sync.Mutex
	storePath     string
	report        *syncBuffer
	onDispatch    func(itemID string)
	dispatchedIDs []string
	reportAtFirst string
	eventsAtFirst int
	cancel        context.CancelFunc
}

func (s *holdReleaseSteps) Run(ctx context.Context, request run.Request) (run.Record, string, error) {
	s.mu.Lock()
	if len(s.dispatchedIDs) == 0 {
		s.reportAtFirst = s.report.String()
		sr, err := store.OpenRead(ctx, s.storePath)
		if err == nil {
			_ = sr.ReadTx(ctx, func(r *store.Reader) error {
				evs, evErr := r.EventsOfKind(0, holdrelease.ReleasedKind)
				if evErr == nil {
					s.eventsAtFirst = len(evs)
				}
				return nil
			})
			_ = sr.Close()
		}
	}
	s.dispatchedIDs = append(s.dispatchedIDs, request.ItemID)
	count := len(s.dispatchedIDs)
	s.mu.Unlock()

	if s.onDispatch != nil {
		s.onDispatch(request.ItemID)
	}
	rec, log, err := s.laneSteps.Run(ctx, request)
	if count >= 2 && s.cancel != nil {
		s.cancel()
	}
	return rec, log, err
}

func seedHoldDecision(t *testing.T, storePath, decisionID, itemID, reason string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := storelog.InsertDispatchRow(tx, storelog.DispatchRow{
			DecisionID: decisionID,
			ItemID:     itemID,
			Action:     ActionHold,
			Reason:     reason,
		}, at)
		return err
	}); err != nil {
		t.Fatalf("InsertDispatchRow: %v", err)
	}
}

func TestLoopReportsReleasedHoldReasonsOnceBeforeDispatch(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a", "item-b")
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	seedHoldDecision(t, f.storePath, "dec-a0", "item-a", "awaiting-oq-qm2", t0)
	seedHoldDecision(t, f.storePath, "dec-b0", "item-b", "awaiting-oq-qm2", t0)

	report := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	steps := &holdReleaseSteps{
		storePath: f.storePath,
		report:    report,
		cancel:    cancel,
	}
	l := f.loop(t, steps, &startupHeldStager{f: f})
	l.cfg.Report = report

	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v (result=%+v)", err, result)
	}

	// Verify the report line and event existed BEFORE the first dispatch ran.
	const wantSubstr = "hold reason awaiting-oq-qm2 no longer applies to 2 items (item-a, item-b):"
	if !strings.Contains(steps.reportAtFirst, wantSubstr) {
		t.Fatalf("report at first dispatch missing %q:\n%s", wantSubstr, steps.reportAtFirst)
	}
	if steps.eventsAtFirst != 1 {
		t.Fatalf("events at first dispatch = %d, want 1", steps.eventsAtFirst)
	}

	fullReport := report.String()
	if got := strings.Count(fullReport, "hold reason awaiting-oq-qm2 no longer applies"); got != 1 {
		t.Fatalf("report line count = %d, want 1:\n%s", got, fullReport)
	}

	sr, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer sr.Close()
	if err := sr.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, holdrelease.ReleasedKind)
		if err != nil {
			return err
		}
		if len(evs) != 1 {
			t.Fatalf("got %d %s events, want 1", len(evs), holdrelease.ReleasedKind)
		}
		var rel holdrelease.Release
		if err := json.Unmarshal(evs[0].Payload, &rel); err != nil {
			return err
		}
		if rel.Reason != "awaiting-oq-qm2" || rel.Count != 2 || strings.Join(rel.Items, ",") != "item-a,item-b" {
			t.Fatalf("unexpected event payload: %+v", rel)
		}
		return nil
	}); err != nil {
		t.Fatalf("read events: %v", err)
	}
}

func TestLoopPrintsNoReleasedHoldLineWhenHoldsRemain(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	ctx := context.Background()
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateBlocked, "item-a"); err != nil {
			return err
		}
		_, err := storelog.InsertDispatchRow(tx, storelog.DispatchRow{
			DecisionID: "dec-a0",
			ItemID:     "item-a",
			Action:     ActionHold,
			Reason:     ReasonBlocked,
		}, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		_ = s.Close()
		t.Fatalf("seeding blocked item: %v", err)
	}
	_ = s.Close()

	report := &syncBuffer{}
	l := f.loop(t, &laneSteps{}, &startupHeldStager{f: f})
	l.cfg.Report = report
	l.cfg.ExitWhenDrained = true

	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v (result=%+v)", err, result)
	}
	if strings.Contains(report.String(), "no longer applies") {
		t.Fatalf("unexpected released-hold line in report:\n%s", report.String())
	}

	sr, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer sr.Close()
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, holdrelease.ReleasedKind)
		if err != nil {
			return err
		}
		if len(evs) != 0 {
			t.Fatalf("got %d %s events, want 0", len(evs), holdrelease.ReleasedKind)
		}
		return nil
	}); err != nil {
		t.Fatalf("read events: %v", err)
	}
}
