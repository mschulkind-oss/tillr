package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Conflict-answer refusal for the Claude guard. See the conflict-answer finish-guard design (D-CAFG2, D-CAFG3).
// A conflict-answer finish_node is accepted only when one answer exists: HEAD moved past the node's start
// commit, a non-empty regular answer file is in the durable directory, or the summary or report carries an
// answer line read with the drain's rules (settle.go for NO-AMENDMENT and OBSTACLE, DesignNextActor for NEXT-ACTOR).

const conflictAnswerKind = "conflict-answer"

var conflictAnswerFiles = []string{"amendment-statement.json", "left-undone-answer.json", "split-statement.json"}

const conflictAnswerRefusal = "finish_node on this conflict-answer node needs an accepted answer first. " +
	"Write one of: amendment-statement.json, left-undone-answer.json or split-statement.json in the run's durable directory; " +
	"or put a line NO-AMENDMENT: <reason>, OBSTACLE: owner, NEXT-ACTOR: owner or NEXT-ACTOR: build in the summary or report; " +
	"or commit your answer so HEAD moves past the node's start commit."

// conflictAnswerRefusalFor returns "" when the call may end the node, or the refusal text.
func conflictAnswerRefusalFor(contract *nodeEndingContract, durable, summary, reportPath string) string {
	if contract == nil || contract.Kind != conflictAnswerKind {
		return ""
	}
	if committedSinceStart(durable) {
		return ""
	}
	for _, name := range conflictAnswerFiles {
		if isNonEmptyRegularFile(filepath.Join(durable, name)) {
			return ""
		}
	}
	if hasAnswerLine(summary) {
		return ""
	}
	if reportPath != "" {
		if data, err := os.ReadFile(reportPath); err == nil && hasAnswerLine(string(data)) {
			return ""
		}
	}
	if durable != "" {
		for _, name := range []string{"report.md", "node-report.md"} {
			if data, err := os.ReadFile(filepath.Join(durable, name)); err == nil && hasAnswerLine(string(data)) {
				return ""
			}
		}
	}
	return conflictAnswerRefusal + commitCheckNote(durable)
}

// isNonEmptyRegularFile reports whether path is a regular file with content. Directories, symlinks to
// directories and empty files are not answers.
func isNonEmptyRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// committedSinceStart reports whether HEAD in the working directory names a commit other than
// the one recorded at node start.
func committedSinceStart(durable string) bool {
	start, err := os.ReadFile(filepath.Join(durable, "node-start-head"))
	if err != nil {
		return false
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(start)) != strings.TrimSpace(string(head))
}

// commitCheckNote says why the commit answer could not be checked, so a refusal is never silent
// about it.
func commitCheckNote(durable string) string {
	if _, err := os.Stat(filepath.Join(durable, "node-start-head")); err != nil {
		return " (The commit answer could not be checked: node-start-head is missing from the durable directory.)"
	}
	if _, err := exec.Command("git", "rev-parse", "HEAD").Output(); err != nil {
		return " (The commit answer could not be checked: HEAD cannot be read.)"
	}
	return ""
}

// hasAnswerLine reports whether any line is an accepted answer line under the drain's rules.
func hasAnswerLine(text string) bool {
	for _, raw := range strings.Split(text, "\n") {
		if drainNoAmendmentLine(raw) || drainOwnerObstacleLine(raw) || drainNextActorLine(raw) {
			return true
		}
	}
	return false
}

// stripMarkdownEmphasis mirrors settle.go: trim space, one leading and one trailing "**", trim space.
func stripMarkdownEmphasis(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "**")
	s = strings.TrimSuffix(s, "**")
	return strings.TrimSpace(s)
}

// drainNoAmendmentLine mirrors parseNoAmendmentReport: a NO-AMENDMENT: line (any case) with a reason,
// tolerating leading markdown headings (#), list bullets (- / *), or bolded label (**NO-AMENDMENT:**).
func drainNoAmendmentLine(raw string) bool {
	t := strings.TrimSpace(raw)
	if strings.HasPrefix(t, "#") {
		t = strings.TrimSpace(strings.TrimLeft(t, "#"))
	} else if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
		t = strings.TrimSpace(t[2:])
	}
	t = stripMarkdownEmphasis(t)
	const boldPrefix = "**NO-AMENDMENT:**"
	if len(t) >= len(boldPrefix) && strings.EqualFold(t[:len(boldPrefix)], boldPrefix) {
		t = "NO-AMENDMENT:" + t[len(boldPrefix):]
	}
	const prefix = "NO-AMENDMENT:"
	if len(t) < len(prefix) || !strings.EqualFold(t[:len(prefix)], prefix) {
		return false
	}
	return strings.TrimSpace(t[len(prefix):]) != ""
}

// drainOwnerObstacleLine mirrors parseOwnerEscalation: OBSTACLE: owner after emphasis strip only.
func drainOwnerObstacleLine(raw string) bool {
	t := stripMarkdownEmphasis(raw)
	const prefix = "OBSTACLE:"
	if len(t) < len(prefix) || !strings.EqualFold(t[:len(prefix)], prefix) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(t[len(prefix):]), "owner")
}

// drainNextActorLine mirrors DesignNextActor: the NEXT-ACTOR field name (trimmed of * and backticks,
// spaces tolerated before the colon) whose value's first word is owner or build.
func drainNextActorLine(raw string) bool {
	name, value, ok := strings.Cut(strings.TrimSpace(raw), ":")
	if !ok || !strings.EqualFold(strings.TrimSpace(strings.Trim(name, "*`")), "NEXT-ACTOR") {
		return false
	}
	v := strings.ToLower(strings.TrimLeft(strings.TrimSpace(value), "*` "))
	if end := strings.IndexFunc(v, func(r rune) bool { return r < 'a' || r > 'z' }); end >= 0 {
		v = v[:end]
	}
	return v == "owner" || v == "build"
}
