package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// squashFixture leaves a trunk whose history moved on after the loop observed the local
// tip: the upstream squashed both local commits into one different patch, and then added
// three commits. Each local commit is applied upstream, so a pull --rebase drops both.
func squashFixture(t *testing.T) (*pullFixture, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET state='blocked'`); return err })
	writeForkFile(t, filepath.Join(f.root, "x.txt"), "1\n2\n3\n4\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base")
	remote := filepath.Join(filepath.Dir(f.root), "squash-remote")
	runGit(t, f.root, "clone", "-q", f.root, remote)
	writeForkFile(t, filepath.Join(remote, "a.txt"), "a\n")
	writeForkFile(t, filepath.Join(remote, "b.txt"), "b\n")
	runGit(t, remote, "add", ".")
	runGit(t, remote, "commit", "-qm", "squashed a and b")
	for _, name := range []string{"r1.txt", "r2.txt", "r3.txt"} {
		writeForkFile(t, filepath.Join(remote, name), name+"\n")
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", name)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		writeForkFile(t, filepath.Join(f.root, name), strings.TrimSuffix(name, ".txt")+"\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "local "+name)
	}
	local := runGit(t, f.root, "rev-parse", "HEAD")
	p := &pullFixture{f: f, l: l, remote: remote, old: []string{local}}
	historyPass(t, l, &p.result)
	return p, local
}

// Equal trees do not make a commit a message-only rewrite. Two local commits that the
// trunk applied in one squashed patch are absorbed: each replays as a no-op onto the tip,
// although the last one has the tip's tree.
func TestSquashedUpstreamAbsorbsEqualTreeLocalCommits(t *testing.T) {
	p, local := squashFixture(t)
	runGit(t, p.f.root, "pull", "--rebase", p.remote, "main")
	tip := runGit(t, p.f.root, "rev-parse", "HEAD")
	if tip == local {
		t.Fatal("the pull did not rewrite")
	}
	if remoteTip := runGit(t, p.remote, "rev-parse", "HEAD"); tip != remoteTip {
		t.Fatalf("the local commits were not dropped: tip %s, remote %s", tip, remoteTip)
	}
	historyPass(t, p.l, &p.result)
	if h := p.history(t); h.Lost != "" || h.Observed != tip {
		t.Fatalf("the squashed rewrite was not absorbed: %+v", h)
	}
	for _, d := range mustPlan(t, p.l) {
		if d.decision.Action == ActionHold && strings.HasPrefix(d.decision.Reason, ReasonTrunkRewritten) {
			t.Fatalf("hold after a squashed rewrite: %+v", d.decision)
		}
	}
	if n := p.mapped(t); n != 0 {
		t.Fatalf("already-applied commits wrote %d trunk rewrites, want 0", n)
	}
}

// A recorded trunk landing is never absorbed as already applied, even when the trunk holds
// its change under a different patch id: the hold stays.
func TestAlreadyAppliedRecordedLandingStillHolds(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET state='blocked'`); return err })
	writeForkFile(t, filepath.Join(f.root, "x.txt"), "1\n2\n3\n4\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base")
	remote := filepath.Join(filepath.Dir(f.root), "landing-remote")
	runGit(t, f.root, "clone", "-q", f.root, remote)
	writeForkFile(t, filepath.Join(remote, "x.txt"), "1\ntwo\n3\n4\n")
	writeForkFile(t, filepath.Join(remote, "other.txt"), "other\n")
	runGit(t, remote, "add", ".")
	runGit(t, remote, "commit", "-qm", "upstream fix and other")
	writeForkFile(t, filepath.Join(f.root, "x.txt"), "1\ntwo\n3\n4\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "landed fix")
	local := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error { return recordFixtureLanding(tx, "item-a", "run-a", local, 1) })
	p := &pullFixture{f: f, l: l, remote: remote, old: []string{local}}
	historyPass(t, l, &p.result)

	runGit(t, f.root, "pull", "--rebase", remote, "main")
	historyPass(t, l, &p.result)
	if h := p.history(t); h.Lost != local {
		t.Fatalf("a recorded landing was absorbed as already applied: %+v", h)
	}
}

