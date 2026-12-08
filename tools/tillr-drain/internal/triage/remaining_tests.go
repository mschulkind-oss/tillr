package triage

import (
	"fmt"
	"strings"
)

const (
	RemainingStatusStillFailing   = "still-failing"
	RemainingStatusAlreadyPassing = "already-passing"
	RemainingStatusMoved          = "moved"
	RemainingStatusOtherCause     = "other-cause"
)

var remainingStatuses = []string{
	RemainingStatusStillFailing,
	RemainingStatusAlreadyPassing,
	RemainingStatusMoved,
	RemainingStatusOtherCause,
}

// RemainingTest records one unmet named test reported in a trunk-repair
// builder's REMAINING-TESTS: section.
type RemainingTest struct {
	Test     string `json:"test"`
	Status   string `json:"status,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Raw      string `json:"raw,omitempty"`
}

// ParseRemainingTests extracts structured entries from any non-empty
// REMAINING-TESTS: section in a builder's report. Returns nil when no
// REMAINING-TESTS: section is present or when it is explicitly empty/none.
func ParseRemainingTests(report string) []RemainingTest {
	if strings.TrimSpace(report) == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(report, "\r\n", "\n"), "\n")
	var entries []RemainingTest
	inSection := false
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if !inSection {
			if inline, ok := matchRemainingTestsHeader(trimmed); ok {
				inSection = true
				entries = nil // keep the last REMAINING-TESTS: section if repeated
				if inline != "" && !isEmptyRemainingMarker(inline) {
					if e, ok := parseRemainingTestLine(inline); ok {
						entries = append(entries, e)
					}
				}
			}
			continue
		}
		if trimmed == "" {
			continue
		}
		if isRemainingSectionTerminator(trimmed) {
			inSection = false
			continue
		}
		if isEmptyRemainingMarker(trimmed) {
			continue
		}
		if e, ok := parseRemainingTestLine(trimmed); ok {
			entries = append(entries, e)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return entries
}

// FormatRemainingTestsSummary formats a concise one-line summary of remaining tests
// for loop logs.
func FormatRemainingTestsSummary(entries []RemainingTest) string {
	if len(entries) == 0 {
		return ""
	}
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Status != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", e.Test, e.Status))
		} else {
			parts = append(parts, e.Test)
		}
	}
	return strings.Join(parts, ", ")
}

func matchRemainingTestsHeader(trimmed string) (string, bool) {
	s := strings.TrimLeft(trimmed, "#")
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "*`")
	upper := strings.ToUpper(s)
	if !strings.HasPrefix(upper, "REMAINING-TESTS:") {
		return "", false
	}
	rest := strings.TrimSpace(s[len("REMAINING-TESTS:"):])
	rest = strings.TrimLeft(rest, "*`")
	return strings.TrimSpace(rest), true
}

func isEmptyRemainingMarker(s string) bool {
	s = strings.TrimSpace(strings.Trim(s, "()[]`*_.-"))
	switch strings.ToLower(s) {
	case "", "none", "n/a", "nil":
		return true
	default:
		return false
	}
}

func isRemainingSectionTerminator(trimmed string) bool {
	if strings.HasPrefix(trimmed, "#") {
		return true
	}
	// Stop at standard report footer/section fields like RESULT:, OBSTACLE:, etc.
	if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
		key := trimmed[:idx]
		if isUpperReportKey(key) {
			return true
		}
	}
	return false
}

func isUpperReportKey(key string) bool {
	if len(key) < 2 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'A' && c <= 'Z') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func parseRemainingTestLine(line string) (RemainingTest, bool) {
	cleaned := stripBulletPrefix(line)
	if cleaned == "" || isEmptyRemainingMarker(cleaned) {
		return RemainingTest{}, false
	}
	lower := strings.ToLower(cleaned)
	for _, status := range remainingStatuses {
		idx := strings.Index(lower, status)
		if idx < 0 {
			continue
		}
		// Ensure word-like boundary around status.
		if idx > 0 && isAlphaNum(lower[idx-1]) {
			continue
		}
		end := idx + len(status)
		if end < len(lower) && isAlphaNum(lower[end]) {
			continue
		}
		before := cleaned[:idx]
		after := cleaned[end:]
		testName := cleanTestToken(before)
		evidence := cleanEvidenceToken(after)
		if testName == "" {
			testName = cleaned
		}
		return RemainingTest{
			Test:     testName,
			Status:   status,
			Evidence: evidence,
			Raw:      cleaned,
		}, true
	}
	// Fallback when no canonical status token appears: split on common separators.
	for _, sep := range []string{" — ", " - ", ": ", " | "} {
		if idx := strings.Index(cleaned, sep); idx > 0 {
			testName := cleanTestToken(cleaned[:idx])
			evidence := strings.TrimSpace(cleaned[idx+len(sep):])
			if testName != "" {
				return RemainingTest{
					Test:     testName,
					Evidence: evidence,
					Raw:      cleaned,
				}, true
			}
		}
	}
	return RemainingTest{
		Test: cleanTestToken(cleaned),
		Raw:  cleaned,
	}, true
}

func stripBulletPrefix(s string) string {
	s = strings.TrimSpace(s)
	for _, prefix := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(s, prefix) {
			return strings.TrimSpace(s[len(prefix):])
		}
	}
	// Numbered list: "1. foo" or "1) foo"
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(s) && (s[i] == '.' || s[i] == ')') && s[i+1] == ' ' {
		return strings.TrimSpace(s[i+2:])
	}
	return s
}

func cleanTestToken(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, " \t:;-—–|([`")
	s = strings.TrimLeft(s, "`")
	s = strings.TrimSpace(s)
	return strings.Trim(s, "`")
}

func cleanEvidenceToken(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, " \t)]}:;-—–|`")
	return strings.TrimSpace(s)
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}
