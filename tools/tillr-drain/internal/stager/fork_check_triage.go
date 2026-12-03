package stager

import (
	"bufio"
	"context"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr/checkresult"
)

type (
	ForkCheckSpanMeta      = remotesync.ForkCheckSpanMeta
	ForkCheckTriageFile    = remotesync.ForkCheckTriageFile
	ForkCheckReportSection = remotesync.ForkCheckReportSection
)

func ForkCheckDeclID(kind, label, root string) string {
	return remotesync.ForkCheckDeclID(kind, label, root)
}

func ReadFailingSpanMeta(spansPath string) []ForkCheckSpanMeta {
	return remotesync.ReadFailingSpanMeta(spansPath)
}

func ReadFailingSpanMetaWith(spansPath string, classify func(checkresult.Observation) checkresult.Result) []ForkCheckSpanMeta {
	return remotesync.ReadFailingSpanMetaWith(spansPath, classify)
}

func SpanMatchesKindLabel(span ForkCheckSpanMeta, kind, label, dir string) bool {
	return remotesync.SpanMatchesKindLabel(span, kind, label, dir)
}

func CommitMatchesRev(recorded, rev string) bool {
	return remotesync.CommitMatchesRev(recorded, rev)
}

func ReadForkCheckTriageJSON(commonDir, rev string) []runhistory.FailingCheck {
	return remotesync.ReadForkCheckTriageJSON(commonDir, rev)
}

func ReadForkCheckReportTxt(commonDir, rev string) []ForkCheckReportSection {
	return remotesync.ReadForkCheckReportTxt(commonDir, rev)
}

func ReadStdoutCheckSections(text string) []ForkCheckReportSection {
	return remotesync.ReadStdoutCheckSections(text)
}

func FormatTriageBlock(checks []runhistory.FailingCheck) string {
	return remotesync.FormatTriageBlock(checks)
}

func ParseTriageReader(scanner *bufio.Scanner) []runhistory.FailingCheck {
	return remotesync.ParseTriageReader(scanner)
}

func ReadTriageString(text string) []runhistory.FailingCheck {
	return remotesync.ReadTriageString(text)
}

func SanitizeLogComponent(id string) string {
	return remotesync.SanitizeLogComponent(id)
}

func ExtractForkCheckLogs(ctx context.Context, dir, rev, spansPath, capturedLogPath, capturedText, outDir string) map[string]string {
	return remotesync.ExtractForkCheckLogs(ctx, dir, rev, spansPath, capturedLogPath, capturedText, outDir)
}

func CopyLogWithWhole(root, src, dstDir, dstName string) (string, bool) {
	return remotesync.CopyLogWithWhole(root, src, dstDir, dstName)
}

type PendingLogCopy struct {
	Path string
	Body []byte
}

func FixerLogExcerpt(raw []byte) string {
	return remotesync.FixerLogExcerpt(raw)
}

func WriteReplayCheckLog(ctx context.Context, dir, rev, checkID, capturedText, outDir string) string {
	return remotesync.WriteReplayCheckLog(ctx, dir, rev, checkID, capturedText, outDir)
}

func FilterCheckLogs(logs map[string]string, allowed []string) map[string]string {
	return remotesync.FilterCheckLogs(logs, allowed)
}
