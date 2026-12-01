package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
)

func TestHeavyRedCheckIsRevertedWhileTheProofContinues(t *testing.T) {
	var h *revertHarness
	var culprit, tip string
	earlyDone := make(chan struct{})
	first, seen := true, false
	var procSteps *ProcessSteps
	earlyDir := scratchUnderDurable(t)
	h = newRevertHarness(t, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		quick := HeavyCheck{CheckID: "quick", Result: "pass", Reads: []string{"a"}}
		if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
			quick.Result = "fail"
		}
		slow := HeavyCheck{CheckID: "slow", Result: "pass"}
		switch only {
		case "quick":
			return []HeavyCheck{quick}, nil
		case "slow":
			return []HeavyCheck{slow}, nil
		}
		heavyCheckEnded(ctx, quick)
		if first {
			first = false
			go func() {
				defer close(earlyDone)
				h.loop.handleDetachedHeavyEarly(context.Background(), procSteps, earlyDir, heavyrun.HeavyEarlyRequest{
					RequestID:  "early-1",
					TipSHA:     tip,
					LandingSHA: culprit,
					Checks:     []HeavyCheck{quick},
				})
			}()
			for until := time.Now().Add(hangGuard); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
				if rows := h.reverts(); len(rows) == 1 && rows[0].Result == "reverted" {
					seen = true
					break
				}
			}
			if green := heavyGit(t, h.root, "rev-parse", GreenRef); green != h.base {
				t.Errorf("green advanced during red proof: %s", green)
			}
		}
		heavyCheckEnded(ctx, slow)
		return []HeavyCheck{quick, slow}, nil
	})
	checksDir := filepath.Join(h.root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checksDir, "quick.json"), `{"id":"quick","scope":"tree","tier":"heavy","reads":["a"]}`)
	heavyGit(t, h.root, "add", "tools/gate/checks/quick.json")
	heavyGit(t, h.root, "commit", "-qm", "chore: declare quick check")
	h.base = heavyGit(t, h.root, "rev-parse", TrunkRef)
	heavyGit(t, h.root, "update-ref", GreenRef, h.base)
	gateBin := executable(t, `if [ -e a ]; then
  printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"quick","result":"fail","reads":["a"]}]}}\n'
else
  printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"quick","result":"pass","reads":["a"]}]}}\n'
fi`)
	procSteps = &ProcessSteps{
		Root:         h.root,
		LaneRoot:     h.loop.cfg.LaneRoot,
		Store:        h.path,
		HeavyGateBin: gateBin,
	}
	culprit = h.land("item-broke", "a", "broken")
	tip = h.land("item-later", "c", "unrelated")
	h.proof()
	<-earlyDone
	ans, ok := heavyrun.ReadHeavyEarlyAnswer(earlyDir)
	if !ok || ans.Error != "" || ans.Outcome.Reverted == "" {
		t.Fatalf("early answer = (%+v, %v), want reverted without error", ans, ok)
	}
	rows := h.reverts()
	if !seen || len(rows) != 1 || rows[0].Landing != culprit {
		t.Fatalf("seen before slow ended=%v, reverts=%+v", seen, rows)
	}
	if green := heavyGit(t, h.root, "rev-parse", GreenRef); green != rows[0].Revert || green != heavyGit(t, h.root, "rev-parse", TrunkRef) {
		t.Fatalf("green=%s, revert=%+v", green, rows[0])
	}
	if fixes := h.fixers(); len(fixes) != 0 {
		t.Fatalf("fixers=%v", fixes)
	}
}
