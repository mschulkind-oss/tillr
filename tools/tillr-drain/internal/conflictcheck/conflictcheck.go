package conflictcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
)

// The two verdict values `check` may write.
const (
	OutcomePass          = "pass"
	OutcomeContradiction = "contradiction"
)

// The five closed check categories of Section 3.3.
const (
	CategoryMissingPath        = "missing-path"
	CategoryWrongSymbolOrType  = "wrong-symbol-or-type"
	CategoryWrongSchema        = "wrong-schema-or-decoder"
	CategoryBreaksConfig       = "breaks-tracked-config"
	CategoryLedgerOrConflict   = "ledger-or-conflict-mismatch"
	contradictionKeyPrefix     = "answer-contradiction"
	contradictionKeySeparator  = "\x00"
	contradictionKeyTupleJoint = "\n"
)

// Categories lists the closed category IDs in the order Section 3.3 gives them.
var Categories = []string{
	CategoryMissingPath,
	CategoryWrongSymbolOrType,
	CategoryWrongSchema,
	CategoryBreaksConfig,
	CategoryLedgerOrConflict,
}

// Contradiction is one entry of a verdict's contradictions array.
type Contradiction struct {
	Category    string `json:"category"`
	Path        string `json:"path"`
	Claim       string `json:"claim"`
	Checked     string `json:"checked"`
	SymbolOrKey string `json:"symbol_or_key"`
	Actual      string `json:"actual"`
}

// Verdict is the decoded artifacts/verdict of the `check` stage.
type Verdict struct {
	Verdict        string          `json:"verdict"`
	ReadPaths      []string        `json:"read_paths"`
	Contradictions []Contradiction `json:"contradictions"`
}

// Inputs carries the facts about the candidate that a verdict is checked against.
type Inputs struct {
	// ChangedFiles lists every file changed in item_base_sha..head_sha, repo-relative.
	ChangedFiles []string
	// DiffCitesCodeOrConfig reports whether the diff's added lines cite repository code
	// or config paths (see DiffCitesCodeOrConfig).
	DiffCitesCodeOrConfig bool
	// Exists reports whether a normalized repo-relative path exists at head_sha. It is
	// required when DiffCitesCodeOrConfig is true.
	Exists func(string) bool
}

// RootExists returns an Exists function reading the checkout at root.
func RootExists(root string) func(string) bool {
	return func(p string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
		return err == nil
	}
}

