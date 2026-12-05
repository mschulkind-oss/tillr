package drain_test

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/store"
)

// The loop leases one writable store handle for its whole run, so the many opens its passes
// make share it. Negative control: without the lease in (*Loop).Run, every pass that opens
// the store while none is open makes a new writable pool and the count exceeds one.
func TestSharedStoreHandleLoopOpensOneWritablePoolAcrossPasses(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"), itemRecord("item_042", "in-queue"))
	gate := always(t, "gate", 0)
	land := always(t, "land", 0)
	verdict := always(t, "verdict", 0)
	var report strings.Builder
	loop := f.newLoopWith(t, 1, f.steps(t, gate, land, verdict),
		passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}}, &report)

	before := store.WritableOpens(f.store)
	secondBefore := store.SecondWriterOpens()
	result, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.Stop != drain.StopQueueDrained {
		t.Fatalf("the loop stopped %q, want %q: %s", result.Stop, drain.StopQueueDrained, result.Detail)
	}
	if got := store.WritableOpens(f.store) - before; got > 1 {
		t.Fatalf("the loop opened %d writable pools across its passes, want <= 1", got)
	}
	if got := store.SecondWriterOpens() - secondBefore; got != 0 {
		t.Fatalf("%d second writable pools opened while one was live", got)
	}
}
