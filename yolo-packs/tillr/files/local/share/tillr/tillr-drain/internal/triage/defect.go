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

// DefectCriterionText is the defect item's one criterion. It accepts a focused
// reproduction of the tooling repair when the reporting item's candidate lives in a
// different lane and the original command also depends on that unlanded work.
func DefectCriterionText(command, evidence, sourceItem string) string {
	return fmt.Sprintf("`%s` completes, or a focused regression test verifies the tooling fix and the failure below no longer reproduces. %s Evidence from the tooling obstacle on item %s:\n\n%s", command, defectIsolationGuidance(sourceItem), sourceItem, Clip(evidence, DefectEvidenceLimit))
}

// defectIsolationGuidance keeps generated tooling items judgeable in their own
// worktree: source-item candidates are deliberately not dependencies of the repair.
func defectIsolationGuidance(sourceItem string) string {
	return fmt.Sprintf("The source item %s may have an unlanded candidate in another lane, and its files or commit are not required in this defect worktree. Do not emit cannot-judge solely because those source-item changes are absent; verify the tooling repair itself with a focused reproduction or regression test.", sourceItem)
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
	whole, unclassified := ClassifyShimCommand(root, command)
	if whole {
		return fmt.Sprintf("The obstacle's command `%s` is refused by the lane shim as a whole-suite run, so this criterion does not command it. A focused reproduction or regression test shows the failure below no longer reproduces. %s %s Evidence from the tooling obstacle on item %s:\n\n%s", command, shimReproductionSentence(root, command, evidence), defectIsolationGuidance(sourceItem), sourceItem, Clip(evidence, DefectEvidenceLimit))
	}
	if unclassified {
		return fmt.Sprintf("The obstacle's command `%s` was not proven shim-safe, so if the lane shim refuses it as a whole-suite run this criterion does not require running it. A focused reproduction or regression test shows the failure below no longer reproduces. %s %s Evidence from the tooling obstacle on item %s:\n\n%s", command, shimReproductionSentence(root, command, evidence), defectIsolationGuidance(sourceItem), sourceItem, Clip(evidence, DefectEvidenceLimit))
	}
	return DefectCriterionText(command, evidence, sourceItem)
}