// ValidateVerdict decodes raw strictly and checks it against Section 3.4's rules.
// The returned Verdict carries normalized read paths.
func ValidateVerdict(raw []byte, in Inputs) (Verdict, error) {
	if err := splitclosing.UniqueJSON(raw); err != nil {
		return Verdict{}, fmt.Errorf("verdict: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var v Verdict
	if err := dec.Decode(&v); err != nil {
		return Verdict{}, fmt.Errorf("verdict: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Verdict{}, fmt.Errorf("verdict: trailing JSON content")
	}
	if v.Verdict != OutcomePass && v.Verdict != OutcomeContradiction {
		return Verdict{}, fmt.Errorf("verdict: verdict %q is not %q or %q", v.Verdict, OutcomePass, OutcomeContradiction)
	}

	read := map[string]bool{}
	normalized := make([]string, 0, len(v.ReadPaths))
	for _, p := range v.ReadPaths {
		n, err := NormalizePath(p)
		if err != nil {
			return Verdict{}, fmt.Errorf("verdict: read_paths: %w", err)
		}
		if !read[n] {
			read[n] = true
			normalized = append(normalized, n)
		}
	}
	v.ReadPaths = normalized
	var unread []string
	for _, p := range in.ChangedFiles {
		n, err := NormalizePath(p)
		if err != nil {
			return Verdict{}, fmt.Errorf("verdict: changed file: %w", err)
		}
		if !read[n] {
			unread = append(unread, n)
		}
	}
	if len(unread) > 0 {
		sort.Strings(unread)
		return Verdict{}, fmt.Errorf("verdict: read_paths omit changed files: %s", strings.Join(unread, ", "))
	}

	switch v.Verdict {
	case OutcomePass:
		if len(v.Contradictions) > 0 {
			return Verdict{}, fmt.Errorf("verdict: pass carries %d contradictions", len(v.Contradictions))
		}
		if in.DiffCitesCodeOrConfig {
			if in.Exists == nil {
				return Verdict{}, fmt.Errorf("verdict: no existence check for a diff citing code or config")
			}
			found := false
			for _, p := range v.ReadPaths {
				if p != "docs" && !strings.HasPrefix(p, "docs/") && in.Exists(p) {
					found = true
					break
				}
			}
			if !found {
				return Verdict{}, fmt.Errorf("verdict: pass on a diff citing code or config read no existing path outside docs/")
			}
		}
	case OutcomeContradiction:
		if len(v.Contradictions) == 0 {
			return Verdict{}, fmt.Errorf("verdict: contradiction carries no contradictions")
		}
	}
	for i, c := range v.Contradictions {
		if err := validateContradiction(c); err != nil {
			return Verdict{}, fmt.Errorf("verdict: contradictions[%d]: %w", i, err)
		}
	}
	return v, nil
}

func validateContradiction(c Contradiction) error {
	known := false
	for _, cat := range Categories {
		if c.Category == cat {
			known = true
			break
		}
	}
	if !known {
		return fmt.Errorf("category %q is not one of %s", c.Category, strings.Join(Categories, ", "))
	}
	for _, f := range []struct{ name, value string }{
		{"path", c.Path},
		{"claim", c.Claim},
		{"checked", c.Checked},
		{"symbol_or_key", c.SymbolOrKey},
		{"actual", c.Actual},
	} {
		if strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("%s is empty", f.name)
		}
	}
	return nil
}

// NormalizePath cleans a repo-relative slash path, refusing absolute paths and paths
// that leave the repository.
func NormalizePath(p string) (string, error) {
	s := strings.TrimSpace(p)
	if s == "" {
		return "", fmt.Errorf("empty path")
	}
	s = strings.ReplaceAll(s, "\\", "/")
	if strings.HasPrefix(s, "/") || filepath.IsAbs(s) {
		return "", fmt.Errorf("path %q is not repo-relative", p)
	}
	s = path.Clean(s)
	if s == "." || s == ".." || strings.HasPrefix(s, "../") {
		return "", fmt.Errorf("path %q is outside the repository", p)
	}
	return s, nil
}

// citationPattern matches a reference to repository code or config: a path under a
// code or config root (optionally behind relative ../ hops, as a document link writes
// it) or a file with a code or config extension.
var citationPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])(?:\.\./|\./)*(?:(?:tools|config|cmd|internal|bin|yolo-packs)/[A-Za-z0-9_@./-]+|[A-Za-z0-9_@./-]+\.(?:go|json|toml|sh|py|ya?ml|ts|js))(?:[^A-Za-z0-9_]|$)`)

// DiffCitesCodeOrConfig reports whether any added line of a unified diff cites a
// repository code or config path. File header lines (`+++`) are not added lines.
func DiffCitesCodeOrConfig(diff string) bool {
	for _, line := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		if citationPattern.MatchString(line[1:]) {
			return true
		}
	}
	return false
}

type keyTuple struct{ category, checked, symbol string }

// ContradictionKey canonicalizes the sorted, deduplicated (category, checked,
// symbol_or_key) tuples of cs, so rewording claim or actual leaves the key unchanged.
func ContradictionKey(cs []Contradiction) string {
	seen := map[keyTuple]bool{}
	tuples := make([]keyTuple, 0, len(cs))
	for _, c := range cs {
		t := keyTuple{strings.TrimSpace(c.Category), strings.TrimSpace(c.Checked), strings.TrimSpace(c.SymbolOrKey)}
		if !seen[t] {
			seen[t] = true
			tuples = append(tuples, t)
		}
	}
	sort.Slice(tuples, func(i, j int) bool {
		a, b := tuples[i], tuples[j]
		if a.category != b.category {
			return a.category < b.category
		}
		if a.checked != b.checked {
			return a.checked < b.checked
		}
		return a.symbol < b.symbol
	})
	lines := make([]string, len(tuples))
	for i, t := range tuples {
		lines[i] = strings.Join([]string{contradictionKeyPrefix, t.category, t.checked, t.symbol}, contradictionKeySeparator)
	}
	return strings.Join(lines, contradictionKeyTupleJoint)
}

// FormatContradictions renders every entry of cs as a Markdown table in a
// deterministic order, independent of the order `check` wrote them in.
func FormatContradictions(cs []Contradiction) string {
	rows := append([]Contradiction(nil), cs...)
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		for _, pair := range [][2]string{
			{a.Category, b.Category},
			{a.Checked, b.Checked},
			{a.SymbolOrKey, b.SymbolOrKey},
			{a.Path, b.Path},
			{a.Claim, b.Claim},
			{a.Actual, b.Actual},
		} {
			if pair[0] != pair[1] {
				return pair[0] < pair[1]
			}
		}
		return false
	})
	var b strings.Builder
	b.WriteString("| # | category | path | claim | checked | symbol_or_key | actual |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
	for i, c := range rows {
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s |\n", i+1,
			cell(c.Category), cell(c.Path), cell(c.Claim), cell(c.Checked), cell(c.SymbolOrKey), cell(c.Actual))
	}
	return b.String()
}

func cell(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.ReplaceAll(s, "|", `\|`)
}
