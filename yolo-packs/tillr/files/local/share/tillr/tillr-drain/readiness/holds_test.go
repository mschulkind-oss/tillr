package readiness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestContractHoldsExamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "contract", "readiness", "holds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		PassHolds []struct {
			Name     string       `json:"name"`
			Decision ItemDecision `json:"decision"`
			Expected PassHold     `json:"expected"`
		} `json:"pass_holds"`
		NoLaneHolds []struct {
			Name             string          `json:"name"`
			Place            int             `json:"place"`
			State            string          `json:"state"`
			UpdatedAtMS      int64           `json:"updated_at_ms"`
			IsComment        bool            `json:"is_comment"`
			IsExpress        bool            `json:"is_express"`
			LastLookedAt     int64           `json:"last_looked_at"`
			PassAt           int64           `json:"pass_at"`
			Offered          []string        `json:"offered"`
			Refused          map[string]bool `json:"refused"`
			Busy             map[string]bool `json:"busy"`
			Held             bool            `json:"held"`
			ExpectedReason   string          `json:"expected_reason"`
			ExpectedPosition string          `json:"expected_position"`
			ExpectedClass    string          `json:"expected_class"`
			ExpectedWhere    string          `json:"expected_where"`
			ExpectedWaiting  []string        `json:"expected_waiting_on"`
		} `json:"no_lane_holds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range doc.PassHolds {
		got := ResolvePassHold(tc.Decision)
		if !reflect.DeepEqual(got, tc.Expected) {
			t.Errorf("pass_holds[%s]: got %+v, want %+v", tc.Name, got, tc.Expected)
		}
	}
	for _, tc := range doc.NoLaneHolds {
		got, held := CheckNoLaneHold(tc.Place, tc.State, tc.UpdatedAtMS, tc.IsComment, tc.IsExpress, tc.LastLookedAt, tc.PassAt, tc.Offered, tc.Refused, tc.Busy)
		if held != tc.Held {
			t.Errorf("no_lane_holds[%s]: held=%v, want %v", tc.Name, held, tc.Held)
			continue
		}
		if !held {
			continue
		}
		if got.Reason != tc.ExpectedReason || got.Position != tc.ExpectedPosition || got.Class != tc.ExpectedClass || got.Where != tc.ExpectedWhere || !reflect.DeepEqual(got.WaitingOn, tc.ExpectedWaiting) {
			t.Errorf("no_lane_holds[%s]: got %+v", tc.Name, got)
		}
	}
}

func TestReadItemDecisionAndResolveHold(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(w *store.Tx) error {
		for _, q := range []string{
			`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
			`CREATE TABLE dispatches (decision_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, action TEXT NOT NULL, reason TEXT NOT NULL, dispatched_at INTEGER NOT NULL, lane_id TEXT, run_id TEXT, seat TEXT, pass_id TEXT, deferred_by TEXT)`,
			`INSERT INTO items VALUES ('item-a', 'in-queue')`,
			`INSERT INTO dispatches VALUES ('d1', 'item-a', 'hold', 'gate-failed', 1000, '', '', '', 'p1', '')`,
			`INSERT INTO dispatches VALUES ('d2', 'item-a', 'hold', 'trunk-foreign-identity', 1500, '', '', '', 'p2', '')`,
			`INSERT INTO dispatches VALUES ('d3', 'item-a', 'hold', 'gate-failed', 2000, '', '', '', 'p3', '')`,
		} {
			if _, err := w.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var dec ItemDecision
	var found bool
	var hv HoldView
	var holdOK bool
	var latest map[string]ItemDecision
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		dec, found, err = ReadItemDecision(r, "item-a", "", 0)
		if err != nil {
			return err
		}
		hv, holdOK, err = ResolveHold(r, "item-a", dec, false)
		if err != nil {
			return err
		}
		latest, err = ReadLatestDecisions(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !found || dec.DecisionID != "d3" || dec.SinceMS != 1000 {
		t.Fatalf("ReadItemDecision = (%+v, %v), want d3 since 1000", dec, found)
	}
	if !holdOK || hv.Class != "needs a cause" || hv.Where != "gate" || hv.CauseNote != "no cause statement" {
		t.Fatalf("ResolveHold = (%+v, %v)", hv, holdOK)
	}
	if got := latest["item-a"]; got.DecisionID != "d3" {
		t.Fatalf("ReadLatestDecisions = %+v", latest)
	}
}
