package conflictcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

	// VerdictSchemaDescription is the exact field contract exposed to check judges.
	VerdictSchemaDescription = "Required top-level JSON fields: verdict (string, exactly pass or contradiction), read_paths (array of repository-relative strings), and contradictions (array). Optional top-level field: corrections (array). Each contradictions entry requires exactly these string fields: category, path, claim, checked, symbol_or_key, actual. Each corrections entry requires exactly these string fields: path, old, new; no other field is accepted at the top level or inside contradictions or corrections. End the check report with RESULT: done for either verdict, including contradiction; reserve RESULT: blocked for an obstacle."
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

// Correction is one bounded mechanical wrong-symbol-or-type substitution emitted by
// `check` for tillr-drain to apply to a changed docs/ file.
type Correction struct {
	Path string `json:"path"`
	Old  string `json:"old"`
	New  string `json:"new"`
}

// Verdict is the decoded artifacts/verdict of the `check` stage.
type Verdict struct {
	Verdict        string          `json:"verdict"`
	ReadPaths      []string        `json:"read_paths"`
	Contradictions []Contradiction `json:"contradictions"`
	Corrections    []Correction    `json:"corrections,omitempty"`
}

// Inputs carries the facts about the candidate that a verdict is checked against.
type Inputs struct {
	// ChangedFiles lists every file touched by the candidate's own diff, repo-relative.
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
	if err := validateVerdictFieldShape(raw); err != nil {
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
		if len(v.Corrections) > 0 {
			return Verdict{}, fmt.Errorf("verdict: pass carries %d corrections", len(v.Corrections))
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
	for i, corr := range v.Corrections {
		norm, err := validateCorrectionShape(corr)
		if err != nil {
			return Verdict{}, fmt.Errorf("verdict: corrections[%d]: %w", i, err)
		}
		v.Corrections[i].Path = norm
	}
	return v, nil
}

func validateVerdictFieldShape(raw []byte) error {
	var verdict map[string]json.RawMessage
	if err := json.Unmarshal(raw, &verdict); err != nil {
		return fmt.Errorf("JSON schema: expected an object; %s", err)
	}
	if verdict == nil {
		return fmt.Errorf("JSON schema: expected an object; %s", VerdictSchemaDescription)
	}
	required := []string{"verdict", "read_paths", "contradictions"}
	optional := []string{"corrections"}
	if err := validateExactFields("verdict object", verdict, required, optional); err != nil {
		return err
	}
	if err := validateNestedFields("contradictions", verdict["contradictions"], []string{"category", "path", "claim", "checked", "symbol_or_key", "actual"}); err != nil {
		return err
	}
	if rawCorrections, ok := verdict["corrections"]; ok {
		if err := validateNestedFields("corrections", rawCorrections, []string{"path", "old", "new"}); err != nil {
			return err
		}
	}
	return nil
}

func validateNestedFields(name string, raw json.RawMessage, required []string) error {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("JSON schema: %s must be an array of objects with exactly these fields %q: %w", name, required, err)
	}
	for i, entryRaw := range entries {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(entryRaw, &entry); err != nil || entry == nil {
			return fmt.Errorf("JSON schema: %s[%d] must be an object with exactly these fields %q", name, i, required)
		}
		if err := validateExactFields(fmt.Sprintf("%s[%d]", name, i), entry, required, nil); err != nil {
			return err
		}
	}
	return nil
}

func validateExactFields(subject string, fields map[string]json.RawMessage, required, optional []string) error {
	requiredSet := make(map[string]bool, len(required))
	optionalSet := make(map[string]bool, len(optional))
	for _, name := range required {
		requiredSet[name] = true
	}
	for _, name := range optional {
		optionalSet[name] = true
	}
	var missing, unknown []string
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			missing = append(missing, name)
		}
	}
	for name := range fields {
		if !requiredSet[name] && !optionalSet[name] {
			unknown = append(unknown, name)
		}
	}
	if len(missing) == 0 && len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return fmt.Errorf("JSON schema: %s: missing required fields %q; unknown fields %q; expected required fields %q and optional fields %q", subject, missing, unknown, required, optional)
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

func validateCorrectionShape(c Correction) (string, error) {
	norm, err := NormalizePath(c.Path)
	if err != nil {
		return "", fmt.Errorf("path: %w", err)
	}
	if strings.TrimSpace(c.Old) == "" {
		return "", fmt.Errorf("old is empty")
	}
	if strings.TrimSpace(c.New) == "" {
		return "", fmt.Errorf("new is empty")
	}
	if c.Old == c.New {
		return "", fmt.Errorf("old and new are identical")
	}
	return norm, nil
}

