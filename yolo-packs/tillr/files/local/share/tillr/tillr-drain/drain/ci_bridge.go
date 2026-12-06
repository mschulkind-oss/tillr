package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/hostedci"
	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// HostedCITarget is one target's read-only hosted CI status (D-CI7 status surface).
type HostedCITarget = hostedci.Target

// ReadHostedCIStatus reads the per-target hosted CI status; nil when none is configured or recorded.
func ReadHostedCIStatus(ctx context.Context, r *store.Reader, root string) ([]HostedCITarget, error) {
	return hostedci.Read(ctx, r, root)
}

// HostedCILogCopy is one hosted CI failure log copied into a worker's durable directory.
type HostedCILogCopy = ciwatch.LogCopy

// HostedCIBriefFacts renders a linked hosted CI failure for a worker brief and the log to copy (D-CI7).
func HostedCIBriefFacts(ctx context.Context, storePath, itemID, logsDir string) (string, []HostedCILogCopy, error) {
	return ciwatch.BriefFacts(ctx, storePath, itemID, logsDir)
}

func hostedCITriageContext(r *store.Reader, ciCfg settings.CI, ruleID, subjectKey, alertID, storePath string) string {
	return ciwatch.TriageContext(r, ciCfg, ruleID, subjectKey, alertID, storePath)
}
