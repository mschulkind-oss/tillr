package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

var _ = drain.Utility

// endedSave makes refs/tillr/ended/<run> holding one new file and records the save.
func endedSave(t *testing.T, root, storePath, run, itemID, file, body string) string {
	t.Helper()
	git(t, root, "switch", "-q", "-c", "side-"+run)
	if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", file)
	git(t, root, "commit", "-qm", "saved work")
	sha := strings.TrimSpace(git(t, root, "rev-parse", "HEAD"))
	git(t, root, "switch", "-q", "main")
	ref := preserved.EndedPrefix + run
	git(t, root, "update-ref", ref, sha)
	git(t, root, "branch", "-qD", "side-"+run)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	payload, _ := json.Marshal(preserved.EndedWorkSaved{RunID: run, ItemID: itemID, Ref: ref, Repository: root})
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: preserved.EndedKind, ObjectType: "run", ObjectID: &run, Payload: payload, At: time.Now().UTC()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return sha
}

func eventCount(t *testing.T, storePath, kind string) int {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := 0
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, kind)
		n = len(events)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDisposeEndedValidatesAndRecords(t *testing.T) {
	f := newLoopFixture(t, stub(t, "unused", "exit 0"))
	fixtureAt(t, f.store, itemRecord("item_a", "in-queue"), itemRecord("item_t", "in-queue"))
	sha := endedSave(t, f.root, f.store, "run-a", "item_a", "saved.txt", "one\n")
	base := []string{"dispose-ended", "run-a", "--root", f.root, "--store", f.store}
	for name, args := range map[string][]string{
		"wrong sha":      {"--sha", strings.Repeat("a", 40), "--disposition", "promote", "--target-item", "item_t"},
		"missing target": {"--sha", sha, "--disposition", "promote", "--target-item", "item_none"},
		"bad hold ref":   {"--sha", sha, "--disposition", "hold", "--hold-ref", "refs/heads/main"},
		"drop no reason": {"--sha", sha, "--disposition", "drop"},
	} {
		if code, out := invoke(t, append(append([]string{}, base...), args...)...); code == 0 {
			t.Fatalf("%s accepted: %s", name, out)
		}
	}
	if n := eventCount(t, f.store, "drain.ended-work-disposed"); n != 0 {
		t.Fatalf("refused calls recorded %d dispositions", n)
	}
	if code, out := invoke(t, append(base, "--sha", sha, "--disposition", "hold", "--hold-ref", "refs/tillr/held/run-a")...); code != 0 {
		t.Fatalf("hold exited %d: %s", code, out)
	}
	if got := strings.TrimSpace(git(t, f.root, "rev-parse", "refs/tillr/held/run-a")); got != sha {
		t.Fatalf("hold ref at %s, want %s", got, sha)
	}
	if n := eventCount(t, f.store, "drain.ended-work-disposed"); n != 1 {
		t.Fatalf("recorded %d dispositions", n)
	}
}

