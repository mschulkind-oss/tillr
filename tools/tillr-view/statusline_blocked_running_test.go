package main

import (
	"fmt"
	"strings"
	"testing"

	runddl "github.com/mschulkind-oss/tillr-run/schema/ddl"
)

// TestStatuslineBlockedStateWithLiveRunIsNotBlocked pins TILLR-546: an item whose persisted
// state is still blocked while its run is live is running work, not a blocked count.
func TestStatuslineBlockedStateWithLiveRunIsNotBlocked(t *testing.T) {
	path := newEmptyStatuslineStore(t)
	execStatuslineStore(t, path,
		runddl.RunDDL,
		`INSERT INTO items (item_id, title, state, updated_at, rank) VALUES
			('running-blocked','Running blocked','in-queue',1,'a'),
			('idle-blocked','Idle blocked','in-queue',1,'b')`,
		`UPDATE items SET state = 'blocked' WHERE item_id IN ('running-blocked','idle-blocked')`,
		fmt.Sprintf(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at)
			VALUES ('run-live','running-blocked','lane-1','pi','running',%d,0)`, statuslineQueueNow.UnixMilli()),
		fmt.Sprintf(`INSERT INTO events (ts,kind,object_type,object_id,payload)
			VALUES (%d,'drain.build-started','build','drain-1','{"role":"drain","pid":1}')`, statuslineQueueNow.UnixMilli()))
	p := statuslineBoth(t, path)
	if p.Blocked != 1 || !strings.Contains(p.Text, " · 1 blocked") {
		t.Fatalf("want only the idle blocked item counted as blocked: %+v", p)
	}
}
