package triage

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
)

const (
	// DefectCriterion is the one criterion a defect item carries.
	DefectCriterion = "tooling-works"
	// RefusalToolingDefect is the `drain.refusal` step a tooling obstacle writes: the item
	// is acquitted of its run and held behind the defect item.
	RefusalToolingDefect = "tooling-defect"
	// DefectEvidenceLimit bounds how much of a report's evidence a defect criterion quotes.
	DefectEvidenceLimit = 2000
)

// DefectItemID answers the defect item for a command: the prefix and the first twelve
// hex digits of the digest of the command with its whitespace collapsed.
func DefectItemID(command string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(command), " ")))
	return fmt.Sprintf("%s%x", drainmodel.DefectItemPrefix, sum[:6])
}

// DefectItemIDFor answers the defect item for a normalized (PATHS, COMMAND) pair: the
// command with its whitespace collapsed, and the named paths trimmed, sorted and
// deduplicated. With no paths it is DefectItemID(command).
func DefectItemIDFor(command string, paths []string) string {
	seen := map[string]bool{}
	var clean []string
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" && !seen[p] {
			seen[p] = true
			clean = append(clean, p)
		}
	}
	if len(clean) == 0 {
		return DefectItemID(command)
	}
	sort.Strings(clean)
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(command), " ") + "\x00" + strings.Join(clean, "\n")))
	return fmt.Sprintf("%s%x", drainmodel.DefectItemPrefix, sum[:6])
}

// IsGeneratedRepair answers whether the loop filed the item itself: a trunk fixer, a
// tooling-defect item, a flaky-check repair item, or a remote-sync item. None has a
// design document, so none has a block the design seat can amend.
func IsGeneratedRepair(itemID string) bool {
	return drainmodel.IsTrunkFixer(itemID) || drainmodel.IsDefectItem(itemID) || drainmodel.IsFlakyRepairItem(itemID) || drainmodel.IsRemoteSyncItem(itemID)
}

// AcquittedRefusal answers whether a refusal step holds its item behind generated repair
// work rather than against its own candidate. Such a run is not an attempt: the item
// starts fresh once the repair lands.
func AcquittedRefusal(step, refusalTrunkAlreadyRed string) bool {
	return step == refusalTrunkAlreadyRed || step == RefusalToolingDefect
}

// Clip trims text and bounds it to limit bytes.
func Clip(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	return text[:limit] + " [clipped]"
}

// DefectCriterionText is the defect item's one criterion: the command completes, and the
// failure its evidence shows no longer reproduces.
func DefectCriterionText(command, evidence, sourceItem string) string {
	return fmt.Sprintf("`%s` completes, and the failure below no longer reproduces. Evidence from the tooling obstacle on item %s:\n\n%s", command, sourceItem, Clip(evidence, DefectEvidenceLimit))
}

// IsGeneratedItem answers whether the loop or sync generated the item rather than anyone
// requesting it: a trunk fixer, a tooling-defect item, a gate-budget alarm an older build
// filed, a prose rewrite sync produced, or a revert's landing id. None has a block of its
// own a request is declared in, so none is ever triaged for a document, and none reaches
// the owner except by an explicit objection naming him. This is the one list of those
// prefixes; a caller that needs "generated" asks here.
func IsGeneratedItem(itemID string) bool {
	return IsGeneratedRepair(itemID) || drainmodel.IsGateBudgetItem(itemID) || drainmodel.IsRevertItem(itemID) || drainmodel.IsDisableItem(itemID) ||
		item.ProseRewriteOriginal(itemID) != ""
}