func TestSweepRefsEndedWorkLifecycle(t *testing.T) {
	f := newLoopFixture(t, stub(t, "unused", "exit 0"))
	fixtureAt(t, f.store, itemRecord("item_act", "in-queue"), itemRecord("item_nodisp", "in-queue"),
		itemRecord("item_prom", "in-queue"), itemRecord("item_hold", "in-queue"), itemRecord("item_trunk", "in-queue"),
		itemRecord("item_target", "in-queue"))
	act := endedSave(t, f.root, f.store, "run-act", "item_act", "act.txt", "a\n")
	nodisp := endedSave(t, f.root, f.store, "run-nodisp", "item_nodisp", "nodisp.txt", "b\n")
	prom := endedSave(t, f.root, f.store, "run-prom", "item_prom", "prom.txt", "c\n")
	hold := endedSave(t, f.root, f.store, "run-hold", "item_hold", "hold.txt", "d\n")
	trunk := endedSave(t, f.root, f.store, "run-trunk", "item_trunk", "trunk.txt", "e\n")
	for _, id := range []string{"item_nodisp", "item_prom", "item_hold", "item_trunk"} {
		closeFixtureItem(t, f.store, id)
	}
	dispose := func(run, sha string, extra ...string) {
		t.Helper()
		args := append([]string{"dispose-ended", run, "--root", f.root, "--store", f.store, "--sha", sha}, extra...)
		if code, out := invoke(t, args...); code != 0 {
			t.Fatalf("dispose %s exited %d: %s", run, code, out)
		}
	}
	dispose("run-prom", prom, "--disposition", "promote", "--target-item", "item_target")
	dispose("run-hold", hold, "--disposition", "hold", "--hold-ref", "refs/heads/recovery/run-hold")
	// The trunk takes the same bytes, with no disposition.
	if err := os.WriteFile(filepath.Join(f.root, "trunk.txt"), []byte("e\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, f.root, "add", "trunk.txt")
	git(t, f.root, "commit", "-qm", "land trunk.txt")

	sweep := []string{"sweep-refs", "--root", f.root, "--store", f.store}
	code, out := invoke(t, append(sweep, "--dry-run")...)
	if code != 0 {
		t.Fatalf("dry sweep exited %d: %s", code, out)
	}
	for _, want := range []string{
		"kept refs/tillr/ended/run-act (" + act + "): ended-work save; item active",
		"kept refs/tillr/ended/run-nodisp (" + nodisp + "): awaiting disposition",
		"kept refs/tillr/ended/run-prom (" + prom + "): promoted to item_target",
		"would remove refs/tillr/ended/run-hold (" + hold + ")",
		"would remove refs/tillr/ended/run-trunk (" + trunk + ")",
	} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	closeFixtureItem(t, f.store, "item_target")
	if code, out = invoke(t, sweep...); code != 0 {
		t.Fatalf("sweep exited %d: %s", code, out)
	}
	for run, want := range map[string]bool{"run-act": true, "run-nodisp": true, "run-prom": false, "run-hold": false, "run-trunk": false} {
		exists := strings.TrimSpace(git(t, f.root, "for-each-ref", "refs/tillr/ended/"+run)) != ""
		if exists != want {
			t.Fatalf("%s present=%t, want %t:\n%s", run, exists, want, out)
		}
	}
	if got := strings.TrimSpace(git(t, f.root, "rev-parse", "refs/heads/recovery/run-hold")); got != hold {
		t.Fatalf("recovery ref moved to %s", got)
	}
	if n := eventCount(t, f.store, "drain.ended-work-pruned"); n != 3 {
		t.Fatalf("recorded %d prune events, want 3", n)
	}
}

func reopenFixtureItem(t *testing.T, path, id string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Reopen(ctx, tx, id, "reopened for verification", "owner", time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDisposeEndedDropAuthorizationAndEvidence(t *testing.T) {
	f := newLoopFixture(t, stub(t, "unused", "exit 0"))
	fixtureAt(t, f.store, itemRecord("item_drop", "in-queue"))
	sha := endedSave(t, f.root, f.store, "run-drop", "item_drop", "build.log", "junk\n")
	base := []string{"dispose-ended", "run-drop", "--root", f.root, "--store", f.store}

	refused := map[string][]string{
		"wrong sha":           {"--sha", strings.Repeat("b", 40), "--disposition", "drop", "--by", "operator", "--reason", "build output", "--evidence", "git show --stat: 1 file"},
		"empty actor":         {"--sha", sha, "--disposition", "drop", "--by", "", "--reason", "build output", "--evidence", "git show --stat: 1 file"},
		"unauthorized whale":  {"--sha", sha, "--disposition", "drop", "--by", "whale", "--reason", "build output", "--evidence", "git show --stat: 1 file"},
		"unauthorized drain":  {"--sha", sha, "--disposition", "drop", "--by", "drain", "--reason", "build output", "--evidence", "git show --stat: 1 file"},
		"unauthorized worker": {"--sha", sha, "--disposition", "drop", "--by", "worker", "--reason", "build output", "--evidence", "git show --stat: 1 file"},
		"missing reason":      {"--sha", sha, "--disposition", "drop", "--by", "triage", "--evidence", "git show --stat: 1 file"},
		"whitespace reason":   {"--sha", sha, "--disposition", "drop", "--by", "triage", "--reason", "   ", "--evidence", "git show --stat: 1 file"},
		"missing evidence":    {"--sha", sha, "--disposition", "drop", "--by", "operator", "--reason", "build output"},
		"whitespace evidence": {"--sha", sha, "--disposition", "drop", "--by", "operator", "--reason", "build output", "--evidence", "  \t"},
		"drop with target":    {"--sha", sha, "--disposition", "drop", "--by", "operator", "--reason", "build output", "--evidence", "git show --stat: 1 file", "--target-item", "item_drop"},
		"drop with hold-ref":  {"--sha", sha, "--disposition", "drop", "--by", "operator", "--reason", "build output", "--evidence", "git show --stat: 1 file", "--hold-ref", "refs/tillr/held/x"},
	}
	for name, args := range refused {
		if code, out := invoke(t, append(append([]string{}, base...), args...)...); code == 0 {
			t.Fatalf("%s unexpectedly accepted: %s", name, out)
		}
	}
	if n := eventCount(t, f.store, endeddispose.DisposedKind); n != 0 {
		t.Fatalf("refused calls recorded %d dispositions", n)
	}

	for _, actor := range []string{"operator", "owner", "triage", "tillr-triage"} {
		args := append(append([]string{}, base...), "--sha", sha, "--disposition", "drop", "--by", actor, "--reason", "build output", "--evidence", "git show --stat "+sha[:7]+": build.log")
		if code, out := invoke(t, args...); code != 0 {
			t.Fatalf("authorized actor %s exited %d: %s", actor, code, out)
		}
	}
	if n := eventCount(t, f.store, endeddispose.DisposedKind); n != 4 {
		t.Fatalf("recorded %d dispositions, want 4", n)
	}
}

func TestSweepRefsDisposedDropLifecycle(t *testing.T) {
	f := newLoopFixture(t, stub(t, "unused", "exit 0"))
	fixtureAt(t, f.store, itemRecord("item_drop", "in-queue"), itemRecord("item_reopen", "in-queue"), itemRecord("item_stale", "in-queue"), itemRecord("item_unauth", "in-queue"))

	dropSHA := endedSave(t, f.root, f.store, "run-drop", "item_drop", "drop.log", "junk\n")
	reopenSHA := endedSave(t, f.root, f.store, "run-reopen", "item_reopen", "reopen.log", "junk\n")
	staleSHA := endedSave(t, f.root, f.store, "run-stale", "item_stale", "stale.log", "junk\n")
	unauthSHA := endedSave(t, f.root, f.store, "run-unauth", "item_unauth", "unauth.log", "junk\n")

	for _, id := range []string{"item_drop", "item_reopen", "item_stale", "item_unauth"} {
		closeFixtureItem(t, f.store, id)
	}

	disposeDrop := func(run, sha, by string) {
		t.Helper()
		args := []string{"dispose-ended", run, "--root", f.root, "--store", f.store, "--sha", sha, "--disposition", "drop", "--by", by, "--reason", "scratch output", "--evidence", "git show --stat " + sha[:7] + ": 1 log file"}
		if code, out := invoke(t, args...); code != 0 {
			t.Fatalf("dispose %s exited %d: %s", run, code, out)
		}
	}
	disposeDrop("run-drop", dropSHA, "triage")
	disposeDrop("run-reopen", reopenSHA, "operator")
	disposeDrop("run-stale", staleSHA, "operator")

	// Move run-stale ref to a different commit after the drop disposition was recorded.
	movedSHA := endedSave(t, f.root, f.store, "run-stale", "item_stale", "stale2.log", "new\n")
	if movedSHA == staleSHA {
		t.Fatal("expected moved SHA to differ")
	}

	// Reopen item_reopen before SweepRefs runs: D-EW1 requires retaining active/reopened items even with a drop disposition.
	reopenFixtureItem(t, f.store, "item_reopen")

	// Inject an unauthorized drop event directly to verify SweepRefs also enforces OQ-EW1.
	s, err := store.Open(context.Background(), f.store, true)
	if err != nil {
		t.Fatal(err)
	}
	unauthRun := "run-unauth"
	unauthPayload, _ := json.Marshal(endeddispose.Disposed{
		RunID: unauthRun, EndedSHA: unauthSHA, Disposition: endeddispose.Drop,
		By: "whale", Reason: "unverified", Evidence: "none",
	})
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: endeddispose.DisposedKind, ObjectType: "run", ObjectID: &unauthRun, Payload: unauthPayload, At: time.Now().UTC()})
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	sweep := []string{"sweep-refs", "--root", f.root, "--store", f.store}
	code, out := invoke(t, append(append([]string{}, sweep...), "--dry-run")...)
	if code != 0 {
		t.Fatalf("dry sweep exited %d: %s", code, out)
	}
	for _, want := range []string{
		"would remove refs/tillr/ended/run-drop (" + dropSHA + "): ended item's saved work disposed as drop by triage",
		"kept refs/tillr/ended/run-reopen (" + reopenSHA + "): ended-work save; item active",
		"kept refs/tillr/ended/run-stale (" + movedSHA + "): awaiting disposition",
		"kept refs/tillr/ended/run-unauth (" + unauthSHA + "): awaiting valid drop disposition",
	} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}

	if code, out = invoke(t, sweep...); code != 0 {
		t.Fatalf("sweep exited %d: %s", code, out)
	}
	for run, wantPresent := range map[string]bool{
		"run-drop":   false,
		"run-reopen": true,
		"run-stale":  true,
		"run-unauth": true,
	} {
		exists := strings.TrimSpace(git(t, f.root, "for-each-ref", "refs/tillr/ended/"+run)) != ""
		if exists != wantPresent {
			t.Fatalf("%s present=%t, want %t:\n%s", run, exists, wantPresent, out)
		}
	}

	// Verify drain.ended-work-pruned carries prune_reason = "disposed-drop" and ended_sha = dropSHA.
	sr, err := store.OpenRead(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()
	if err := sr.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, endeddispose.PrunedKind)
		if err != nil {
			return err
		}
		if len(events) != 1 {
			t.Fatalf("got %d pruned events, want 1", len(events))
		}
		var p endeddispose.Pruned
		if err := json.Unmarshal(events[0].Payload, &p); err != nil {
			return err
		}
		if p.RunID != "run-drop" || p.EndedSHA != dropSHA || p.PruneReason != endeddispose.ReasonDisposedDrop {
			t.Fatalf("unexpected pruned payload: %+v", p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Once the reopened item closes again, SweepRefs prunes it with disposed-drop.
	closeFixtureItem(t, f.store, "item_reopen")
	if code, out = invoke(t, sweep...); code != 0 {
		t.Fatalf("second sweep exited %d: %s", code, out)
	}
	if exists := strings.TrimSpace(git(t, f.root, "for-each-ref", "refs/tillr/ended/run-reopen")) != ""; exists {
		t.Fatalf("run-reopen still present after closing:\n%s", out)
	}
}
