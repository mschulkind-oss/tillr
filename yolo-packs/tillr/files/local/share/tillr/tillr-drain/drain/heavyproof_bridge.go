package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-drain/redcap"
)

// Types, constants and values re-exported from tools/tillr-drain/internal/heavyproof.
type (
	revertPayload      = heavyproof.RevertPayload
	landingOf          = heavyproof.LandingOf
	ItemReturnStep     = heavyproof.ItemReturnStep
	RequiredCheckStep  = heavyproof.RequiredCheckStep
	openFixerText      = heavyproof.OpenFixerText
	trunkFailureLinked = heavyproof.TrunkFailureLinked
	skippedCheckLink   = heavyproof.SkippedCheckLink
)

const (
	RevertKind     = heavyproof.RevertKind
	DisableTrailer = heavyproof.DisableTrailer
	redCapHeldKind = heavyproof.RedCapHeldKind
)

var errRedCapHeld = heavyproof.ErrRedCapHeld

func RevertItemID(sha string) string                  { return heavyproof.RevertItemID(sha) }
func DisableItemID(tip string) string                 { return heavyproof.DisableItemID(tip) }
func heavyStatusLine(s HeavyStatus) string            { return heavyproof.HeavyStatusLine(s) }
func heavyIDs(c []HeavyCheck) []string                { return heavyproof.HeavyIDs(c) }
func legacyLogTail(path string) string                { return heavyproof.LegacyLogTail(path) }
func capDeferredBy(c *redcap.Hold) string             { return heavyproof.CapDeferredBy(c) }
func disabledByRun(run HeavyRun) []heavy.DisabledTest { return heavyproof.DisabledByRun(run) }
func itemExplicitlyLinksCheck(id string, criteria []string, check string) bool {
	return heavyproof.ItemExplicitlyLinksCheck(id, criteria, check)
}

func tipChecksPass(ctx context.Context, sha string, ids []string, replay HeavyReplay) (bool, error) {
	return heavyproof.TipChecksPass(ctx, sha, ids, replay)
}
