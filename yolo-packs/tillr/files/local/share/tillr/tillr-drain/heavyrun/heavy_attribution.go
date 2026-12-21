package heavyrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/checkresult"
)

const HeavyAttributionsFile = "heavy-attributions.json"

type freshHeavyAttributionKey struct{}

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

// ReadHeavyAttributions reads durable red episodes; unreadable or malformed state is absent.
func ReadHeavyAttributions(dir string) map[string]HeavyAttribution {
	out := map[string]HeavyAttribution{}
	raw, err := os.ReadFile(filepath.Join(dir, HeavyAttributionsFile))
	if err != nil || json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]HeavyAttribution{}
	}
	return out
}

func writeHeavyAttributions(dir string, records map[string]HeavyAttribution) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, HeavyAttributionsFile), append(raw, '\n'), 0o644)
}

// WriteHeavyAttribution records one check episode in the shared attribution cache.
func WriteHeavyAttribution(dir string, attribution HeavyAttribution) error {
	if attribution.CheckID == "" {
		return nil
	}
	records := ReadHeavyAttributions(dir)
	records[attribution.CheckID] = attribution
	return writeHeavyAttributions(dir, records)
}

func normalizedReads(reads []string) []string {
	out := append([]string(nil), reads...)
	sort.Strings(out)
	return slices.Compact(out)
}

func (r HeavyRunner) episodeRange(ctx context.Context, base, tip string) ([]string, error) {
	commits, err := heavyFirstParentCommits(ctx, r.Root, base, tip)
	if err != nil {
		return nil, err
	}
	return commits, nil
}

func reusableHeavyAttribution(ctx context.Context, r HeavyRunner, prior HeavyAttribution, failure, base, tip string, reads []string) bool {
	if failure == "" || prior.Failure != failure || prior.Base != base || !slices.Equal(normalizedReads(prior.Reads), normalizedReads(reads)) {
		return false
	}
	commits, err := r.episodeRange(ctx, base, tip)
	if err != nil {
		return false
	}
	first, provedTip := -1, -1
	for i, sha := range commits {
		if sha == prior.FirstRed {
			first = i
		}
		if sha == prior.Tip {
			provedTip = i
		}
	}
	return first >= 0 && provedTip >= 0 && first <= provedTip
}

func (r HeavyRunner) replayFirstRed(ctx context.Context, dir, sha string, check HeavyCheck) (bool, error) {
	if red, ok := ReadHeavyReplay(dir, sha, check.CheckID); ok {
		return red, nil
	}
	red, err := r.Replay(ctx, sha, check.CheckID, "locating the first red landing")
	if err == nil {
		err = SaveHeavyReplay(dir, sha, check.CheckID, red)
	}
	return red, err
}

// SearchFirstRed bisects the first-parent range once an episode has no reusable attribution.
func (r HeavyRunner) SearchFirstRed(ctx context.Context, dir, base, tip string, check HeavyCheck) (string, error) {
	commits, err := r.episodeRange(ctx, base, tip)
	if err != nil || len(commits) == 0 {
		return "", err
	}
	lo, hi := 0, len(commits)-1
	first := -1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		red, replayErr := r.replayFirstRed(ctx, dir, commits[mid], check)
		if replayErr != nil {
			return "", replayErr
		}
		if red {
			first = mid
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	if first < 0 {
		return "", nil
	}
	return commits[first], nil
}

// FindFirstRed reuses a matching red episode or attributes the first red commit once.
func (r HeavyRunner) FindFirstRed(ctx context.Context, run HeavyRun, check HeavyCheck) (string, error) {
	// A timed-out pinned test is not a reusable scalar failure to replay solo:
	// rerunning it can hang for the whole timeout again. Keep it attributed to the
	// proved tip and let the next whole proof supersede or repeat the timeout.
	if check.GoTimedOut {
		return "", nil
	}
	failure := HeavyFailureFingerprint(check)
	if failure == "" || r.Root == "" || run.BaseSHA == "" || run.TipSHA == "" {
		return "", nil
	}
	dir, err := HeavyDirectory(ctx, r.Root)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	records := ReadHeavyAttributions(dir)
	fresh, _ := ctx.Value(freshHeavyAttributionKey{}).(bool)
	if prior, ok := records[check.CheckID]; ok && !fresh && reusableHeavyAttribution(ctx, r, prior, failure, run.BaseSHA, run.TipSHA, check.Reads) {
		return prior.FirstRed, nil
	}
	first, err := r.SearchFirstRed(ctx, dir, run.BaseSHA, run.TipSHA, check)
	if err != nil || first == "" {
		if err == nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return first, err
	}
	records[check.CheckID] = HeavyAttribution{
		CheckID: check.CheckID, Failure: failure, Reads: normalizedReads(check.Reads),
		Base: run.BaseSHA, FirstRed: first, Tip: run.TipSHA,
	}
	if err := writeHeavyAttributions(dir, records); err != nil {
		return "", err
	}
	return first, nil
}

// ForgetGreenAttributions drops exact-check episodes and named go-test episodes whose
// parent suite passed, while failed evidence remains reusable.
func (r HeavyRunner) ForgetGreenAttributions(ctx context.Context, run HeavyRun) error {
	dir, err := HeavyDirectory(ctx, r.Root)
	if err != nil {
		return err
	}
	records := ReadHeavyAttributions(dir)
	if len(records) == 0 {
		return nil
	}
	passed := map[string]bool{}
	disabled := map[string]bool{}
	for _, check := range run.Checks {
		if classifyCheckCtx(ctx, checkresult.Observation{Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result}).Outcome == checkresult.Pass {
			passed[check.CheckID] = true
		}
		for _, entry := range check.Disabled {
			disabled[entry.Selector] = true
		}
	}
	changed := false
	for id := range records {
		forget := passed[id]
		if disabled[id] {
			forget = false
			continue
		}
		if !forget {
			for _, suite := range fixer.GoSuiteProofIDs(id) {
				if passed[suite] {
					forget = true
					break
				}
			}
		}
		if forget {
			delete(records, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return writeHeavyAttributions(dir, records)
}
