package main

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// viewBoardCounts reads one store through the view's own assembly, which is the path both
// read faces use.
func viewBoardCounts(t *testing.T, path string) boardCounts {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	defer s.Close()
	var counts boardCounts
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		domain, err := readStoreDomain(r)
		if err != nil {
			return err
		}
		counts = domain.boardCounts()
		return nil
	})
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return counts
}

// assertViewDispatchable checks the header's dispatchable figure, which is the drain's
// readiness rule applied to the store's rows.
func assertViewDispatchable(t *testing.T, path, when string, want int) {
	t.Helper()
	if got := viewBoardCounts(t, path).Dispatchable; got != want {
		t.Fatalf("%s: the view says %d dispatchable, want %d", when, got, want)
	}
}

func TestBoardCountsAndProjectItemStateCanonicalRunStates(t *testing.T) {
	t.Parallel()
	for _, liveState := range []string{"staged", "running", "stopping"} {
		items := []storeItem{{ItemID: "item-1", State: "in-queue"}}
		runs := []storeRun{{RunID: "run-1", ItemID: "item-1", State: liveState}}
		counts := boardCountsOf(items, runs, nil, nil, nil, nil, nil)
		if counts.RunsLive != 1 {
			t.Fatalf("state %q: RunsLive = %d, want 1", liveState, counts.RunsLive)
		}
		if counts.ByState["working"] != 1 {
			t.Fatalf("state %q: ByState[working] = %d, want 1", liveState, counts.ByState["working"])
		}
	}
	for _, termState := range []string{"succeeded", "failed", "interrupted", "cancelled"} {
		items := []storeItem{{ItemID: "item-1", State: "in-queue"}}
		runs := []storeRun{{RunID: "run-1", ItemID: "item-1", State: termState}}
		counts := boardCountsOf(items, runs, nil, nil, nil, nil, nil)
		if counts.RunsLive != 0 {
			t.Fatalf("state %q: RunsLive = %d, want 0", termState, counts.RunsLive)
		}
		if counts.ByState["in_queue"] != 1 {
			t.Fatalf("state %q: ByState[in_queue] = %d, want 1", termState, counts.ByState["in_queue"])
		}
	}
}
