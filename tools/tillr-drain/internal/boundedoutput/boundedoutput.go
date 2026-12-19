package boundedoutput

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const MaxBytes = 4096

// Plan is a bounded output plus the optional full text that must be persisted later.
type Plan struct {
	Text      string
	FullText  string
	FullPath  string
	Truncated bool
}

// Prepare computes bounded output without touching the filesystem.
func Prepare(text, logPath string) (Plan, error) {
	if len(text) <= MaxBytes {
		return Plan{Text: text}, nil
	}
	fullPath, err := filepath.Abs(logPath)
	if err != nil {
		return Plan{}, fmt.Errorf("resolving output log path %s: %w", logPath, err)
	}
	marker := "\n\n[truncated; full output: " + fullPath + "]\n"
	if len(marker) > MaxBytes {
		return Plan{}, fmt.Errorf("output marker for %s exceeds %d bytes", fullPath, MaxBytes)
	}
	budget := max(0, MaxBytes-len(marker))
	return Plan{
		Text:      truncateUTF8(text, budget) + marker,
		FullText:  text,
		FullPath:  fullPath,
		Truncated: true,
	}, nil
}

// Persist writes the full text of a truncated plan.
func (p Plan) Persist() error {
	if !p.Truncated {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p.FullPath), 0o755); err != nil {
		return fmt.Errorf("creating output log directory %s: %w", filepath.Dir(p.FullPath), err)
	}
	if err := os.WriteFile(p.FullPath, []byte(p.FullText), 0o644); err != nil {
		return fmt.Errorf("writing full output log %s: %w", p.FullPath, err)
	}
	return nil
}

// Bound keeps at most MaxBytes of output in the prompt or tool result. Oversized
// output is preserved at logPath and referenced by its full path.
func Bound(text, logPath string) (string, error) {
	plan, err := Prepare(text, logPath)
	if err != nil {
		return "", err
	}
	if err := plan.Persist(); err != nil {
		return "", err
	}
	return plan.Text, nil
}

// BoundPreserving bounds text like Bound but keeps the protected listing entry
// text[entryStart:entryEnd] (equal to fullEntry) and the latest ref intact in the
// returned text when the cut allows it (D-ORPD3). Pass -1, -1 when no exact span is
// known. The complete text is always persisted to logPath when it is truncated.
func BoundPreserving(text, ref, fullEntry, compactEntry string, entryStart, entryEnd int, logPath string) (string, error) {
	ref = strings.TrimSpace(ref)
	fullEntry = strings.TrimSpace(fullEntry)
	compactEntry = strings.TrimSpace(compactEntry)
	if fullEntry == "" && compactEntry == "" {
		return Bound(text, logPath)
	}
	plan, err := Prepare(text, logPath)
	if err != nil {
		return "", err
	}
	if !plan.Truncated {
		return plan.Text, nil
	}
	marker := "\n\n[truncated; full output: " + plan.FullPath + "]\n"
	cutLen := len(strings.TrimSuffix(plan.Text, marker))
	if entryStart >= 0 && entryEnd > entryStart && entryEnd <= len(text) && entryEnd <= cutLen {
		straddle := -1
		if ref != "" {
			for idx := strings.Index(text, ref); idx >= 0; {
				if idx < cutLen && idx+len(ref) > cutLen {
					straddle = idx
					break
				}
				next := strings.Index(text[idx+1:], ref)
				if next < 0 {
					break
				}
				idx += next + 1
			}
		}
		if straddle < 0 {
			if err := plan.Persist(); err != nil {
				return "", err
			}
			return plan.Text, nil
		}
		safeCut := 0
		if nl := strings.LastIndexByte(text[:straddle], '\n'); nl >= 0 {
			safeCut = nl
		}
		if safeCut >= entryEnd {
			if err := plan.Persist(); err != nil {
				return "", err
			}
			return strings.TrimRight(text[:safeCut], "\n") + marker, nil
		}
	}
	if err := plan.Persist(); err != nil {
		return "", err
	}
	keep := fullEntry
	if keep == "" || len(keep)+len(marker) > MaxBytes {
		keep = compactEntry
	}
	if keep == "" || len(keep)+len(marker) > MaxBytes {
		return "", fmt.Errorf("preserving entry with output marker for %s exceeds %d bytes", plan.FullPath, MaxBytes)
	}
	minIdx := -1
	consider := func(i int) {
		if i >= 0 && (minIdx < 0 || i < minIdx) {
			minIdx = i
		}
	}
	if entryStart >= 0 && entryStart < len(text) {
		consider(entryStart)
	}
	for _, needle := range []string{fullEntry, compactEntry, ref} {
		if needle != "" {
			consider(strings.Index(text, needle))
		}
	}
	prefixSource := text
	if minIdx >= 0 {
		cut := 0
		if nl := strings.LastIndexByte(text[:minIdx], '\n'); nl >= 0 {
			cut = nl
		}
		prefixSource = strings.TrimRight(text[:cut], "\n")
	}
	prefixBudget := MaxBytes - len(marker) - len("\n\n") - len(keep)
	if prefixSource != "" && prefixBudget > 0 {
		if prefix := truncateUTF8(prefixSource, prefixBudget); prefix != "" {
			return prefix + "\n\n" + keep + marker, nil
		}
	}
	return keep + marker, nil
}

func truncateUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	end := 0
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		if size == 0 || i+size > maxBytes {
			break
		}
		end = i + size
		i += size
	}
	return text[:end]
}
