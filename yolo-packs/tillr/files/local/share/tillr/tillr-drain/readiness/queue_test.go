package readiness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestContractQueueHoldExamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "contract", "readiness", "holds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		QueueHolds []struct {
			Name      string                  `json:"name"`
			Items     []QueueItem             `json:"items"`
			Decisions map[string]ItemDecision `json:"decisions"`
			Expected  QueueSummary            `json:"expected"`
		} `json:"queue_holds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range doc.QueueHolds {
		got := ClassifyQueue(tc.Items, tc.Decisions)
		if !reflect.DeepEqual(got, tc.Expected) {
			t.Errorf("queue_holds[%s]:\n got %+v\nwant %+v", tc.Name, got, tc.Expected)
		}
	}
}

func TestClassifyCircuitBreakerKindAgreesWithFormatter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ reason, want string }{
		{"retry-circuit-breaker: 0 failed attempts, 15000000 tokens in generation (ceiling: 4 attempts / 15000000 tokens)", "token-budget"},
		{"retry-circuit-breaker: 4 failed attempts, 10 tokens in generation (ceiling: 4 attempts / 15000000 tokens)", "failed-attempts"},
		{"retry-circuit-breaker: 4 failed attempts, 15000000 tokens in generation (ceiling: 4 attempts / 15000000 tokens)", "attempts+token-budget"},
		{"retry-circuit-breaker: 2 failed attempts, 3 tokens in generation (ceiling: 4 attempts / 15000000 tokens)", ""},
		{"retry-circuit-breaker", ""},
		{"intake-source-paused: generated", ""},
	} {
		if got := ClassifyCircuitBreakerKind(tc.reason); got != tc.want {
			t.Errorf("ClassifyCircuitBreakerKind(%q) = %q, want %q", tc.reason, got, tc.want)
		}
	}
}

func TestReadLatestDecisionsForItemsEmptyInputIssuesNoQuery(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		got, err := ReadLatestDecisionsForItems(r, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("empty input = %v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadLatestDecisionsForItemsNewestRowAndAuditFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(w *store.Tx) error {
		for _, q := range []string{
			`CREATE TABLE dispatches (decision_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, action TEXT NOT NULL, reason TEXT NOT NULL, dispatched_at INTEGER NOT NULL, lane_id TEXT, run_id TEXT, seat TEXT, pass_id TEXT, deferred_by TEXT)`,
			`CREATE INDEX dispatches_item ON dispatches (item_id)`,
			`INSERT INTO dispatches VALUES ('d1','a','hold','old',1,'','','','','')`,
			`INSERT INTO dispatches VALUES ('d2','a','hold','new',2,'','','','','')`,
			`INSERT INTO dispatches VALUES ('d3','a','hold','judge-grant-absent',3,'','','','','')`,
			`INSERT INTO dispatches VALUES ('d4','a','hold','trunk-foreign-identity: x',4,'','','','','')`,
			`INSERT INTO dispatches VALUES ('d5','b','dispatch','ready',5,'','','','','')`,
		} {
			if _, err := w.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := ReadLatestDecisionsForItems(r, []string{"a", "b", "a", "", "missing"})
		if err != nil {
			return err
		}
		if len(got) != 2 || got["a"].Reason != "new" || got["b"].Action != "dispatch" {
			t.Errorf("got %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The statusline polls this read, so the per-item lookup must stay on the item_id index.
func TestReadLatestDecisionsForItemsUsesItemIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(w *store.Tx) error {
		for _, q := range []string{
			`CREATE TABLE dispatches (decision_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, action TEXT NOT NULL, reason TEXT NOT NULL, dispatched_at INTEGER NOT NULL)`,
			`CREATE INDEX dispatches_item ON dispatches (item_id)`,
		} {
			if _, err := w.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`EXPLAIN QUERY PLAN `+latestDecisionsQuery(func(string) string { return "''" }, 2), "a", "b")
		if err != nil {
			return err
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan.WriteString(detail + "\n")
		}
		if !strings.Contains(plan.String(), "USING INDEX dispatches_item") {
			t.Errorf("decision lookup does not use dispatches_item:\n%s", plan.String())
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCapHoldsClassifyAsCapacityWaitsLikeAgentLimit(t *testing.T) {
	t.Parallel()
	items := []QueueItem{{ItemID: "item-a"}, {ItemID: "item-b"}}
	want := ClassifyQueue(items, map[string]ItemDecision{"item-a": {Action: "hold", Reason: "agent-limit"}})
	for _, reason := range []string{"backend-capped", "seat-capped", "work-capped"} {
		got := ClassifyQueue(items, map[string]ItemDecision{"item-a": {Action: "hold", Reason: reason}})
		if got.Runnable != want.Runnable || got.Held != want.Held {
			t.Errorf("%s partition runnable=%d held=%d, want agent-limit's runnable=%d held=%d", reason, got.Runnable, got.Held, want.Runnable, want.Held)
		}
	}
}
