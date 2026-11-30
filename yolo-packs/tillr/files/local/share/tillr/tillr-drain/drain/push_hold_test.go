package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

// disabledListCommit commits a disabled-test list with n entries on the trunk.
func disabledListCommit(t *testing.T, root string, n int) string {
	t.Helper()
	entries := make([]string, 0, n)
	for i := 0; i < n; i++ {
		entries = append(entries, `{"selector":"check-`+string(rune('a'+i))+`","source":"hand"}`)
	}
	writeForkFile(t, filepath.Join(root, settings.DefaultDisabledTests), `{"version":1,"disabled":[`+strings.Join(entries, ",")+`]}`+"\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "disable")
	return runGit(t, root, "rev-parse", "HEAD")
}

func TestHoldWhileDisabledHoldsOnlyTheProvedCommitWithAList(t *testing.T) {
	p := newPushFixture(t)
	ctx := context.Background()
	root := p.f.root
	dest := "refs/heads/" + TrunkRef
	before := runGit(t, p.remote, "rev-parse", dest)

	// Off by default: a proved commit that lists two tests is pushed.
	listed := disabledListCommit(t, root, 2)
	runGit(t, root, "update-ref", GreenRef, listed)
	if green, err := p.l.pushGreenOnce(ctx, settings.Push{}); err != nil || green != listed {
		t.Fatalf("hold off: pushGreenOnce = (%s, %v), want a push of %s", green, err, listed)
	}
	if got := runGit(t, p.remote, "rev-parse", dest); got != listed {
		t.Fatalf("hold off: remote at %s, want %s", got, listed)
	}

	// On: the next proved commit still lists them, so it is held and names the count.
	next := ownerCommit(t, root, "next.txt")
	runGit(t, root, "update-ref", GreenRef, next)
	green, err := p.l.pushGreenOnce(ctx, settings.Push{HoldWhileDisabled: true})
	if green != next || err == nil || !strings.Contains(err.Error(), "2 disabled tests") {
		t.Fatalf("hold on: pushGreenOnce = (%s, %v), want a hold naming 2 disabled tests", green, err)
	}
	if got := runGit(t, p.remote, "rev-parse", dest); got != listed {
		t.Fatalf("hold on: remote moved to %s", got)
	}
	if before == listed {
		t.Fatal("fixture did not move the remote")
	}

	// The green pointer is not touched by the hold, and an emptied list releases it.
	if got := runGit(t, root, "rev-parse", GreenRef); got != next {
		t.Fatalf("green pointer = %s, want %s", got, next)
	}
	empty := disabledListCommit(t, root, 0)
	runGit(t, root, "update-ref", GreenRef, empty)
	if green, err := p.l.pushGreenOnce(ctx, settings.Push{HoldWhileDisabled: true}); err != nil || green != empty {
		t.Fatalf("empty list: pushGreenOnce = (%s, %v), want a push of %s", green, err, empty)
	}
}

func TestHeldPushIsRecordedAndReported(t *testing.T) {
	p := newPushFixture(t)
	listed := disabledListCommit(t, p.f.root, 1)
	runGit(t, p.f.root, "update-ref", GreenRef, listed)
	p.l.cfg.PostLanding.Push.HoldWhileDisabled = true
	var report strings.Builder
	p.l.cfg.Report = &report
	p.l.afterGreen(context.Background(), listed)
	waitAction(t, &p.l.pushAction)
	if ev := lastPushEvent(t, p.f); ev["kind"] != pushKindHeldDisabled {
		t.Fatalf("push event kind = %v, want %s: %+v", ev["kind"], pushKindHeldDisabled, ev)
	}
	if out := report.String(); !strings.Contains(out, "held") || !strings.Contains(out, "1 disabled test") {
		t.Fatalf("status line does not say the push is held with its count:\n%s", out)
	}
}