// NoShimReproduction answers whether a tooling obstacle's COMMAND at root is unclassified (not
// proven shim-safe) and has no reproduction the lane shim accepts: the evidence names no package
// the shim reproduces and no tillr-gate check covers it. A whole-suite go test is not counted: its
// defect criterion names a targeted reproduction, so it still files. Such an external command's
// defect criterion names no reproduction and so cannot be satisfied in a build lane, so the loop
// escalates the obstacle instead of filing that defect.
func NoShimReproduction(root, command, evidence string) bool {
	whole, unclassified := ClassifyShimCommand(root, command)
	if whole || !unclassified {
		return false
	}
	if cmds, _ := shimReproductions(root, evidence); len(cmds) > 0 {
		return false
	}
	gates, _ := GateCheckReproductions(root, command, evidence)
	return len(gates) == 0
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

// ToolingCommandMatchesRepoPath reports whether a command names a repository path by
// running a CLI rooted at the first path component or by invoking a named path directly.
// This gives a tracked tool such as `wharf up ...` with PATHS under wharf/ an owner without
// allowing arbitrary untracked shell plumbing.
func ToolingCommandMatchesRepoPath(command string, paths []string) bool {
	for {
		wrapped, ok := unwrapWorkingDirectoryCommand(command)
		if !ok {
			break
		}
		command = wrapped
	}
	name := ToolingCommandName(command)
	if name == "" {
		return false
	}
	words := strings.Fields(command)
	for _, rawPath := range paths {
		repoPath := strings.Trim(strings.TrimSpace(rawPath), "`\"'")
		repoPath = strings.TrimPrefix(strings.TrimPrefix(repoPath, "./"), "/")
		if repoPath == "" {
			continue
		}
		if first, _, _ := strings.Cut(repoPath, "/"); first == name {
			return true
		}
		for _, rawWord := range words[1:] {
			word := strings.Trim(rawWord, "`\"'")
			word = strings.TrimPrefix(word, "./")
			if word == repoPath {
				return true
			}
		}
	}
	return false
}

// ephemeralToolingCommands names shell and git plumbing. A tooling obstacle whose command
// is one of these failed in a lane's scratch shell, not in a repository tool, so it files no
// defect item: the defect would be junk, and holding the item behind it waits on nothing.
var ephemeralToolingCommands = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true, "ksh": true, "ash": true, "csh": true, "tcsh": true,
	"cd": true, "pwd": true, "export": true, "unset": true, "eval": true, "exec": true, "source": true, ".": true,
	"env": true, "command": true, "builtin": true, "time": true, "timeout": true, "nohup": true, "nice": true, "stdbuf": true,
	"xargs": true, "true": true, "false": true, "test": true, "[": true, "[[": true, "printf": true, "echo": true,
	"read": true, "sleep": true, "kill": true, "pkill": true, "pgrep": true, "ps": true, "lsof": true,
	"git": true, "awk": true, "gawk": true, "mawk": true, "sed": true, "rg": true, "grep": true, "egrep": true, "fgrep": true,
	"fd": true, "find": true, "cat": true, "head": true, "tail": true, "less": true, "more": true, "wc": true, "sort": true,
	"uniq": true, "cut": true, "tr": true, "tee": true, "diff": true, "cmp": true, "comm": true, "patch": true, "jq": true, "yq": true,
	"ls": true, "stat": true, "file": true, "du": true, "df": true, "mkdir": true, "rmdir": true, "mktemp": true, "rm": true,
	"cp": true, "mv": true, "ln": true, "chmod": true, "chown": true, "touch": true, "dirname": true, "basename": true,
	"realpath": true, "readlink": true, "which": true, "whereis": true, "type": true, "date": true, "uname": true, "id": true,
	"whoami": true, "curl": true, "wget": true, "tar": true, "gzip": true, "gunzip": true, "zip": true, "unzip": true,
	"sha256sum": true, "md5sum": true, "base64": true, "xxd": true, "od": true, "hexdump": true, "strings": true,
	"seq": true, "yes": true, "expr": true, "bc": true,
}

var ephemeralInterpreters = map[string]bool{
	"python": true, "python2": true, "python3": true, "node": true, "nodejs": true, "deno": true, "bun": true,
	"perl": true, "ruby": true, "php": true, "lua": true, "rscript": true,
}

// IsEphemeralToolingCommand reports whether a tooling obstacle's COMMAND is an ad-hoc
// shell command rather than a repository-tracked tool or a declared check.
func IsEphemeralToolingCommand(command string) bool {
	if strings.TrimSpace(command) == "" {
		return false
	}
	if wrapped, ok := unwrapWorkingDirectoryCommand(command); ok {
		return IsEphemeralToolingCommand(wrapped)
	}
	name := ToolingCommandName(command)
	if ephemeralToolingCommands[name] || hasUnquotedShellOperator(command) {
		return true
	}
	for _, word := range strings.Fields(command) {
		word = strings.Trim(word, "`\"'")
		if strings.HasPrefix(word, "/tmp/") || strings.HasPrefix(word, "/var/tmp/") || laneScratchPathRe.MatchString(word) {
			return true
		}
	}
	return ephemeralInterpreters[strings.ToLower(name)] && isInlineInterpreterInvocation(command)
}

// unwrapWorkingDirectoryCommand removes a leading cd-and-run wrapper so classification
// applies to the actual tool. Other unquoted shell composition remains subject to the
// ephemeral-command rules.
func unwrapWorkingDirectoryCommand(command string) (string, bool) {
	rest := strings.TrimSpace(command)
	var word string
	var ok bool
	for {
		word, rest, ok = takeShellWord(rest)
		if !ok {
			return "", false
		}
		if !isEnvironmentAssignment(strings.Trim(word, "`\"'")) {
			break
		}
		rest = strings.TrimSpace(rest)
	}
	if path.Base(strings.Trim(word, "`\"'")) != "cd" {
		return "", false
	}
	rest = strings.TrimSpace(rest)
	word, rest, ok = takeShellWord(rest)
	if !ok {
		return "", false
	}
	if strings.Trim(word, "`\"'") == "--" {
		word, rest, ok = takeShellWord(strings.TrimSpace(rest))
		if !ok {
			return "", false
		}
	}
	if word == "" {
		return "", false
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, "&&") {
		return "", false
	}
	wrapped := strings.TrimSpace(rest[2:])
	return wrapped, wrapped != ""
}

