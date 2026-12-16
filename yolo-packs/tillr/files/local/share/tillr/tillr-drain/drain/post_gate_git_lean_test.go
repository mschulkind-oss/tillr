package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPostGateReviewSkipsGitLeanCharter holds the git-lean charter's rule that it omits the
// post-gate loop: a backend policy naming a compliance seat must not launch readers.
func TestPostGateReviewSkipsGitLeanCharter(t *testing.T) {
	ctx := context.Background()
	p := newPGFixture(t, "item-a")
	p.l.cfg.Policy.Seats = map[string]string{
		reviewcheck.ReaderCompliance: "fixture",
		reviewcheck.ReaderReview:     "fixture",
	}
	steps := &recordingSteps{}
	p.l.cfg.Steps = steps
	p.l.cfg.PostGateReaders = nil

	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "config", "tillr", "charters", "git-lean", "definition.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		_, err := definition.SetTx(ctx, tx, raw)
		return err
	})

	head := p.commit(t, "add item-a notes", map[string]string{"notes/a.txt": "clean a\n"})
	candidate := p.candidate("item-a", "run-item-a-writer", p.base, head)
	advance, err := p.l.postGateReview(ctx, candidate, &LoopResult{})
	if err != nil || !advance {
		t.Fatalf("git-lean postGateReview = (%v, %v), want (true, nil) without readers", advance, err)
	}
	if items := steps.items(); len(items) != 0 {
		t.Fatalf("git-lean charter launched post-gate readers for %v", items)
	}
}
