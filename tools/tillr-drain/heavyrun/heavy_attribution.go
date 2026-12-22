package heavyrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
)

const HeavyAttributionsFile = "heavy-attributions.json"

// HeavyAttribution is one first-red episode reusable while the same failure persists.
type HeavyAttribution struct {
	CheckID  string   `json:"check_id"`
	Failure  string   `json:"failure"`
	Reads    []string `json:"reads,omitempty"`
	Base     string   `json:"base"`
	FirstRed string   `json:"first_red"`
	Tip      string   `json:"tip"`
}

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

// HeavyFailureFingerprint normalizes the concrete failure evidence before hashing it.
func HeavyFailureFingerprint(check HeavyCheck) string {
	logText := ""
	for _, ref := range []string{check.LogRef, check.LogPath} {
		if strings.TrimSpace(ref) == "" {
			continue
		}
		if raw, err := os.ReadFile(ref); err == nil {
			logText = string(raw)
			break
		}
	}
	line, ok := fixer.ExtractFailingLine(logText, check.Detail, "")
	if !ok {
		return ""
	}
	signature := []string{fixer.NormalizeFailureLine(line)}
	if detailLine, ok := fixer.ExtractFailingLine("", check.Detail, ""); ok {
		detailLine = fixer.NormalizeFailureLine(detailLine)
		if detailLine != "" && !slices.Contains(signature, detailLine) {
			signature = append(signature, detailLine)
		}
	}
	signature = slices.DeleteFunc(signature, func(line string) bool { return line == "" })
	if len(signature) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(signature, "\n")))
	return hex.EncodeToString(sum[:])
}

// ReadHeavyAttributions reads durable red episodes read-only for compatibility with existing
// files; unreadable or malformed state is absent. No proof path writes or forgets records.
func ReadHeavyAttributions(dir string) map[string]HeavyAttribution {
	out := map[string]HeavyAttribution{}
	raw, err := os.ReadFile(filepath.Join(dir, HeavyAttributionsFile))
	if err != nil || json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]HeavyAttribution{}
	}
	return out
}
