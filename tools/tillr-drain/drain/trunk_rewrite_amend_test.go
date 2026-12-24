package drain

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// amendFixture leaves a trunk whose tip is an operator's hand-made documentation commit
// the loop has observed: the state in which `git commit --amend` replaces that tip.
func amendFixture(t *testing.T) (*pullFixture, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET state='blocked'`); return err })
	writeForkFile(t, filepath.Join(f.root, "roadmap.md"), "# Roadmap\n\nSee docs/design/flow.md.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: point the roadmap at the flow design")
	lost := runGit(t, f.root, "rev-parse", "HEAD")
	p := &pullFixture{f: f, l: l, old: []string{lost}}
	historyPass(t, l, &p.result)
	return p, lost
}

func amendRoadmap(t *testing.T, root string, args ...string) string {
	t.Helper()
	writeForkFile(t, filepath.Join(root, "roadmap.md"), "# Roadmap\n\nSee [the flow design](docs/design/flow.md).\n")
	runGit(t, root, "add", ".")
	runGit(t, root, append([]string{"commit", "-q", "--amend", "--no-edit"}, args...)...)
	return runGit(t, root, "rev-parse", "HEAD")
}

// TILLR-496: an operator amended their own trunk commit to make a reference a Markdown
// link, then committed on top. No landing was lost, so the loop maps the commit to its
// amendment and goes on. The proof of the old tree is dropped, not moved to the new one.
func TestAmendedHandMadeTrunkCommitIsAbsorbed(t *testing.T) {
	p, lost := amendFixture(t)
	f := p.f
	runGit(t, f.root, "update-ref", GreenRef, lost)
	amended := amendRoadmap(t, f.root)
	writeForkFile(t, filepath.Join(f.root, "later.txt"), "later\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "later")
	tip := runGit(t, f.root, "rev-parse", "HEAD")

	historyPass(t, p.l, &p.result)
	if h := p.history(t); h.Lost != "" || h.Observed != tip {
		t.Fatalf("the amend was not absorbed: %+v", h)
	}
	for _, d := range mustPlan(t, p.l) {
		if d.decision.Action == ActionHold && strings.HasPrefix(d.decision.Reason, ReasonTrunkRewritten) {
			t.Fatalf("hold after an absorbed amend: %+v", d.decision)
		}
	}
	if now, _, err := rewriteTranslate(t.Context(), f.root, lost, tip); err != nil || now != amended {
		t.Fatalf("the amended commit resolves to %q, %v; want %s", now, err, amended)
	}
	if g := runGit(t, f.root, "for-each-ref", "--format=%(objectname)", GreenRef); g != "" {
		t.Fatalf("the proof moved to a tree it was not run on: %s", g)
	}
	if pin := runGit(t, f.root, "rev-parse", acceptedTrunkPrefix+lost); pin != lost {
		t.Fatalf("the replaced commit is not pinned: %s", pin)
	}
}

// A candidate built on the commit before it was amended lands, and keeps the amendment.
func TestCandidateBuiltBeforeAnAmendKeepsTheAmendment(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	writeForkFile(t, filepath.Join(f.root, "roadmap.md"), "# Roadmap\n\nSee docs/design/flow.md.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: point the roadmap at the flow design")
	lost := runGit(t, f.root, "rev-parse", "HEAD")
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = steps
	if _, err := l.observeTrunk(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	historyCandidate(t, f, l, lost)
	amendRoadmap(t, f.root)
	var result LoopResult
	historyPass(t, l, &result)
	if result.Landed != 1 || steps.lands != 1 {
		t.Fatalf("the amend stopped the landing: %+v / %+v", result, steps)
	}
	if body := runGit(t, f.root, "show", "HEAD:roadmap.md"); !strings.Contains(body, "[the flow design]") {
		t.Fatalf("the landing reverted the amendment: %s", body)
	}
	runGit(t, f.root, "cat-file", "-e", "HEAD:candidate.txt")
}

// Only an amend of a commit nobody landed is absorbed. An amended landing, a commit by
// another hand, and a replacement that drops a file each keep the hold.
func TestRewriteThatIsNotAHandMadeAmendStillHolds(t *testing.T) {
	for name, rewrite := range map[string]func(t *testing.T, p *pullFixture, lost string){
		"recorded landing": func(t *testing.T, p *pullFixture, lost string) {
			fixtureWrite(t, p.f, func(tx *store.Tx) error { return recordFixtureLanding(tx, "item-a", "run-a", lost, 1) })
			amendRoadmap(t, p.f.root)
		},
		"another author": func(t *testing.T, p *pullFixture, _ string) {
			amendRoadmap(t, p.f.root, "--author", "Other <other@example.invalid>")
		},
		"another message": func(t *testing.T, p *pullFixture, _ string) {
			amendRoadmap(t, p.f.root, "-m", "something else")
		},
		"dropped file": func(t *testing.T, p *pullFixture, _ string) {
			runGit(t, p.f.root, "rm", "-q", "--cached", "roadmap.md")
			writeForkFile(t, filepath.Join(p.f.root, "other.md"), "other\n")
			runGit(t, p.f.root, "add", "other.md")
			runGit(t, p.f.root, "commit", "-q", "--amend", "--no-edit")
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, lost := amendFixture(t)
			rewrite(t, p, lost)
			historyPass(t, p.l, &p.result)
			if h := p.history(t); h.Lost != lost {
				t.Fatalf("the rewrite was absorbed: %+v", h)
			}
			if n := p.mapped(t); n != 0 {
				t.Fatalf("a refused rewrite mapped %d commits", n)
			}
		})
	}
}
