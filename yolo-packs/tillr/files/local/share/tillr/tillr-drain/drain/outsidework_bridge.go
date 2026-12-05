package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/outsidework"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr/settings"
)

const SurfacedBlockerWaitPrefix = outsidework.SurfacedBlockerWaitPrefix

type outsideWorkBlockSettlement = outsidework.BlockSettlement

func surfacedBlockerHeldWait(wait item.WaitingOn) bool {
	return outsidework.SurfacedBlockerHeldWait(wait)
}

func (l *Loop) outsideWorkSettings() settings.OutsideWorkSettings {
	return l.postLandingSettings().OutsideWork
}

func outsideWorkSettingsForStore(ctx context.Context, dbPath string, base settings.OutsideWorkSettings) (settings.OutsideWorkSettings, error) {
	return outsidework.SettingsForStore(ctx, dbPath, base)
}

func (l *Loop) outsideWorkSeatAllowed(seat string) bool {
	p := l.cfg.Policy
	if p == nil || (len(p.Seats) == 0 && len(p.SeatLists) == 0) {
		return true
	}
	return seat == item.SeatBuild || seat == item.SeatDesign || len(p.SeatList(seat)) > 0
}

func (l *Loop) validateOutsideWorkEntry(entry *item.OutsideWorkEntry, defaultMode string) error {
	return outsidework.ValidateEntryForPolicy(entry, defaultMode, l.outsideWorkSeatAllowed)
}

func (l *Loop) settleOutsideWorkContinue(ctx context.Context, itemID, runID string, entries []item.OutsideWorkEntry) (item.OutsideWorkResult, error) {
	return outsidework.SettleContinueWithPolicy(ctx, l.cfg.Root, l.cfg.Store, itemID, runID, entries, l.outsideWorkSettings(), l.outsideWorkSeatAllowed, l.cfg.Now().UTC())
}

func (l *Loop) settleSurfaceBlock(ctx context.Context, itemID, runID string, entry item.OutsideWorkEntry) (outsideWorkBlockSettlement, error) {
	return outsidework.SettleSurfaceBlockWithPolicy(ctx, l.cfg.Root, l.cfg.Store, itemID, runID, entry, l.outsideWorkSettings(), l.outsideWorkSeatAllowed, l.cfg.Now().UTC())
}

func (l *Loop) recordOutsideWorkSavedRef(ctx context.Context, linkID, savedRef string) error {
	return outsidework.RecordSavedRef(ctx, l.cfg.Store, linkID, savedRef, l.cfg.Now().UTC())
}

func (l *Loop) recordOutsideWorkMalformed(ctx context.Context, itemID, runID, errMsg, raw string) error {
	return outsidework.RecordMalformed(ctx, l.cfg.Store, itemID, runID, errMsg, raw, l.cfg.Now().UTC())
}

func outsideWorkEntriesFromExtract(in []extract.OutsideWorkEntry) []item.OutsideWorkEntry {
	return outsidework.ConvertExtractEntries(in)
}

func formatOutsideWorkSummary(res item.OutsideWorkResult, blockedSelf int) string {
	return outsidework.FormatSummary(res, blockedSelf)
}

func outsideWorkSavedRefFacts(ctx context.Context, dbPath, root, itemID, baseSHA string) (string, error) {
	return outsidework.SavedRefFacts(ctx, dbPath, root, itemID, baseSHA)
}

func hasPendingOutsideWorkTriage(ctx context.Context, dbPath string) (bool, error) {
	return outsidework.HasPendingTriage(ctx, dbPath)
}

func listEligibleOutsideWorkTriageSources(ctx context.Context, dbPath string) ([]string, error) {
	return outsidework.ListEligibleTriageSources(ctx, dbPath)
}

func claimOutsideWorkTriage(ctx context.Context, dbPath, sourceItemID, triageRunID string, now time.Time) ([]item.OutsideWorkRecord, error) {
	return outsidework.ClaimOutsideWorkTriage(ctx, dbPath, sourceItemID, triageRunID, now)
}

func stageOutsideWorkTriageBrief(ctx context.Context, dbPath, root, laneDir, runID, sourceItemID, backendName string, timeoutMS int, seatLines string, now time.Time, records []item.OutsideWorkRecord) error {
	return outsidework.StageOutsideWorkTriageBrief(ctx, dbPath, root, laneDir, runID, sourceItemID, backendName, timeoutMS, seatLines, now, records)
}

func parseOutsideWorkTriageOutput(durableDir, log string) (outsidework.TriageBatchOutput, error) {
	return outsidework.ParseTriageBatchOutput(durableDir, log)
}

func (l *Loop) settleOutsideWorkTriage(ctx context.Context, root, dbPath, sourceItemID, triageRunID string, out outsidework.TriageBatchOutput, now time.Time) error {
	return outsidework.SettleOutsideWorkTriageWithPolicy(ctx, root, dbPath, sourceItemID, triageRunID, out, l.outsideWorkSeatAllowed, now)
}

func failOutsideWorkTriage(ctx context.Context, dbPath, sourceItemID, triageRunID, reason string, now time.Time) error {
	return outsidework.FailOutsideWorkTriage(ctx, dbPath, sourceItemID, triageRunID, reason, now)
}

func recordMissingOutsideWorkTriageBackendOnce(ctx context.Context, dbPath, sourceItemID, reason string, now time.Time) error {
	return outsidework.RecordMissingTriageBackendOnce(ctx, dbPath, sourceItemID, reason, now)
}

func recoverStaleOutsideWorkTriageClaims(ctx context.Context, dbPath string, isActive func(string) bool, now time.Time) error {
	return outsidework.RecoverStaleOutsideWorkTriageClaims(ctx, dbPath, isActive, now)
}
