package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/holdalert"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyDoesNotHoldLiveWorkerRetryingOfferCheckAsEndingFailed(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	now := l.cfg.Now()
	d := pausedThenResumedAndKilled(t, f, l)
	runID := d.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		body, _ := json.Marshal(map[string]any{"run_id": runID, "tool": "land", "error": "offer-check retry", "count": 1})
		_, err := tx.Append(event.Event{Kind: run.EndingCallFailedKind, ObjectType: "run", ObjectID: &runID, Payload: body, At: now.Add(-time.Minute)})
		return err
	})
	durable := run.DurableDir(filepath.Dir(d.RunRequest.WorkingDir), runID)
	if err := os.MkdirAll(durable, 0o755); err != nil {
		t.Fatal(err)
	}
	endOfferCheck := run.BeginOfferCheck(durable)
	defer endOfferCheck()

	s := openFixture(t, f.storePath)
	defer s.Close()
	var ans WhyAnswer
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{Now: now.Format(time.RFC3339Nano), StorePath: f.storePath}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(ans.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(ans.Rows))
	}
	if got := ans.Rows[0].Reason; got != ReasonRunLive {
		t.Fatalf("row.Reason = %q, want %q while the live worker retries offer-check", got, ReasonRunLive)
	}
}

func TestWhyShowsStuckRunReasonInPlaceOfRunLive(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		seedEvents func(t *testing.T, tx *store.Tx, runID string, now time.Time)
		wantReason string
	}{
		{
			name: "reprompted three times",
			seedEvents: func(t *testing.T, tx *store.Tx, runID string, now time.Time) {
				for i := 1; i <= 3; i++ {
					body, _ := json.Marshal(map[string]any{"run_id": runID, "count": i})
					if _, err := tx.Append(event.Event{Kind: run.RepromptKind, ObjectType: "run", ObjectID: &runID, Payload: body, At: now.Add(-time.Duration(4-i) * time.Minute)}); err != nil {
						t.Fatal(err)
					}
				}
			},
			wantReason: ReasonRunReprompted,
		},
		{
			name: "ending call failed",
			seedEvents: func(t *testing.T, tx *store.Tx, runID string, now time.Time) {
				body, _ := json.Marshal(map[string]any{"run_id": runID, "tool": "land", "error": "land refused: dirty tree", "count": 1})
				if _, err := tx.Append(event.Event{Kind: run.EndingCallFailedKind, ObjectType: "run", ObjectID: &runID, Payload: body, At: now.Add(-time.Minute)}); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: ReasonRunEndingCallFailed,
		},
		{
			name: "committed and not ended for fifteen minutes",
			seedEvents: func(t *testing.T, tx *store.Tx, runID string, now time.Time) {
				body, _ := json.Marshal(map[string]any{"run_id": runID, "commit_sha": "abc123", "since": now.Add(-15 * time.Minute).Format(time.RFC3339)})
				if _, err := tx.Append(event.Event{Kind: holdalert.RunCommittedKind, ObjectType: "run", ObjectID: &runID, Payload: body, At: now.Add(-15 * time.Minute)}); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: ReasonRunCommittedNotEnded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			now := l.cfg.Now()
			d := pausedThenResumedAndKilled(t, f, l)
			runID := d.RunRequest.RunID
			fixtureWrite(t, f, func(tx *store.Tx) error {
				tc.seedEvents(t, tx, runID, now)
				return nil
			})

			s := openFixture(t, f.storePath)
			defer s.Close()
			var ans WhyAnswer
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				ans, err = Why(r, Pass{Now: now.Format(time.RFC3339Nano), StorePath: f.storePath}, l.cfg.Policy, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(ans.Rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(ans.Rows))
			}
			row := ans.Rows[0]
			if row.Reason != tc.wantReason {
				t.Fatalf("row.Reason = %q, want %q (position=%q class=%q mover=%q)", row.Reason, tc.wantReason, row.Position, row.Class, row.Mover)
			}
			if row.Class != "needs you" {
				t.Fatalf("row.Class = %q, want 'needs you'", row.Class)
			}
		})
	}
}
