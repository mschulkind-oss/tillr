package triage

import (
	"crypto/sha256"
	"fmt"
	"path"
	"regexp"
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
// command canonicalized by CanonicalDefectCommand, and the named paths trimmed, sorted and
// deduplicated. With no paths it is DefectItemID of the canonical command.
func DefectItemIDFor(command string, paths []string) string {
	command = CanonicalDefectCommand(command)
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
	sum := sha256.Sum256([]byte(command + "\x00" + strings.Join(clean, "\n")))
	return fmt.Sprintf("%s%x", drainmodel.DefectItemPrefix, sum[:6])
}

var (
	defectParenthesizedRe = regexp.MustCompile(`\([^()]*\)`)
	defectUnclosedParenRe = regexp.MustCompile(`\(.*$`)
	defectClippedRe       = regexp.MustCompile(`\s*\[clipped\]$`)
	defectRunIDRe         = regexp.MustCompile(`\brun-(?:item|defect)-\S*`)
	defectCommitRe        = regexp.MustCompile(`(?i)\b(?:HEAD|commit)\s+[0-9a-f]{7,40}\b`)
)

// CanonicalDefectCommand answers the command a defect item is keyed by. Workers append
// per-run commentary to COMMAND (parentheticals, run IDs, commit SHAs, clipped tails), so
// the commentary is removed and the executable plus its script or subcommand is kept: the
// variants of one command collapse to one key, and different commands stay distinct. When
// nothing remains, the whitespace-collapsed command is the key.
func CanonicalDefectCommand(command string) string {
	collapsed := strings.Join(strings.Fields(command), " ")
	s := defectClippedRe.ReplaceAllString(collapsed, "")
	for {
		next := defectParenthesizedRe.ReplaceAllString(s, " ")
		if next == s {
			break
		}
		s = next
	}
	s = defectUnclosedParenRe.ReplaceAllString(s, "")
	s = defectRunIDRe.ReplaceAllString(s, "")
	s = defectCommitRe.ReplaceAllString(s, "")
	s = strings.Trim(strings.Join(strings.Fields(s), " "), "\"'`")
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return collapsed
	}
	return s
}

