package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	runddl "github.com/mschulkind-oss/tillr-run/schema/ddl"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDSTBugClass_PlannerAndStatuslineCapacityParity(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	now := statuslineQueueNow
	leaseUntil := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runddl.RunDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat,express) VALUES
			('worker','worker','in-queue',1,'build',0),
			('staged','staged','in-queue',1,'build',0),
			('dead','dead','in-queue',1,'build',0),
			('gate','gate','in-queue',1,'build',0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,seat) VALUES
			('live','worker','lane-live','pi','running',1,0,'build'),
			('staged-run','staged','lane-staged','pi','staged',1,0,'build'),
			('dead-run','dead','lane-dead','pi','exited',1,2,'build')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES
			('lane-live','leased','leased','live',?),
			('lane-staged','leased','leased','staged-run',?),
			('lane-dead','leased','leased','dead-run',?),
			('lane-expired','leased','leased','expired-run',?),
			('gate-lane','leased','examining','',NULL)`,
			leaseUntil, leaseUntil, leaseUntil, now.Add(-time.Hour).UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES
			('ordinary_lanes','5','operator','','owner'), ('express_lanes','0','operator','','owner')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var plannerOrdinary, plannerExpress, statusOrdinary, statusExpress readiness.CapacityPool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		plannerOrdinary, plannerExpress, err = readStatuslineCapacity(r, now, 5, 0)
		return err
	}); err != nil {
		t.Fatalf("capacity reader: %v", err)
	}
	payload := statuslineBoth(t, path)
	statusOrdinary, statusExpress = payload.OrdinaryCapacity, payload.ExpressCapacity
	if statusOrdinary != plannerOrdinary || statusExpress != plannerExpress {
		t.Fatalf("planner/statusline capacity differs: ordinary %+v/%+v express %+v/%+v", plannerOrdinary, statusOrdinary, plannerExpress, statusExpress)
	}
	want := readiness.CapacityPool{Workers: 1, Examining: 1, Reserved: 2, Occupied: 4, Limit: 5}
	if statusOrdinary != want {
		t.Fatalf("occupied capacity=%+v, want %+v (active runs, gate, and non-expired reservations counted once)", statusOrdinary, want)
	}
}
