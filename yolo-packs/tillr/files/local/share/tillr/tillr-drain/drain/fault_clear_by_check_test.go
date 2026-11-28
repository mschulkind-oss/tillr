package drain

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// faultClearedByCheckFixture raises a gate-failed fault on item-fc recording faultCommit,
// naming checks, and a heavy proof of "chk-a" on the trunk tip a minute later.
func faultClearedByCheckFixture(t *testing.T, checks string, advance bool) (*Loop, refusalLoopFixture, string) {
	t.Helper()
	f, l := oqgp7Fixture(t, "item-fc")
	faultCommit := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-fc", Reason: "gate-failed", Detail: "red",
			ClearKind: "check-and-commit", ClearChecks: checks, ClearCommit: faultCommit})
		return err
	})
	if advance {
		runGit(t, f.root, "commit", "--allow-empty", "-qm", "later")
	}
	proofCommit := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", "refs/tillr/green", proofCommit)
	dir, err := heavyDirectory(context.Background(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	writeGreenProofJSON(t, dir, proofCommit, []string{"chk-a"}, l.cfg.Now().UTC().Add(time.Minute))
	return l, f, proofCommit
}

func clearedEvents(t *testing.T, f refusalLoopFixture) []map[string]any {
	t.Helper()
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []map[string]any
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, itemFaultClearedKind)
		for _, e := range evs {
			m := map[string]any{}
			if err := json.Unmarshal(e.Payload, &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFaultClearedByCheckClearsWhenProofContainsCommit(t *testing.T) {
	l, f, proofCommit := faultClearedByCheckFixture(t, "chk-a", true)
	if err := l.clearProvedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := clearedEvents(t, f)
	if len(got) != 1 || got[0]["by"] != "drain" || got[0]["proof_commit"] != proofCommit {
		t.Fatalf("cleared events = %v, want one by drain proving %s", got, proofCommit)
	}
	if c, _ := got[0]["proof_checks"].([]any); len(c) != 1 || c[0] != "chk-a" {
		t.Fatalf("proof_checks = %v", got[0]["proof_checks"])
	}
}

func TestFaultClearedByCheckKeepsFaultWhenCheckMissing(t *testing.T) {
	l, f, _ := faultClearedByCheckFixture(t, "chk-a,chk-b", true)
	if err := l.clearProvedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := clearedEvents(t, f); len(got) != 0 {
		t.Fatalf("cleared = %v, want none", got)
	}
}

func TestFaultClearedByCheckKeepsFaultWhenProofLacksCommit(t *testing.T) {
	l, f, _ := faultClearedByCheckFixture(t, "chk-a", false)
	// The proved commit is the old tip; raise a fault whose commit is newer than it.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "newer")
	newer := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-fc", Reason: "stage-failed", Detail: "red",
			ClearKind: "check-and-commit", ClearChecks: "chk-a", ClearCommit: newer})
		return err
	})
	if err := l.clearProvedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := clearedEvents(t, f); len(got) != 0 {
		t.Fatalf("cleared = %v, want none", got)
	}
}