// IsGeneratedRepair answers whether the loop filed the item itself: a trunk fixer, a
// tooling-defect item, a flaky-check repair item, a slow-check maintenance item, or a
// remote-sync item. None has a design document, so none has a block the design seat can amend.
func IsGeneratedRepair(itemID string) bool {
	return drainmodel.IsTrunkFixer(itemID) || drainmodel.IsDefectItem(itemID) || drainmodel.IsFlakyRepairItem(itemID) || drainmodel.IsSlowCheckItem(itemID) || drainmodel.IsHeavyRepairItem(itemID) || drainmodel.IsRemoteSyncItem(itemID)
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

// DefectCriterionTextIn is DefectCriterionText for a repository checked out at root. When
// the command is a whole-suite go test (or a just recipe that may reach one, see
// NeedsShimCompatibleReproduction) the criterion never commands that run. It names the
// reproduction the lane shim accepts instead: the command shimReproductions derives for each
// failing package the evidence names. A failing package that gets none is named as
// unreproduced, or covered by the single tillr-gate check the command names when
// GateCheckReproduction derives one. With no package reproduced, the gate check is named, else
// the criterion says so and points at the evidence. The command and evidence stay extractable
// by ExtractDefectCommandAndEvidence.
func DefectCriterionTextIn(root, command, evidence, sourceItem string) string {
	whole, unread := ClassifyShimCommand(root, command)
	if whole {
		return fmt.Sprintf("The obstacle's command `%s` is refused by the lane shim as a whole-suite run, so this criterion does not command it. The failure below no longer reproduces. %s Evidence from the tooling obstacle on item %s:\n\n%s", command, shimReproductionSentence(root, command, evidence), sourceItem, Clip(evidence, DefectEvidenceLimit))
	}
	if unread {
		if sentence := unreadScriptSentence(root, command, evidence); sentence != "" {
			return fmt.Sprintf("`%s` completes, and the failure below no longer reproduces. %s Evidence from the tooling obstacle on item %s:\n\n%s", command, sentence, sourceItem, Clip(evidence, DefectEvidenceLimit))
		}
	}
	return DefectCriterionText(command, evidence, sourceItem)
}

// unreadScriptSentence names, for a command that runs a script the classifier cannot read, the
// shim-accepted reproduction: the commands shimReproductions derives for the evidence's failing
// packages, else the single-check tillr-gate commands GateCheckReproductions derives. It answers ""
// when neither yields a command.
func unreadScriptSentence(root, command, evidence string) string {
	cmds := ShimCompatibleReproduction(root, evidence)
	if cmds == "" {
		gates, _ := GateCheckReproductions(root, command, evidence)
		cmds = strings.Join(gates, ", ")
	}
	if cmds == "" {
		return ""
	}
	return fmt.Sprintf("The command `%s` runs an unread script, so reproduce with %s.", command, cmds)
}

// shimReproductionSentence answers the sentences that name the reproduction of a refused
// whole-suite command: the shim-accepted commands for the failing packages, and for each
// package that gets none either the gate check (when one is derivable) or a sentence naming it.
func shimReproductionSentence(root, command, evidence string) string {
	cmds, unreproduced := shimReproductions(root, evidence)
	gates, noGate := GateCheckReproductions(root, command, evidence)
	gate := strings.Join(gates, ", ")
	var parts []string
	switch {
	case len(cmds) > 0:
		parts = append(parts, "Reproduce with "+strings.Join(cmds, ", ")+".")
	case len(gates) > 0:
		parts = append(parts, "Reproduce with "+gate+".")
	default:
		parts = append(parts, "No shim-compatible reproduction could be derived for this command, so this criterion names none. The evidence below names the failing packages and tests to reproduce by hand.")
	}
	if len(gates) > 0 {
		if len(cmds) > 0 && len(unreproduced) > 0 {
			parts = append(parts, "For the rest, reproduce with "+gate+".")
		}
		if len(cmds) == 0 {
			for _, r := range noGate {
				parts = append(parts, "No shim-compatible reproduction could be derived for recipe "+r+".")
			}
		}
	} else {
		for _, p := range unreproduced {
			parts = append(parts, "No shim-compatible reproduction could be derived for failing package "+p+".")
		}
	}
	return strings.Join(parts, " ")
}

var (
	laneScratchPathRe  = regexp.MustCompile(`/lanes/[^/\s]+/scratch/[^/\s]+`)
	laneWorktreePathRe = regexp.MustCompile(`/lanes/[^/\s]+/worktree`)
	tmpTCPathRe        = regexp.MustCompile(`(?:/var)?/tmp/tc-\d+-\d+`)
	bareTCNameRe       = regexp.MustCompile(`\btc-\d+-\d+\b`)
	tmpGoBuildRe       = regexp.MustCompile(`(?:/var)?/tmp/go-build\d+`)
	pidTokenRe         = regexp.MustCompile(`(?i)\bpid\s*[:= ]\s*\d+\b`)
)

// ToolingCommandName extracts the leading tool name from a command string, skipping
// leading environment variable assignments and stripping any directory prefix.
func ToolingCommandName(command string) string {
	for _, field := range strings.Fields(command) {
		tok := strings.Trim(field, "`\"'")
		if tok == "" {
			continue
		}
		if eq := strings.IndexByte(tok, '='); eq > 0 && !strings.Contains(tok[:eq], "/") {
			continue
		}
		return path.Base(tok)
	}
	return ""
}

// ephemeralToolingCommands names shell and git plumbing. A tooling obstacle whose command
// is one of these failed in a lane's scratch shell, not in a repository tool, so it files no
// defect item: the defect would be junk, and holding the item behind it waits on nothing.
var ephemeralToolingCommands = map[string]bool{
	"sh": true, "bash": true, "git": true, "env": true, "awk": true, "sed": true, "rg": true, "fd": true,
	"xargs": true, "cat": true, "echo": true, "true": true, "false": true, "test": true, "[": true,
}

// IsEphemeralToolingCommand reports whether a tooling obstacle's COMMAND runs shell or git
// plumbing rather than a repository tool, so the loop files no defect item for it.
func IsEphemeralToolingCommand(command string) bool {
	return ephemeralToolingCommands[ToolingCommandName(command)]
}

// NormalizeToolingError normalizes a tooling obstacle's error text for deduplication:
// lane-specific scratch/worktree paths and transient per-process temp paths/PIDs are
// canonicalized and whitespace runs collapsed.
func NormalizeToolingError(evidence string) string {
	s := strings.ReplaceAll(evidence, "\r\n", "\n")
	s = laneScratchPathRe.ReplaceAllString(s, "/lanes/<lane>/scratch/<run>")
	s = laneWorktreePathRe.ReplaceAllString(s, "/lanes/<lane>/worktree")
	s = tmpTCPathRe.ReplaceAllString(s, "/tmp/tc-<pid>-<seq>")
	s = bareTCNameRe.ReplaceAllString(s, "tc-<pid>-<seq>")
	s = tmpGoBuildRe.ReplaceAllString(s, "/tmp/go-build<id>")
	s = pidTokenRe.ReplaceAllString(s, "pid <pid>")
	return strings.Join(strings.Fields(s), " ")
}

// ExtractDefectCommandAndEvidence parses the command and evidence out of a defect
// criterion formatted by DefectCriterionText.
func ExtractDefectCommandAndEvidence(criterionText string) (command, evidence string, ok bool) {
	if strings.HasPrefix(criterionText, "The obstacle's command `") {
		return extractRefusedCommandAndEvidence(criterionText)
	}
	const mid = "` completes, and the failure below no longer reproduces. Evidence from the tooling obstacle on item "
	if !strings.HasPrefix(criterionText, "`") {
		return "", "", false
	}
	rest := criterionText[1:]
	var afterMid string
	if idx := strings.Index(rest, mid); idx >= 0 {
		command = rest[:idx]
		afterMid = rest[idx+len(mid):]
	} else {
		// The unread-script form names the command again in its sentence, then the item marker.
		const unread = "` completes, and the failure below no longer reproduces. The command `"
		const item = " Evidence from the tooling obstacle on item "
		idx := strings.Index(rest, unread)
		at := strings.Index(rest, item)
		if idx < 0 || at < 0 {
			return "", "", false
		}
		command = rest[:idx]
		afterMid = rest[at+len(item):]
	}
	sep := strings.Index(afterMid, ":\n\n")
	if sep < 0 {
		return "", "", false
	}
	evidence = strings.TrimSuffix(afterMid[sep+3:], " [clipped]")
	return command, evidence, true
}

// extractRefusedCommandAndEvidence parses the refused-command form DefectCriterionTextIn writes
// for a shim-forbidden command: the command is the first backticked span, and the evidence
// follows the first ":\n\n" after the item marker.
func extractRefusedCommandAndEvidence(criterionText string) (command, evidence string, ok bool) {
	const lead = "The obstacle's command `"
	const item = " Evidence from the tooling obstacle on item "
	rest := criterionText[len(lead):]
	end := strings.Index(rest, "`")
	if end < 0 {
		return "", "", false
	}
	command = rest[:end]
	idx := strings.Index(rest, item)
	if idx < 0 {
		return "", "", false
	}
	afterMid := rest[idx+len(item):]
	sep := strings.Index(afterMid, ":\n\n")
	if sep < 0 {
		return "", "", false
	}
	evidence = strings.TrimSuffix(afterMid[sep+3:], " [clipped]")
	return command, evidence, true
}

// SameToolingDefect reports whether two tooling obstacles describe the same broken-tool
// defect: they share a non-empty normalized command, or they share a non-empty normalized
// error text and either share at least one normalized tool path or invoke the same
// leading tool name.
func SameToolingDefect(cmd1 string, paths1 []string, err1 string, cmd2 string, paths2 []string, err2 string) bool {
	nc1 := strings.Join(strings.Fields(cmd1), " ")
	nc2 := strings.Join(strings.Fields(cmd2), " ")
	if nc1 != "" && nc1 == nc2 {
		return true
	}
	ne1 := NormalizeToolingError(err1)
	ne2 := NormalizeToolingError(err2)
	if ne1 == "" || ne2 == "" || ne1 != ne2 {
		return false
	}
	seen := map[string]bool{}
	for _, p := range paths1 {
		if p = strings.TrimSpace(p); p != "" {
			seen[p] = true
		}
	}
	for _, p := range paths2 {
		if p = strings.TrimSpace(p); p != "" && seen[p] {
			return true
		}
	}
	t1 := ToolingCommandName(cmd1)
	t2 := ToolingCommandName(cmd2)
	return t1 != "" && t1 == t2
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
