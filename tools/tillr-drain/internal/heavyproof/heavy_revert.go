package heavyproof

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkland"
)

// RevertKind is one attributed landing's automatic revert, landed or not possible,
// keyed by the reverted landing's trunk commit.
const RevertKind = "drain.revert"

// RevertItemID is the landing id a revert of landing sha is recorded under.
func RevertItemID(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > trunkland.TrunkFixerIDLength {
		sha = sha[:trunkland.TrunkFixerIDLength]
	}
	return drainmodel.RevertItemPrefix + sha
}

// RevertPayload is the drain.revert event: what was reverted, why, and what became of it.
type RevertPayload struct {
	Landing        string                   `json:"landing"`
	ItemID         string                   `json:"item_id,omitempty"`
	RunID          string                   `json:"run_id,omitempty"`
	Tip            string                   `json:"tip"`
	Checks         []string                 `json:"checks"`
	RepairedChecks []storelog.RepairedCheck `json:"repaired_checks,omitempty"`
	CheckLogs      map[string]string        `json:"check_logs,omitempty"`
	// Result is "reverted", "dropped", or "not-possible".
	Result   string `json:"result"`
	Revert   string `json:"revert,omitempty"`
	Reason   string `json:"reason,omitempty"`
	StillRed bool   `json:"still_red,omitempty"`
}

// LandingOf is the landing row a trunk commit was made by.
type LandingOf struct{ ItemID, RunID, Kind, HeadSHA string }

// TipChecksPass reports whether every named failing check passes on sha.
// It stops as soon as any check still fails or fails to produce a verdict.
func TipChecksPass(ctx context.Context, sha string, ids []string, replay gatespans.HeavyReplay) (bool, error) {
	for _, id := range ids {
		red, err := replay(ctx, sha, id)
		if err != nil {
			return false, err
		}
		if red {
			return false, nil
		}
	}
	return true, nil
}

// ItemReturnStep moves a landed item back into the queue, with the reason on its record.
// ProcessSteps implements it through `tillr-item state`; a step set without it leaves
// the item landed, and the loop says so.
type ItemReturnStep interface {
	ReturnLanded(ctx context.Context, itemID, runID, reason string) error
}

// RequiredCheckStep judges one full-suite check on a candidate's checkout, outside the
// heavy runner's lock: the check a revert named, which the fast gate has shown it
// cannot see.
type RequiredCheckStep interface {
	JudgeRequired(ctx context.Context, dir, checkID, selector string) (gatespans.HeavyCheck, error)
}

// DisableTrailer marks the commit that lists the tests a trunk proof disabled. The author
// is the landing identity, so the commit is told apart by this trailer and by its
// `disable-main-` landing, never by who wrote it (design D-TPF9).
const DisableTrailer = heavy.DisableTrailer

// IsTrunkProofDisableCommit reports whether sha carries the DisableTrailer
// ("Tillr-Disabled-By") with a "trunk-proof" value, identifying an automated
// trunk-proof quarantine commit.
func IsTrunkProofDisableCommit(ctx context.Context, root, sha string) (bool, error) {
	return heavy.IsTrunkProofDisableCommit(ctx, root, sha)
}

// DisableItemID is the landing id the disabling commit of the proof of tip is recorded under.
func DisableItemID(tip string) string {
	tip = strings.TrimSpace(tip)
	if len(tip) > trunkland.TrunkFixerIDLength {
		tip = tip[:trunkland.TrunkFixerIDLength]
	}
	return drainmodel.DisableItemPrefix + tip
}

// DisabledByRun gathers the tests a proof run disabled, once each, in the order found.
func DisabledByRun(run gatespans.HeavyRun) []heavy.DisabledTest {
	var out []heavy.DisabledTest
	seen := map[string]bool{}
	for _, check := range run.Checks {
		for _, d := range check.Disabled {
			if !seen[d.Selector] {
				seen[d.Selector] = true
				out = append(out, d)
			}
		}
	}
	return out
}

type OpenFixerText struct{ ID, Text string }