// CorrectionInputs carries the diff and checkout facts needed to validate and apply
// bounded mechanical wrong-symbol-or-type corrections.
type CorrectionInputs struct {
	// ChangedFiles lists every file touched by the candidate's own diff, repo-relative.
	ChangedFiles []string
	// DiffText is the unified diff of the candidate's own changes.
	DiffText string
	// ReadFile reads a normalized repo-relative path from the checkout at head_sha.
	ReadFile func(string) ([]byte, error)
	// SymbolExists reports whether a symbol name is live at head_sha.
	SymbolExists func(string) bool
}

// RootReadFile returns a ReadFile function reading from the checkout at root.
func RootReadFile(root string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	}
}

// RootSymbolExists reports whether a symbol name appears as a live symbol in non-docs/
// repository files at root.
func RootSymbolExists(root string) func(string) bool {
	return func(sym string) bool {
		sym = strings.TrimSpace(sym)
		if sym == "" {
			return false
		}
		var prefix, member string
		if dot := strings.LastIndex(sym, "."); dot > 0 && dot < len(sym)-1 {
			prefix, member = sym[:dot], sym[dot+1:]
		}
		found := false
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if name == ".git" || name == ".tillr" || name == ".forks" || name == "node_modules" || name == "vendor" {
					return filepath.SkipDir
				}
				rel, relErr := filepath.Rel(root, p)
				if relErr == nil && filepath.ToSlash(rel) == "docs" {
					return filepath.SkipDir
				}
				return nil
			}
			info, statErr := d.Info()
			if statErr != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
				return nil
			}
			raw, readErr := os.ReadFile(p)
			if readErr != nil || bytes.IndexByte(raw, 0) >= 0 {
				return nil
			}
			text := string(raw)
			if containsSymbol(text, sym) {
				found = true
				return fs.SkipAll
			}
			if member != "" && containsSymbol(text, member) {
				rel, _ := filepath.Rel(root, p)
				if containsSymbol(text, prefix) || strings.Contains(filepath.ToSlash(rel), prefix) {
					found = true
					return fs.SkipAll
				}
			}
			return nil
		})
		return found
	}
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func containsSymbol(text, sym string) bool {
	if sym == "" {
		return false
	}
	checkStart := isIdentByte(sym[0])
	checkEnd := isIdentByte(sym[len(sym)-1])
	offset := 0
	for {
		idx := strings.Index(text[offset:], sym)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(sym)
		startOK := !checkStart || pos == 0 || !isIdentByte(text[pos-1])
		endOK := !checkEnd || end == len(text) || !isIdentByte(text[end])
		if startOK && endOK {
			return true
		}
		offset = pos + 1
	}
}

type replacementSpan struct {
	start int
	end   int
	new   string
}

type fileReplacementPlan struct {
	path    string
	content string
	spans   []replacementSpan
}

// ValidateCorrections checks that v carries a non-empty corrections list where every
// contradiction is CategoryWrongSymbolOrType and every correction is an unambiguous,
// unique substitution on a changed docs/ file targeting a live symbol at head_sha.
func ValidateCorrections(v Verdict, in CorrectionInputs) error {
	_, err := planCorrections(v, in)
	return err
}

// ApplyCorrections validates v.Corrections and applies the mechanical replacements to
// the changed docs/ files under root, returning the sorted list of modified paths.
func ApplyCorrections(root string, v Verdict, in CorrectionInputs) ([]string, error) {
	if in.ReadFile == nil {
		in.ReadFile = RootReadFile(root)
	}
	if in.SymbolExists == nil {
		in.SymbolExists = RootSymbolExists(root)
	}
	plans, err := planCorrections(v, in)
	if err != nil {
		return nil, err
	}
	modified := make([]string, 0, len(plans))
	for _, fp := range plans {
		sort.Slice(fp.spans, func(i, j int) bool {
			return fp.spans[i].start > fp.spans[j].start
		})
		updated := fp.content
		for _, sp := range fp.spans {
			updated = updated[:sp.start] + sp.new + updated[sp.end:]
		}
		target := filepath.Join(root, filepath.FromSlash(fp.path))
		mode := fs.FileMode(0o644)
		if info, statErr := os.Stat(target); statErr == nil {
			mode = info.Mode().Perm()
		}
		if err := os.WriteFile(target, []byte(updated), mode); err != nil {
			return nil, fmt.Errorf("corrections: write %s: %w", fp.path, err)
		}
		modified = append(modified, fp.path)
	}
	return modified, nil
}

