package drain

import (
	"context"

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

func (l *Loop) settleOutsideWorkContinue(ctx context.Context, itemID, runID string, entries []item.OutsideWorkEntry) (item.OutsideWorkResult, error) {
	return outsidework.SettleContinue(ctx, l.cfg.Root, l.cfg.Store, itemID, runID, entries, l.outsideWorkSettings(), l.cfg.Now().UTC())
}

func (l *Loop) settleSurfaceBlock(ctx context.Context, itemID, runID string, entry item.OutsideWorkEntry) (outsideWorkBlockSettlement, error) {
	return outsidework.SettleSurfaceBlock(ctx, l.cfg.Root, l.cfg.Store, itemID, runID, entry, l.outsideWorkSettings(), l.cfg.Now().UTC())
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
