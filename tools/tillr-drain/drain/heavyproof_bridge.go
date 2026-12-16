package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// Types, constants and values re-exported from tools/tillr-drain/internal/heavyproof.
type (
	revertPayload       = heavyproof.RevertPayload
	landingOf           = heavyproof.LandingOf
	ItemReturnStep      = heavyproof.ItemReturnStep
	RequiredCheckStep   = heavyproof.RequiredCheckStep
	openFixerText       = heavyproof.OpenFixerText
	trunkFailureLinked  = heavyproof.TrunkFailureLinked
	skippedCheckLink    = heavyproof.SkippedCheckLink
	ProofCheckResult    = heavyproof.CheckResult
	ProofCheckExec      = heavyproof.CheckExec
	FullProofOutcome    = heavyproof.FullProofOutcome
	BisectCommit        = heavyproof.BisectCommit
	BisectOutcome       = heavyproof.BisectOutcome
	ScheduledUnit       = heavyproof.ScheduledUnit
	QueueRevertExecutor = heavyproof.RevertExecutor
	QueueRevertResult   = heavyproof.RevertResult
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

func isTrunkProofDisableCommit(ctx context.Context, root, sha string) (bool, error) {
	return heavyproof.IsTrunkProofDisableCommit(ctx, root, sha)
}

func hasActiveQueueFullProof(ctx context.Context, storePath, trunkRef, tipSHA string) (bool, error) {
	return heavyproof.HasActiveQueueFullProof(ctx, graphwire.Writer{Path: storePath}, trunkRef, tipSHA)
}

func scheduleQueueWork(q graphstore.Queue, trunkRef, tipSHA string, items []ScheduledUnit) []ScheduledUnit {
	return heavyproof.ScheduleQueueWork(q, trunkRef, tipSHA, items)
}

func revertQueueNodeID(checkID, landingID string) graphstore.NodeID {
	return heavyproof.RevertNodeID(checkID, landingID)
}
