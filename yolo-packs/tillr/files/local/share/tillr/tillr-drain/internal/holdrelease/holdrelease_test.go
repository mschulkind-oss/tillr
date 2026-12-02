package holdrelease

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func seedDispatch(t *testing.T, s *store.Store, decisionID, itemID, action, reason string, at time.Time) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := storelog.InsertDispatchRow(tx, storelog.DispatchRow{
			DecisionID: decisionID,
			ItemID:     itemID,
			Action:     action,
			Reason:     reason,
		}, at)
		return err
	})
	if err != nil {
		t.Fatalf("InsertDispatchRow: %v", err)
	}
}

func TestDetectAndRecordReleasedHolds(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	seedDispatch(t, s, "dec-a1", "item-a", "hold", "awaiting-oq-qm2", t0)
	seedDispatch(t, s, "dec-b1", "item-b", "hold", "awaiting-oq-qm2", t0)
	seedDispatch(t, s, "dec-c1", "item-c", "hold", "awaiting-oq-qm2", t0)
	seedDispatch(t, s, "dec-d1", "item-d", "hold", "blocked", t0)
	// item-e was held earlier, then dispatched before restart: not currently held.
	seedDispatch(t, s, "dec-e1", "item-e", "hold", "awaiting-oq-qm3", t0)
	seedDispatch(t, s, "dec-e2", "item-e", "dispatch", "ready", t0.Add(time.Minute))

	open := []PlannedDecision{
		{ItemID: "item-a", Action: "dispatch", Reason: "ready", Seat: "design"},
		{ItemID: "item-b", Action: "dispatch", Reason: "ready", Seat: "build"},
		{ItemID: "item-c", Action: "hold", Reason: "question-open"},
		{ItemID: "item-d", Action: "hold", Reason: "blocked"},
		{ItemID: "item-e", Action: "dispatch", Reason: "ready"},
	}

	var releases []Release
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		releases, err = Detect(r, open)
		return err
	}); err != nil {
		t.Fatalf("Detect: %v", err)
	}

	if len(releases) != 1 {
		t.Fatalf("got %d releases, want 1: %+v", len(releases), releases)
	}
	rel := releases[0]
	if rel.Reason != "awaiting-oq-qm2" || rel.Count != 3 {
		t.Fatalf("unexpected release summary: %+v", rel)
	}
	if strings.Join(rel.Items, ",") != "item-a,item-b,item-c" {
		t.Fatalf("unexpected items: %v", rel.Items)
	}
	line := rel.FormatLine()
	for _, want := range []string{"awaiting-oq-qm2", "3 items", "item-a, item-b, item-c", "2 dispatch (ready)", "1 hold (question-open)"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q missing %q", line, want)
		}
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return Record(tx, releases, t0.Add(2*time.Minute))
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, ReleasedKind)
		if err != nil {
			return err
		}
		if len(events) != 1 {
			t.Fatalf("got %d events, want 1", len(events))
		}
		if events[0].ObjectID == nil || *events[0].ObjectID != "awaiting-oq-qm2" {
			t.Fatalf("unexpected ObjectID: %v", events[0].ObjectID)
		}
		var decoded Release
		if err := json.Unmarshal(events[0].Payload, &decoded); err != nil {
			return err
		}
		if decoded.Reason != "awaiting-oq-qm2" || decoded.Count != 3 || len(decoded.Outcomes) != 3 {
			t.Fatalf("unexpected decoded payload: %+v", decoded)
		}
		return nil
	}); err != nil {
		t.Fatalf("read events: %v", err)
	}
}

func TestDetectReturnsNilWhenAllHoldsKeepReason(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	seedDispatch(t, s, "dec-a1", "item-a", "hold", "blocked", t0)

	var releases []Release
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		releases, err = Detect(r, []PlannedDecision{
			{ItemID: "item-a", Action: "hold", Reason: "blocked"},
		})
		return err
	}); err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if len(releases) != 0 {
		t.Fatalf("expected no releases, got %+v", releases)
	}
}
