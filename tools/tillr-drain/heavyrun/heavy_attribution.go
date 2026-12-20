package heavyrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func (r HeavyRunner) requireCurrentTip(ctx context.Context, tip string) error {
	current, err := heavy.GitOutput(ctx, r.Root, "rev-parse", r.Trunk+"^{commit}")
	if err == nil && current != tip {
		return ErrHeavyTipMoved
	}
	return err
}

// CompletedHeavyRed returns a previously completed red verdict for the exact range.
// The verdict can be reused without replaying any historical commits.
func CompletedHeavyRed(dir, base, tip string) (HeavyRun, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "heavy.json"))
	if err != nil {
		return HeavyRun{}, false
	}
	var run HeavyRun
	ok := json.Unmarshal(raw, &run) == nil && run.BaseSHA == base && run.TipSHA == tip && run.Result == "red" && run.Detail == ""
	return run, ok
}
