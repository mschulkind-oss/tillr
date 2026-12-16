package boundedoutput

import (
	"fmt"
	"os"
	"path/filepath"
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