func planCorrections(v Verdict, in CorrectionInputs) ([]fileReplacementPlan, error) {
	if v.Verdict != OutcomeContradiction {
		return nil, fmt.Errorf("corrections: verdict is %q, want %q", v.Verdict, OutcomeContradiction)
	}
	if len(v.Contradictions) == 0 {
		return nil, fmt.Errorf("corrections: contradictions list is empty")
	}
	if len(v.Corrections) == 0 {
		return nil, fmt.Errorf("corrections: list is empty")
	}
	if in.ReadFile == nil {
		return nil, fmt.Errorf("corrections: ReadFile is required")
	}
	if in.SymbolExists == nil {
		return nil, fmt.Errorf("corrections: SymbolExists is required")
	}
	changedSet := make(map[string]bool, len(in.ChangedFiles))
	for _, p := range in.ChangedFiles {
		n, err := NormalizePath(p)
		if err != nil {
			return nil, fmt.Errorf("corrections: changed file: %w", err)
		}
		changedSet[n] = true
	}
	contrPerPath := map[string]int{}
	for i, c := range v.Contradictions {
		if c.Category != CategoryWrongSymbolOrType {
			return nil, fmt.Errorf("corrections: contradictions[%d] has category %q, want %q", i, c.Category, CategoryWrongSymbolOrType)
		}
		normCPath, err := NormalizePath(c.Path)
		if err != nil {
			return nil, fmt.Errorf("corrections: contradictions[%d]: path: %w", i, err)
		}
		if !strings.HasPrefix(normCPath, "docs/") {
			return nil, fmt.Errorf("corrections: contradictions[%d]: path %q is outside docs/", i, normCPath)
		}
		if !changedSet[normCPath] {
			return nil, fmt.Errorf("corrections: contradictions[%d]: path %q is not in changed files", i, normCPath)
		}
		contrPerPath[normCPath]++
	}
	addedByFile := diffAddedByFile(in.DiffText)
	corrPerPath := map[string]int{}
	byFile := map[string]*fileReplacementPlan{}
	for i, corr := range v.Corrections {
		normPath, err := validateCorrectionShape(corr)
		if err != nil {
			return nil, fmt.Errorf("corrections[%d]: %w", i, err)
		}
		if !strings.HasPrefix(normPath, "docs/") {
			return nil, fmt.Errorf("corrections[%d]: path %q is outside docs/", i, normPath)
		}
		if !changedSet[normPath] {
			return nil, fmt.Errorf("corrections[%d]: path %q is not in changed files", i, normPath)
		}
		added := addedByFile[normPath]
		if n := strings.Count(added, corr.Old); n != 1 {
			return nil, fmt.Errorf("corrections[%d]: old %q matched %d times in diff for %s, want 1", i, corr.Old, n, normPath)
		}
		fp := byFile[normPath]
		if fp == nil {
			raw, err := in.ReadFile(normPath)
			if err != nil {
				return nil, fmt.Errorf("corrections[%d]: read %s: %w", i, normPath, err)
			}
			fp = &fileReplacementPlan{path: normPath, content: string(raw)}
			byFile[normPath] = fp
		}
		if n := strings.Count(fp.content, corr.Old); n != 1 {
			return nil, fmt.Errorf("corrections[%d]: old %q matched %d times in %s, want 1", i, corr.Old, n, normPath)
		}
		start := strings.Index(fp.content, corr.Old)
		end := start + len(corr.Old)
		for _, prev := range fp.spans {
			if start < prev.end && prev.start < end {
				return nil, fmt.Errorf("corrections[%d]: overlaps an earlier correction in %s", i, normPath)
			}
		}
		if !in.SymbolExists(corr.New) {
			return nil, fmt.Errorf("corrections[%d]: new symbol %q is not live at head_sha", i, corr.New)
		}
		fp.spans = append(fp.spans, replacementSpan{start: start, end: end, new: corr.New})
		corrPerPath[normPath]++
	}
	for p, count := range contrPerPath {
		if corrPerPath[p] < count {
			return nil, fmt.Errorf("corrections: %s has %d contradiction(s) but only %d correction(s)", p, count, corrPerPath[p])
		}
	}
	paths := make([]string, 0, len(byFile))
	for p := range byFile {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	plans := make([]fileReplacementPlan, 0, len(paths))
	for _, p := range paths {
		plans = append(plans, *byFile[p])
	}
	return plans, nil
}

func diffAddedByFile(diff string) map[string]string {
	out := map[string]string{}
	var current string
	var buf strings.Builder
	flush := func() {
		if current != "" && buf.Len() > 0 {
			out[current] += buf.String()
		}
		buf.Reset()
	}
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			current = ""
		case strings.HasPrefix(line, "+++ "):
			flush()
			p := strings.TrimPrefix(line, "+++ ")
			if p == "/dev/null" {
				current = ""
				continue
			}
			p = strings.TrimPrefix(p, "b/")
			if norm, err := NormalizePath(p); err == nil {
				current = norm
			} else {
				current = ""
			}
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && current != "":
			buf.WriteString(line[1:])
			buf.WriteByte('\n')
		}
	}
	flush()
	return out
}
