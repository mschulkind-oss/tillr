package item_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestBlockedRetryBudgetExhaustedRequiresUnjudgedAck(t *testing.T) {
	cases := []struct {
		name     string
		backend  string
		state    string
		endCause string
		exitCode any
		wantAck  bool
	}{
		{
			name:     "exited budget-exhausted exit 0 requires unjudged",
			backend:  "pi",
			state:    "exited",
			endCause: "budget-exhausted",
			exitCode: 0,
			wantAck:  true,
		},
		{
			name:     "interrupted budget-exhausted requires unjudged",
			backend:  "pi",
			state:    "interrupted",
			endCause: "budget-exhausted",
			exitCode: nil,
			wantAck:  true,
		},
		{
			name:     "exited normal-exit exit 0 does not require unjudged",
			backend:  "pi",
			state:    "exited",
			endCause: "normal-exit",
			exitCode: 0,
			wantAck:  false,
		},
		{
			name:     "command backend budget-exhausted does not require unjudged",
			backend:  "command",
			state:    "exited",
			endCause: "budget-exhausted",
			exitCode: 0,
			wantAck:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			defer s.Close()
			runSync(t, s, "", doc("docs/api.md", proseBlock))
			ctx := context.Background()

			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE runs (
					run_id TEXT PRIMARY KEY,
					item_id TEXT,
					lane_id TEXT,
					backend TEXT,
					state TEXT NOT NULL,
					end_cause TEXT,
					exit_code INTEGER,
					started_at INTEGER NOT NULL,
					finished_at INTEGER NOT NULL,
					event_seq INTEGER NOT NULL DEFAULT 0
				)`); err != nil {
					return err
				}
				if _, err := tx.Exec(
					`INSERT INTO runs (run_id, item_id, lane_id, backend, state, end_cause, exit_code, started_at, finished_at)
					 VALUES ('run-1', 'item-read-api', 'lane-1', ?, ?, ?, ?, 1000, 2000)`,
					tc.backend, tc.state, tc.endCause, tc.exitCode,
				); err != nil {
					return err
				}
				_, err := item.SetState(ctx, tx, "item-read-api", "blocked", syncAt, item.WaitingOn{Waiter: "owner", Reason: "budget exhausted"})
				return err
			}); err != nil {
				t.Fatal(err)
			}

			var moveErr error
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, moveErr = item.SetState(ctx, tx, "item-read-api", "in-queue", syncAt, item.WaitingOn{})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if moveErr == nil {
				t.Fatal("expected blocked->in-queue transition to be refused")
			}
			wantCmd := "tillr drain retry --item item-read-api --run run-1 --by <who> --why <reason>"
			if tc.wantAck {
				wantCmd += " --acknowledge unjudged"
			}
			if !strings.Contains(moveErr.Error(), wantCmd) {
				t.Fatalf("refusal error = %q, want substring %q", moveErr.Error(), wantCmd)
			}
			if !tc.wantAck && strings.Contains(moveErr.Error(), "--acknowledge unjudged") {
				t.Fatalf("refusal error = %q, unexpectedly included --acknowledge unjudged", moveErr.Error())
			}
		})
	}
}
