package contextdag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// LeafScoutSlice is the contextdag node ID prefix/name for memoized per-item scout slices.
const LeafScoutSlice = "scout:slice"

const (
	maxScoutSliceFiles   = 40
	maxScoutSliceSummary = 2048
)

// ScoutFileSpan records one file's verified symbols and line spans discovered by scout.
type ScoutFileSpan struct {
	Path    string   `json:"path"`
	Symbols []string `json:"symbols,omitempty"`
	Spans   []string `json:"spans,omitempty"`
}

// ScoutSlice is the Tier-2 memoized scout findings payload anchored to BaseSHA.
type ScoutSlice struct {
	ItemID    string          `json:"item_id"`
	RunID     string          `json:"run_id,omitempty"`
	BaseSHA   string          `json:"base_sha"`
	Summary   string          `json:"summary,omitempty"`
	Files     []ScoutFileSpan `json:"files"`
	CreatedAt time.Time       `json:"created_at"`
}

// ScoutSliceParamsHash returns the deterministic params_hash for an item's scout slice.
func ScoutSliceParamsHash(itemID string) string {
	return hashParams(map[string]string{"item_id": strings.TrimSpace(itemID)})
}

var (
	scoutPathSpanRe = regexp.MustCompile(`([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+(?:\.[A-Za-z0-9]+))(?:#L?(\d+(?:-L?\d+)?)|:(\d+(?:-\d+)?))?`)
	scoutSymbolRe   = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*(?:\\.[A-Za-z_][A-Za-z0-9_]*)?)`")
)

// ExtractScoutSlice parses a scout report/log for verified file paths, line spans,
// and symbol names anchored to baseSHA.
func ExtractScoutSlice(itemID, runID, baseSHA, text string) ScoutSlice {
	slice := ScoutSlice{
		ItemID:    strings.TrimSpace(itemID),
		RunID:     strings.TrimSpace(runID),
		BaseSHA:   strings.TrimSpace(baseSHA),
		CreatedAt: time.Now().UTC(),
	}

	type fileAcc struct {
		symbols map[string]bool
		spans   map[string]bool
	}
	byFile := make(map[string]*fileAcc)
	ensureFile := func(p string) *fileAcc {
		if acc, ok := byFile[p]; ok {
			return acc
		}
		acc := &fileAcc{
			symbols: make(map[string]bool),
			spans:   make(map[string]bool),
		}
		byFile[p] = acc
		return acc
	}

	var summaryLines []string
	for _, rawLine := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		matches := scoutPathSpanRe.FindAllStringSubmatch(line, -1)
		var lineFiles []string
		for _, m := range matches {
			p := strings.TrimPrefix(filepath.ToSlash(m[1]), "./")
			if strings.Contains(p, "..") || strings.Contains(p, "://") {
				continue
			}
			acc := ensureFile(p)
			lineFiles = append(lineFiles, p)
			if m[2] != "" {
				acc.spans["L"+strings.TrimPrefix(m[2], "L")] = true
			} else if m[3] != "" {
				acc.spans["L"+m[3]] = true
			}
		}
		if len(lineFiles) > 0 {
			for _, sm := range scoutSymbolRe.FindAllStringSubmatch(line, -1) {
				sym := sm[1]
				if strings.Contains(sym, "/") || strings.HasSuffix(sym, ".go") || strings.HasSuffix(sym, ".md") {
					continue
				}
				for _, p := range lineFiles {
					byFile[p].symbols[sym] = true
				}
			}
		}
		if len(summaryLines) < 20 && (strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || strings.HasPrefix(line, "## ")) {
			summaryLines = append(summaryLines, line)
		}
	}

	paths := make([]string, 0, len(byFile))
	for p := range byFile {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if len(paths) > maxScoutSliceFiles {
		paths = paths[:maxScoutSliceFiles]
	}

	for _, p := range paths {
		acc := byFile[p]
		slice.Files = append(slice.Files, ScoutFileSpan{
			Path:    p,
			Symbols: mapKeysSorted(acc.symbols),
			Spans:   mapKeysSorted(acc.spans),
		})
	}

	if len(summaryLines) > 0 {
		sum := strings.Join(summaryLines, "\n")
		if len(sum) > maxScoutSliceSummary {
			sum = truncateUTF8Bytes(sum, maxScoutSliceSummary)
		}
		slice.Summary = sum
	} else if trimmed := strings.TrimSpace(text); trimmed != "" {
		if len(trimmed) > maxScoutSliceSummary {
			trimmed = truncateUTF8Bytes(trimmed, maxScoutSliceSummary)
		}
		slice.Summary = trimmed
	}

	return slice
}

// Render formats a ScoutSlice into a concise Markdown section for design/plan briefs.
func (s ScoutSlice) Render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Memoized scout slice (`base_sha`: `%s`)\n\n", shortSHA(s.BaseSHA))
	if s.RunID != "" {
		fmt.Fprintf(&b, "- Source run: `%s`\n", s.RunID)
	}
	if len(s.Files) == 0 {
		b.WriteString("- Verified files: none extracted\n")
	} else {
		b.WriteString("- Verified files and symbols:\n")
		for _, f := range s.Files {
			fmt.Fprintf(&b, "  - `%s`", f.Path)
			if len(f.Spans) > 0 {
				fmt.Fprintf(&b, " (%s)", strings.Join(f.Spans, ", "))
			}
			if len(f.Symbols) > 0 {
				fmt.Fprintf(&b, " — symbols: `%s`", strings.Join(f.Symbols, "`, `"))
			}
			b.WriteByte('\n')
		}
	}
	if s.Summary != "" {
		b.WriteString("\n### Scout summary\n\n")
		b.WriteString(s.Summary)
		b.WriteByte('\n')
	}
	return b.String()
}

// SaveScoutSlice persists a ScoutSlice into the Tier-2 contextdag Store anchored to slice.BaseSHA.
func SaveScoutSlice(store *Store, slice ScoutSlice) (Snapshot, error) {
	if store == nil {
		return Snapshot{}, errors.New("contextdag: store is nil")
	}
	if strings.TrimSpace(slice.ItemID) == "" {
		return Snapshot{}, errors.New("contextdag: item_id is required")
	}
	if slice.CreatedAt.IsZero() {
		slice.CreatedAt = time.Now().UTC()
	}

	watchPaths := make([]string, 0, len(slice.Files))
	for _, f := range slice.Files {
		if f.Path != "" {
			watchPaths = append(watchPaths, f.Path)
		}
	}

	metaBytes, err := json.Marshal(slice)
	if err != nil {
		return Snapshot{}, fmt.Errorf("contextdag: marshal scout slice: %w", err)
	}
	body := slice.Render() + "\n<!-- scout-slice-json: " + string(metaBytes) + " -->\n"

	return store.Put(Snapshot{
		NodeID:     LeafScoutSlice,
		ParamsHash: ScoutSliceParamsHash(slice.ItemID),
		BaseSHA:    slice.BaseSHA,
		WatchPaths: watchPaths,
		CreatedAt:  slice.CreatedAt,
		Body:       body,
	})
}

// LoadScoutSliceForBrief loads the memoized scout slice for itemID and checks staleness
// against headSHA. Returns ("", false, nil) on cache miss.
func LoadScoutSliceForBrief(ctx context.Context, store *Store, itemID, headSHA string) (string, bool, error) {
	if store == nil || strings.TrimSpace(itemID) == "" {
		return "", false, nil
	}
	snap, ok, err := store.Get(LeafScoutSlice, ScoutSliceParamsHash(itemID))
	if err != nil || !ok {
		return "", false, err
	}

	// Strip the trailing JSON comment when rendering into a prompt.
	rendered := snap.Body
	if idx := strings.Index(rendered, "\n<!-- scout-slice-json:"); idx >= 0 {
		rendered = rendered[:idx]
	}
	rendered = strings.TrimSpace(rendered)

	if strings.TrimSpace(headSHA) == "" || strings.TrimSpace(snap.BaseSHA) == "" || snap.BaseSHA == headSHA {
		return rendered + "\n", true, nil
	}

	stale, err := store.CheckStaleness(ctx, snap, headSHA)
	if err != nil {
		return rendered + "\n", false, nil
	}
	if !stale.Stale {
		return rendered + "\n", true, nil
	}
	if len(stale.ChangedFiles) > 0 {
		rendered += fmt.Sprintf("\n> Note: scouted files changed since `%s`: `%s`\n", shortSHA(snap.BaseSHA), strings.Join(stale.ChangedFiles, "`, `"))
	}
	return rendered + "\n", false, nil
}
