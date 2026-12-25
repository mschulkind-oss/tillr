// Architecture and invariants: docs/reference/trunk-proof-quarantine-cascade.md
package heavycadence

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

const CadenceFile = "heavy-cadence.json"

const RedChecksUnproved = "red-checks-unproved"

// State records the last completed heavy-suite run for cadence evaluation.
type State struct {
	LastRunAt  time.Time `json:"last_run_at,omitempty"`
	LastTipSHA string    `json:"last_tip_sha,omitempty"`
	LastResult string    `json:"last_result,omitempty"`
}

// ReadState reads heavy-cadence.json from dir, returning zero State when absent.
func ReadState(dir string) (State, error) {
	if dir == "" {
		return State{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, CadenceFile))
	if os.IsNotExist(err) {
		return State{}, nil
	}
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, fmt.Errorf("decoding %s: %w", CadenceFile, err)
	}
	return st, nil
}

// WriteState atomically writes heavy-cadence.json in dir.
func WriteState(dir string, st State) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, CadenceFile+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, filepath.Join(dir, CadenceFile))
}

// ShouldRun reports whether a heavy-suite proof is due at tipSHA.
func ShouldRun(
	ctx context.Context,
	root string,
	policy testbudgets.HeavyCadencePolicy,
	st State,
	greenSHA, tipSHA string,
	redChecksCleared bool,
	now time.Time,
) (bool, string, error) {
	if tipSHA == "" || tipSHA == greenSHA {
		return false, "at-green", nil
	}
	if skip, err := heavy.IsTrunkProofDisableCommit(ctx, root, tipSHA); err == nil && skip {
		return false, "trunk-proof-disable-commit", nil
	}
	if st.LastResult == "red" {
		if redChecksCleared && st.LastTipSHA != tipSHA {
			return true, "red-checks-cleared", nil
		}
		return false, RedChecksUnproved, nil
	}
	if !policy.Enabled() {
		return true, "every-landing", nil
	}
	if st.LastTipSHA == tipSHA {
		return false, "already-judged-tip", nil
	}
	if policy.IntervalMinutes > 0 {
		interval := time.Duration(policy.IntervalMinutes) * time.Minute
		if st.LastRunAt.IsZero() || now.Sub(st.LastRunAt) >= interval {
			return true, "interval-elapsed", nil
		}
	}
	if policy.CommitThreshold > 0 {
		since := st.LastTipSHA
		if since == "" {
			since = greenSHA
		}
		count, err := firstParentCommitCount(ctx, root, since, tipSHA)
		if err != nil {
			// If history was rewritten or base is unreachable, allow the run rather than wedging.
			return true, "commit-count-unavailable", nil
		}
		if count >= policy.CommitThreshold {
			return true, "commit-threshold", nil
		}
	}
	return false, "cadence-not-due", nil
}

func firstParentCommitCount(ctx context.Context, root, since, tip string) (int64, error) {
	if root == "" {
		return 0, fmt.Errorf("missing root")
	}
	rev := tip
	if since != "" {
		rev = since + ".." + tip
	}
	out, err := heavy.GitOutput(ctx, root, "rev-list", "--first-parent", "--count", rev)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
}
