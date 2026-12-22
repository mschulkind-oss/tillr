package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// ephemeralRepeatRun routes one ephemeral tooling refusal for item-a through the store-level
// entry point, the producer of the RefusalNoOp and its EphemeralToolingEvidenceKey.
func ephemeralRepeatRun(t *testing.T, f refusalLoopFixture, l *Loop, runID, command, evidence string) Decision {
	t.Helper()
	d := Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: runID, ItemID: "item-a"}}
	if err := l.holdToolingDefect(context.Background(), d, Obstacle{Kind: ObstacleTooling, Fields: map[string]string{
		"COMMAND": command, "EVIDENCE": evidence,
	}}); err != nil {
		t.Fatalf("holdToolingDefect(%s): %v", runID, err)
	}
	// The reporting run ends as a normal exit, so the ending is a recorded terminal run.
	at := l.cfg.Now().Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}})
	})
	sr := readStoreRoute(t, f, runID, "item-a")
	if !sr.hasRefusal || sr.refusal.Step != RefusalNoOp || sr.refusal.Evidence != triage.EphemeralToolingEvidenceKey(command, evidence) {
		t.Fatalf("%s refusal = %+v, want RefusalNoOp with the ephemeral evidence key", runID, sr.refusal)
	}
	if sr.defects != 0 || sr.holds != 0 || sr.defectEdges != 0 || sr.waitsOnDef {
		t.Fatalf("%s: defects=%d holds=%d defectEdges=%d waitsOnDefect=%v, want 0/0/0/false", runID, sr.defects, sr.holds, sr.defectEdges, sr.waitsOnDef)
	}
	return d
}

// ephemeralRepeatRouted answers what readRepeatedEnding routes for d's latest ending.
func ephemeralRepeatRouted(t *testing.T, f refusalLoopFixture, l *Loop, d Decision) *secondFailure {
	t.Helper()
	var sf *secondFailure
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		sf, err = l.readRepeatedEnding(r, d)
		return err
	})
	return sf
}

// TestEphemeralToolingNormalizedRefusalIsRepeatedEnding drives two ephemeral refusals through
// the real producer. Their commands and transient evidence differ only in what
// normalization erases, so the second is the identical repeat of the first and escalates to
// design; a different normalized evidence key is not. Both first and repeated outcomes keep
// the D-ETO2 invariants: no defect item, no obstacle hold, and no defect wait.
func TestEphemeralToolingNormalizedRefusalIsRepeatedEnding(t *testing.T) {
	f, l := passFixture(t, "item-a")

	first := ephemeralRepeatRun(t, f, l, "run-eto2-a1", "grep  -rn  needle .", "open /tmp/tc-123-1: pid=44 failed")
	if sf := ephemeralRepeatRouted(t, f, l, first); sf != nil {
		t.Fatalf("the first ephemeral refusal was routed as a repeat: %+v", sf)
	}

	second := ephemeralRepeatRun(t, f, l, "run-eto2-a2", "grep -rn needle .", "open /tmp/tc-987-2: PID: 99 failed")
	sf := ephemeralRepeatRouted(t, f, l, second)
	if sf == nil || sf.current != "run-eto2-a2" || !strings.HasPrefix(sf.text, IdenticalRepeatPrefix) || !strings.Contains(sf.text, "run-eto2-a1") {
		t.Fatalf("the identical normalized ephemeral refusal was not routed as a repeat: %+v", sf)
	}

	other := ephemeralRepeatRun(t, f, l, "run-eto2-a3", "grep -rn needle .", "open /srv/data: permission denied")
	if sf := ephemeralRepeatRouted(t, f, l, other); sf != nil {
		t.Fatalf("distinct normalized evidence was routed as a repeat: %+v", sf)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var defects, holds int
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.obstacle-hold' AND object_id=?`, "item-a").Scan(&holds); err != nil {
			return err
		}
		if defects != 0 || holds != 0 {
			t.Fatalf("defects=%d holds=%d after repeats, want 0/0", defects, holds)
		}
		return nil
	})
}