// One lost commit that the trunk does not hold keeps the whole rewrite held, even when the
// other lost commit is already applied. A recorded landing that resolves through an earlier
// rewrite to the new tip counts as recorded, so the check does not absorb the set.
func TestAlreadyAppliedCheckIsAllOrNothing(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET state='blocked'`); return err })
	writeForkFile(t, filepath.Join(f.root, "x.txt"), "1\n2\n3\n4\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base")
	remote := filepath.Join(filepath.Dir(f.root), "allornothing-remote")
	runGit(t, f.root, "clone", "-q", f.root, remote)
	writeForkFile(t, filepath.Join(f.root, "s.txt"), "s\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "[skip ci] landed s")
	landed := runGit(t, f.root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "d.txt"), "local\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "local d")
	local := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error { return recordFixtureLanding(tx, "item-a", "run-s", landed, 1) })
	// The upstream applies both changes under a shape neither commit has.
	writeForkFile(t, filepath.Join(remote, "s.txt"), "s\n")
	writeForkFile(t, filepath.Join(remote, "d.txt"), "local\n")
	writeForkFile(t, filepath.Join(remote, "extra.txt"), "extra\n")
	runGit(t, remote, "add", ".")
	runGit(t, remote, "commit", "-qm", "upstream s, d and extra")
	p := &pullFixture{f: f, l: l, remote: remote, old: []string{landed, local}}
	historyPass(t, l, &p.result)

	runGit(t, f.root, "pull", "--rebase", remote, "main")
	tip := runGit(t, f.root, "rev-parse", "HEAD")
	// The landing resolves through a rewrite recorded earlier to the new tip.
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO trunk_rewrites(old_sha,new_sha,recorded_at,evidence) VALUES(?,?,?,'test')`, landed, tip, "2026-12-20T00:00:00-05:00")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	historyPass(t, l, &p.result)
	if h := p.history(t); h.Lost == "" {
		t.Fatalf("a rewrite with a landing and an unmatched commit was absorbed: %+v", h)
	}
}

// With a known repair map passed in, the already-applied check does not run, so the
// rewrite stays held and the map decides the lost range.
func TestRepairMapSuppressesAlreadyAppliedCheck(t *testing.T) {
	p, local := newAlreadyAppliedFixture(t, "x.txt", "1\ntwo\n3\n4\n", func(t *testing.T, remote string) {
		writeForkFile(t, filepath.Join(remote, "x.txt"), "1\ntwo\n3\nfour\n")
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", "upstream fix and more")
	})
	runGit(t, p.f.root, "pull", "--rebase", p.remote, "main")
	tip := runGit(t, p.f.root, "rev-parse", "HEAD")
	known := &rewriteAbsorption{Lost: local, Tip: tip, Pairs: map[string]string{}}
	if _, err := p.l.observeTrunkWith(context.Background(), "", known); err != nil {
		t.Fatal(err)
	}
	if h := p.history(t); h.Lost != local {
		t.Fatalf("a known repair map let the already-applied check absorb: %+v", h)
	}
}

// The field case with a patch-identical upstream commit is still absorbed by the patch-id
// pass, with no hold.
func TestRebaseDropsLocalCommitTheTrunkAppliesIdentically(t *testing.T) {
	p, _ := newAlreadyAppliedFixture(t, "x.txt", "1\ntwo\n3\n4\n", func(t *testing.T, remote string) {
		writeForkFile(t, filepath.Join(remote, "x.txt"), "1\ntwo\n3\n4\n")
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", "upstream fix")
	})
	runGit(t, p.f.root, "pull", "--rebase", p.remote, "main")
	historyPass(t, p.l, &p.result)
	if h := p.history(t); h.Lost != "" {
		t.Fatalf("a patch-identical rewrite was held: %+v", h)
	}
}
