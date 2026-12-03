package stager

import (
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"regexp"
	"strings"
)

type AnsweredOwnerQuestion struct {
	RunID    string
	Question string
	Answer   string
	By       string
	At       string
	Via      string
}

type AnsweredDesignConflict struct {
	ConflictID  string
	RunID       string
	DesignRunID string
	Answer      string
	Via         string
	At          string
}

type RecordedRetryReason struct {
	SupersedesRunID string
	Reason          string
	By              string
	At              string
}

// isFiledRequest reports whether itemID was filed as a request with stored request words
// and no document block.
func IsFiledRequest(r *store.Reader, itemID string) (bool, error) {
	words, err := item.RequestWords(r, itemID)
	if err != nil {
		return false, err
	}
	return words != nil, nil
}

func FirstParagraph(s string) string {
	s = strings.TrimSpace(s)
	if before, _, ok := strings.Cut(s, "\n\n"); ok {
		s = before
	}
	return triage.CollapseSingleLine(s)
}

// quoteBriefLines formats untrusted worker, operator, or owner text as a Markdown
// blockquote so embedded headings or template braces cannot alter brief structure.
func QuoteBriefLines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Trim(s, "\n")
	if s == "" {
		return "> (empty)"
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + line
		}
	}
	return strings.Join(lines, "\n")
}

func ScopeRefNamesItem(scopeRef, itemID string) bool {
	for _, part := range strings.Split(scopeRef, ",") {
		if strings.TrimSpace(part) == itemID {
			return true
		}
	}
	return false
}

var (
	VantageAnswerByRe   = regexp.MustCompile(`<!--\s*vantage:\s*answer\b[^>]*\bby="([^"]+)"`)
	VantageNextItemRe   = regexp.MustCompile(`^\s*(?:[0-9]+\.|[-*])\s+(?:💬|✅)\s+\*\*OQ-`)
	VantageTopHeadingRe = regexp.MustCompile(`^#{1,6}\s+`)
)

// extractVantageAnswer extracts a Vantage question's title and owner answer from raw
// Markdown without spawning an external indexer.
func ExtractVantageAnswer(raw []byte, questionID string) (title, answer, by string) {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	start := -1
	headerMarker := "**" + questionID + ":"
	directiveMarker := "id=" + questionID
	for i, line := range lines {
		if strings.Contains(line, headerMarker) {
			start = i
			_, rest, _ := strings.Cut(line, headerMarker)
			rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "**"))
			title = rest
			break
		}
		if strings.Contains(line, "vantage:") && strings.Contains(line, "question") && strings.Contains(line, directiveMarker) {
			start = i
			break
		}
	}
	if start < 0 {
		// Check whether the question was compacted into a decision ledger line.
		for _, line := range lines {
			if strings.Contains(line, questionID) {
				return "", strings.TrimSpace(line), "owner"
			}
		}
		return "", "", ""
	}

	var block []string
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if VantageTopHeadingRe.MatchString(line) || strings.HasPrefix(trimmed, "<!-- tillr:") || VantageNextItemRe.MatchString(line) {
			break
		}
		if m := VantageAnswerByRe.FindStringSubmatch(line); m != nil {
			by = m[1]
		}
		block = append(block, line)
	}

	// Prefer explicit **Answer:** / <!-- vantage: answer --> block, ignoring the
	// unfilled template placeholder (`_(empty — fill in when decided)_`).
	isPlaceholder := func(s string) bool {
		return strings.Contains(s, "empty — fill in when decided") || strings.Contains(s, "empty - fill in when decided")
	}
	var ansLines []string
	var curLines []string
	capturing := false
	flush := func() {
		if len(curLines) > 0 {
			ansLines = append([]string(nil), curLines...)
			curLines = nil
		}
		capturing = false
	}
	for _, line := range block {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "**Answer") || (strings.Contains(trimmed, "vantage:") && strings.Contains(trimmed, "answer")) {
			flush()
			capturing = true
			if strings.HasPrefix(trimmed, "**Answer") {
				_, rest, ok := strings.Cut(trimmed, ":")
				if ok {
					rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), "**"))
					if rest != "" && !isPlaceholder(rest) {
						curLines = append(curLines, rest)
					} else if isPlaceholder(rest) {
						capturing = false
					}
				}
			}
			continue
		}
		if capturing {
			if strings.HasPrefix(trimmed, "<!--") {
				continue
			}
			cleaned := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			if cleaned != "" && !isPlaceholder(cleaned) {
				curLines = append(curLines, cleaned)
			} else if len(curLines) > 0 || isPlaceholder(cleaned) {
				flush()
			}
		}
	}
	flush()
	if len(ansLines) > 0 {
		return title, strings.Join(ansLines, "\n"), by
	}
	for _, line := range block {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Ruled ") || strings.HasPrefix(trimmed, "> Ruled ") {
			return title, strings.TrimSpace(strings.TrimPrefix(trimmed, ">")), by
		}
	}
	return title, "", by
}