func takeShellWord(s string) (word, rest string, ok bool) {
	var quote rune
	escaped := false
	for i, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || strings.ContainsRune(";&|<>", r) {
			if i == 0 {
				return "", s, false
			}
			return s[:i], s[i:], true
		}
	}
	if s == "" || quote != 0 || escaped {
		return "", s, false
	}
	return s, "", true
}

func hasUnquotedShellOperator(command string) bool {
	var quote rune
	escaped := false
	for i, r := range command {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
		case '\n', ';', '|', '<', '>', '`':
			return true
		case '$':
			if i+1 < len(command) && command[i+1] == '(' {
				return true
			}
		}
	}
	return false
}

func isInlineInterpreterInvocation(command string) bool {
	words := strings.Fields(command)
	for len(words) > 0 && isEnvironmentAssignment(strings.Trim(words[0], "`\"'")) {
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	name := strings.ToLower(path.Base(strings.Trim(words[0], "`\"'")))
	args := words[1:]
	for i, raw := range args {
		arg := strings.Trim(raw, "`\"'")
		if arg == "--" {
			return len(args) == i+1
		}
		if arg == "-" || arg == "-c" || arg == "-e" || arg == "--eval" || arg == "-E" {
			return true
		}
		if (name == "perl" || name == "ruby") && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsAny(arg[1:], "ec") {
			return true
		}
		if arg == "-m" {
			return i+1 >= len(args)
		}
	}
	for _, raw := range args {
		arg := strings.Trim(raw, "`\"'")
		if arg != "" && !strings.HasPrefix(arg, "-") {
			return false
		}
	}
	return true
}

func isEnvironmentAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	return eq > 0 && !strings.Contains(word[:eq], "/")
}

// EphemeralToolingEvidenceKey identifies the normalized ad-hoc command failure so an
// identical repeat can escalate through the ordinary ending-repeat ladder.
func EphemeralToolingEvidenceKey(command, evidence string) string {
	return "tooling-ephemeral:" + CanonicalDefectCommand(command) + "\x00" + NormalizeToolingError(evidence)
}

// EphemeralToolingRefusalDetail sends an ad-hoc shell failure back to its worker without
// turning a lane-local mistake or transient process failure into queue repair work.
func EphemeralToolingRefusalDetail(command string) string {
	return fmt.Sprintf("The ad-hoc or shell/git plumbing command `%s` is not a repository tooling defect, so no defect-* item was filed. Adjust or re-run the command in this lane if it was a shell error or transient failure. OBSTACLE: tooling is reserved for reproducible defects in repository-tracked tools or declared gate checks. %s", strings.TrimSpace(command), ObstacleContract)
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
	const oldMid = "` completes, and the failure below no longer reproduces. Evidence from the tooling obstacle on item "
	const newMid = "` completes, or a focused regression test verifies the tooling fix and the failure below no longer reproduces. "
	const item = " Evidence from the tooling obstacle on item "
	if !strings.HasPrefix(criterionText, "`") {
		return "", "", false
	}
	rest := criterionText[1:]
	idx := strings.Index(rest, oldMid)
	var afterMid string
	if idx >= 0 {
		afterMid = rest[idx+len(oldMid):]
	} else {
		idx = strings.Index(rest, newMid)
		if idx < 0 {
			return "", "", false
		}
		itemStart := idx + len(newMid)
		itemIdx := strings.Index(rest[itemStart:], item)
		if itemIdx < 0 {
			return "", "", false
		}
		afterMid = rest[itemStart+itemIdx+len(item):]
	}
	sep := strings.Index(afterMid, ":\n\n")
	if sep < 0 {
		return "", "", false
	}
	evidence = strings.TrimSuffix(afterMid[sep+3:], " [clipped]")
	return rest[:idx], evidence, true
}

// extractRefusedCommandAndEvidence parses the refused-command form DefectCriterionTextIn writes
// for a shim-forbidden or not proven shim-safe command: the command is the first backticked span, and the evidence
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
