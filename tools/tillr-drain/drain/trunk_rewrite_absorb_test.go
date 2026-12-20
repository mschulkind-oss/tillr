package drain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// newAlreadyAppliedFixture builds a trunk with one unrecorded local commit that adds
// localFile, then a remote whose history has moved on: upstream edits the remote file
// under the same name as the local change through upstream(remote). It returns the
// fixture and the local commit the loop observed before the pull.
func newAlreadyAppliedFixture(t *testing.T, localFile, localBody string, upstream func(t *testing.T, remote string)) (*pullFixture, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET state='blocked'`); return err })
	writeForkFile(t, filepath.Join(f.root, "x.txt"), "1\n2\n3\n4\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "base")
	remote := filepath.Join(filepath.Dir(f.root), "absorb-remote")
	runGit(t, f.root, "clone", "-q", f.root, remote)
	upstream(t, remote)
	for _, name := range []string{"r1.txt", "r2.txt", "r3.txt"} {
		writeForkFile(t, filepath.Join(remote, name), name+"\n")
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", name)
	}
	writeForkFile(t, filepath.Join(f.root, localFile), localBody)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "local change")
	local := runGit(t, f.root, "rev-parse", "HEAD")
	p := &pullFixture{f: f, l: l, remote: remote, old: []string{local}}
	historyPass(t, l, &p.result) // the loop observes the local tip before the pull
	return p, local
}

// A local commit that git pull --rebase drops because upstream already applies its edit,
// under a different patch id, is absorbed with no hold, and the proved pointer that sat on
// the dropped commit is deleted rather than carried.
func TestRebaseDropsLocalCommitTheTrunkAlreadyApplies(t *testing.T) {
	p, local := newAlreadyAppliedFixture(t, "x.txt", "1\ntwo\n3\n4\n", func(t *testing.T, remote string) {
		// Same edit on line 2, plus a change to line 4, so the patch id differs.
		writeForkFile(t, filepath.Join(remote, "x.txt"), "1\ntwo\n3\nfour\n")
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", "upstream fix and more")
	})
	f, l := p.f, p.l
	runGit(t, f.root, "update-ref", GreenRef, local)

	runGit(t, f.root, "pull", "--rebase", p.remote, "main")
	tip := runGit(t, f.root, "rev-parse", "HEAD")
	if tip == local || tip != runGit(t, p.remote, "rev-parse", "HEAD") {
		t.Fatalf("the pull did not drop the local commit: %s", tip)
	}

	historyPass(t, l, &p.result)
	if h := p.history(t); h.Lost != "" || h.Observed != tip {
		t.Fatalf("the already-applied rewrite was not absorbed: %+v", h)
	}
	for _, d := range mustPlan(t, l) {
		if d.decision.Action == ActionHold && strings.HasPrefix(d.decision.Reason, ReasonTrunkRewritten) {
			t.Fatalf("hold after an already-applied rewrite: %+v", d.decision)
		}
	}
	if n := p.mapped(t); n != 0 {
		t.Fatalf("an already-applied commit wrote %d trunk rewrites, want 0", n)
	}
	if g := runGit(t, f.root, "for-each-ref", "--format=%(objectname)", GreenRef); g != "" {
		t.Fatalf("the pointer on the dropped commit was carried to %s", g)
	}
}

// A local commit whose change the new tip does not hold is not absorbed: the loop still
// records the lost tip and holds the trunk.
func TestRewriteThatLosesALocalChangeStillHolds(t *testing.T) {
	p, local := newAlreadyAppliedFixture(t, "d.txt", "local only\n", func(t *testing.T, remote string) {
		writeForkFile(t, filepath.Join(remote, "upstream.txt"), "upstream\n")
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", "upstream")
	})
	runGit(t, p.f.root, "fetch", "-q", p.remote, "main")
	runGit(t, p.f.root, "reset", "-q", "--hard", "FETCH_HEAD")

	historyPass(t, p.l, &p.result)
	if h := p.history(t); h.Lost != local {
		t.Fatalf("a rewrite that loses a local change was absorbed: %+v", h)
	}
}
