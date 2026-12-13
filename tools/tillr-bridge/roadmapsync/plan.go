// Package roadmapsync implements deterministic, tracker-agnostic roadmap insertion
// and isolated git worktree synchronization.
package roadmapsync

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var trackerIDPattern = regexp.MustCompile(`\[?\b[A-Z][A-Z0-9-]*-[0-9]+\b\]?:?`)

// Entry describes one roadmap item to insert.
type Entry struct {
	Title string `json:"title"`
	Ref   string `json:"ref,omitempty"`
	Notes string `json:"notes,omitempty"`
}

// PlanResult summarizes a pure roadmap insertion plan.
type PlanResult struct {
	Updated           string
	Inserted          []Entry
	SkippedDuplicates []Entry
	Changed           bool
}

// StripTrackerIDs removes tracker-specific IDs (such as TILLR-123 or YOLO-JAIL-42)
// so tracked roadmap files stay tracker-agnostic.
func StripTrackerIDs(s string) string {
	cleaned := trackerIDPattern.ReplaceAllString(s, " ")
	fields := strings.Fields(cleaned)
	return strings.TrimSpace(strings.Join(fields, " "))
}

func normalizeTitle(s string) string {
	return strings.ToLower(StripTrackerIDs(s))
}

// PlanInsert deterministically inserts non-duplicate entries under heading in doc.
// It strips tracker IDs from titles before deduplication and formatting.
func PlanInsert(doc, heading string, entries []Entry) (PlanResult, error) {
	targetHeading := strings.TrimSpace(heading)
	if targetHeading == "" {
		return PlanResult{}, errors.New("roadmapsync: target heading is required")
	}

	lines := strings.Split(doc, "\n")
	headingLine := -1
	matches := 0
	for i, line := range lines {
		if strings.TrimSpace(line) == targetHeading {
			headingLine = i
			matches++
		}
	}
	if matches == 0 {
		return PlanResult{}, fmt.Errorf("roadmapsync: target heading %q not found", targetHeading)
	}
	if matches > 1 {
		return PlanResult{}, fmt.Errorf("roadmapsync: target heading %q is ambiguous (%d matches)", targetHeading, matches)
	}

	docLower := strings.ToLower(doc)
	seen := make(map[string]struct{})
	var inserted []Entry
	var skipped []Entry

	for _, e := range entries {
		cleanTitle := StripTrackerIDs(e.Title)
		if cleanTitle == "" {
			continue
		}
		norm := strings.ToLower(cleanTitle)
		if _, exists := seen[norm]; exists || strings.Contains(docLower, norm) {
			skipped = append(skipped, e)
			continue
		}
		seen[norm] = struct{}{}
		cleanEntry := Entry{
			Title: cleanTitle,
			Ref:   strings.TrimSpace(e.Ref),
			Notes: strings.TrimSpace(e.Notes),
		}
		inserted = append(inserted, cleanEntry)
	}

	if len(inserted) == 0 {
		return PlanResult{
			Updated:           doc,
			SkippedDuplicates: skipped,
			Changed:           false,
		}, nil
	}

	insertIdx, asTable := findInsertionPoint(lines, headingLine)
	var newLines []string
	for _, e := range inserted {
		if asTable {
			newLines = append(newLines, formatTableRow(e))
		} else {
			newLines = append(newLines, formatBullet(e))
		}
	}

	out := make([]string, 0, len(lines)+len(newLines))
	out = append(out, lines[:insertIdx]...)
	out = append(out, newLines...)
	out = append(out, lines[insertIdx:]...)

	return PlanResult{
		Updated:           strings.Join(out, "\n"),
		Inserted:          inserted,
		SkippedDuplicates: skipped,
		Changed:           true,
	}, nil
}

func findInsertionPoint(lines []string, headingLine int) (int, bool) {
	i := headingLine + 1
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "|") {
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
				i++
			}
			return i, true
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			return i, false
		}
	}
	return headingLine + 1, false
}

func formatBullet(e Entry) string {
	var b strings.Builder
	b.WriteString("- ")
	b.WriteString(e.Title)
	if e.Ref != "" {
		b.WriteString(" (")
		b.WriteString(e.Ref)
		b.WriteString(")")
	}
	if e.Notes != "" {
		b.WriteString(" — ")
		b.WriteString(e.Notes)
	}
	return b.String()
}

func formatTableRow(e Entry) string {
	ref := e.Ref
	if ref == "" {
		ref = "-"
	}
	notes := e.Notes
	if notes == "" {
		notes = "-"
	}
	return fmt.Sprintf("| %s | %s | %s |", escapePipe(e.Title), escapePipe(ref), escapePipe(notes))
}

func escapePipe(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}
