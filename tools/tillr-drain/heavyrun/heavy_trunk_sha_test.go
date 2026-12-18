package heavyrun

import (
	"context"
	"testing"
)

// The ended fact of a green proof records the trunk tip read at the append.
func TestHeavyEndedFactRecordsTrunkSHA(t *testing.T) {
	t.Parallel()
	root, _ := heavyRepo(t)
	tip := heavyCommit(t, root, "trunk-sha-tip")
	storePath := initHeavyCPUStore(t)
	runner := heavyFixture(t, root, func(_ context.Context, _ string, _ string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "docs", Result: "pass", DurationMS: 50}}, nil
	})
	runner.Store = storePath
	if _, err := runner.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	facts := readHeavyProgressFacts(t, storePath)
	last := facts[len(facts)-1]
	if last.Phase != "ended" || last.Outcome != "green" || last.TipSHA != tip || last.TrunkSHA != tip {
		t.Fatalf("ended fact = %+v, want green with trunk_sha %s", last, tip)
	}
}

// A trunk that cannot be read leaves trunk_sha empty, so no tip is guessed.
func TestHeavyTrunkSHAEmptyWhenTrunkUnreadable(t *testing.T) {
	t.Parallel()
	root, _ := heavyRepo(t)
	p := &heavyStoreProgress{runner: HeavyRunner{Root: root, Trunk: "refs/heads/no-such-trunk"}}
	if got := p.readTrunkSHA(context.Background()); got != "" {
		t.Fatalf("readTrunkSHA = %q, want empty", got)
	}
}
