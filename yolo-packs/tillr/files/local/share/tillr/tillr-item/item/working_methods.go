// Architecture and invariants: docs/reference/tillr-working-methods.md
package item

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// WorkingMethodMalformedKind is the event a malformed working-method entry is logged under
// without failing the work that carried it (D-WM1).
const WorkingMethodMalformedKind = "item.working-method-malformed"

// MaxWorkingMethodsPerRun is the most entries one ending call may carry (D-WM3).
const MaxWorkingMethodsPerRun = 3

// Origins and states a working_methods row takes (D-WM1).
const (
	WorkingMethodOriginTracked   = "tracked"
	WorkingMethodOriginRunStaged = "run-staged"

	WorkingMethodStateActive    = "active"
	WorkingMethodStateCandidate = "candidate"
	WorkingMethodStateSuspect   = "suspect"
	WorkingMethodStateRetired   = "retired"

	// WorkingMethodRemovedReason is the retired_reason of a tracked row whose heading
	// left the tracked file (D-WM5).
	WorkingMethodRemovedReason = "removed-from-tracked-file"
)

// workingMethodsDDL holds the four additive tables of the working-methods design (D-WM1).
const workingMethodsDDL = `CREATE TABLE IF NOT EXISTS working_methods (
  method_key     TEXT PRIMARY KEY,
  origin         TEXT NOT NULL CHECK (origin IN ('tracked', 'run-staged')),
  state          TEXT NOT NULL CHECK (state IN ('active', 'candidate', 'suspect', 'retired')),
  summary        TEXT NOT NULL,
  commands_json  TEXT NOT NULL,
  paths_json     TEXT NOT NULL,
  symptom        TEXT NOT NULL DEFAULT '',
  recipe         TEXT NOT NULL,
  retire_when    TEXT NOT NULL,
  content_hash   TEXT NOT NULL,
  verified_sha   TEXT NOT NULL DEFAULT '',
  retired_reason TEXT NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS working_method_reports (
  report_id      TEXT PRIMARY KEY,
  method_key     TEXT NOT NULL,
  source_item_id TEXT NOT NULL,
  source_run_id  TEXT NOT NULL,
  landed_sha     TEXT NOT NULL DEFAULT '',
  entry_hash     TEXT NOT NULL,
  disposition    TEXT NOT NULL,
  created_at     INTEGER NOT NULL,
  UNIQUE (source_run_id, entry_hash)
);
CREATE INDEX IF NOT EXISTS working_method_reports_key ON working_method_reports (method_key);
CREATE TABLE IF NOT EXISTS working_method_deliveries (
  run_id        TEXT NOT NULL,
  item_id       TEXT NOT NULL,
  method_key    TEXT NOT NULL,
  content_hash  TEXT NOT NULL,
  delivery_kind TEXT NOT NULL CHECK (delivery_kind IN ('staged-brief', 'obstacle-answer')),
  delivered_at  INTEGER NOT NULL,
  PRIMARY KEY (run_id, method_key, content_hash)
);
CREATE TABLE IF NOT EXISTS working_method_failures (
  failure_id   TEXT PRIMARY KEY,
  method_key   TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  item_id      TEXT NOT NULL,
  run_id       TEXT NOT NULL,
  command      TEXT NOT NULL DEFAULT '',
  evidence     TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS working_method_failures_key ON working_method_failures (method_key, content_hash);`

func init() {
	if err := store.RegisterDDL("working-methods", workingMethodsDDL); err != nil {
		panic(err)
	}
	if err := event.Register(WorkingMethodMalformedKind, Utility); err != nil {
		panic(err)
	}
}

// WorkingMethodEntry is one working method: a compact operational recipe for a tool or
// environment need (docs/reference/tillr-working-methods.md, D-WM3).
type WorkingMethodEntry struct {
	MethodKey  string   `json:"method_key"`
	Summary    string   `json:"summary"`
	Commands   []string `json:"commands"`
	Paths      []string `json:"paths,omitempty"`
	Symptom    string   `json:"symptom,omitempty"`
	Recipe     string   `json:"recipe"`
	RetireWhen string   `json:"retire_when"`
}

// Per-entry bounds, in UTF-8 bytes unless noted (D-WM3).
const (
	maxMethodKeyBytes    = 64
	maxSummaryBytes      = 120
	maxCommands          = 8
	maxCommandBytes      = 80
	maxPaths             = 16
	maxSymptomBytes      = 160
	maxRecipeBytes       = 600
	maxRecipeLines       = 8
	maxRetireWhenBytes   = 200
	recipeIndent         = "    "
	workingMethodsHeader = "# Working methods\n"
)

var (
	methodKeyShape    = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*$`)
	forbiddenItemID   = regexp.MustCompile(`\bitem-[a-z0-9-]+\b`)
	forbiddenRunID    = regexp.MustCompile(`\brun-[a-z0-9-]+-a[0-9]+\b`)
	methodHeading     = regexp.MustCompile(`^###\s+(.*?)\s*$`)
	methodHeadingBody = regexp.MustCompile(`^([^\s:]+):\s+(.+)$`)
	anyHeading        = regexp.MustCompile(`^#{1,6}\s`)
	methodField       = regexp.MustCompile(`^- \*\*(Commands|Paths|Symptom|Retire when|Recipe):\*\*\s*(.*)$`)
)

// NormalizeEntry returns the entry in canonical form: whitespace collapsed in the
// single-line fields, command and path lists cleaned, recipe lines right-trimmed with
// blank edge lines removed. It does not judge the entry; ValidateEntry does.
func NormalizeEntry(e WorkingMethodEntry) WorkingMethodEntry {
	out := WorkingMethodEntry{
		MethodKey:  strings.TrimSpace(e.MethodKey),
		Summary:    collapseSpace(e.Summary),
		Symptom:    collapseSpace(e.Symptom),
		RetireWhen: collapseSpace(e.RetireWhen),
	}
	for _, c := range e.Commands {
		out.Commands = append(out.Commands, collapseSpace(c))
	}
	for _, p := range e.Paths {
		p = strings.TrimSpace(p)
		if p != "" {
			p = strings.TrimRight(p, "/")
			if p != "" {
				p = path.Clean(p)
			}
		}
		out.Paths = append(out.Paths, p)
	}
	lines := strings.Split(strings.ReplaceAll(e.Recipe, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\r")
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	out.Recipe = strings.Join(lines, "\n")
	return out
}

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// ValidateEntry enforces every per-entry bound and hygiene rule on the entry as written
// (D-WM3): key shape, field sizes, single-line fields, cleaned repository-relative paths,
// and no item IDs, run IDs or durable scratch paths anywhere. Canonical whitespace is
// applied first, so "pip   install" counts as "pip install". It returns the first fault.
func ValidateEntry(e WorkingMethodEntry) error {
	for _, f := range []struct{ name, v string }{
		{"summary", e.Summary}, {"symptom", e.Symptom}, {"retire_when", e.RetireWhen},
	} {
		if strings.ContainsAny(f.v, "\r\n") {
			return fmt.Errorf("working method %s must be a single line", f.name)
		}
	}
	e = NormalizeEntry(e)
	if n := len(e.MethodKey); n < 1 || n > maxMethodKeyBytes || !methodKeyShape.MatchString(e.MethodKey) {
		return fmt.Errorf("working method method_key must be 1..%d ASCII bytes matching %s", maxMethodKeyBytes, methodKeyShape)
	}
	if n := len(e.Summary); n < 1 || n > maxSummaryBytes {
		return fmt.Errorf("working method summary must be 1..%d bytes", maxSummaryBytes)
	}
	if n := len(e.Commands); n < 1 || n > maxCommands {
		return fmt.Errorf("working method commands must hold 1..%d entries", maxCommands)
	}
	for _, c := range e.Commands {
		if n := len(c); n < 1 || n > maxCommandBytes {
			return fmt.Errorf("working method command must be 1..%d bytes", maxCommandBytes)
		}
	}
	if len(e.Paths) > maxPaths {
		return fmt.Errorf("working method paths must hold 0..%d entries", maxPaths)
	}
	for _, p := range e.Paths {
		if p == "" || p == "." || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, "\\") {
			return fmt.Errorf("working method path %q must be a cleaned repo-relative prefix", p)
		}
	}
	if len(e.Symptom) > maxSymptomBytes {
		return fmt.Errorf("working method symptom must be at most %d bytes", maxSymptomBytes)
	}
	if n := len(e.Recipe); n < 1 || n > maxRecipeBytes {
		return fmt.Errorf("working method recipe must be 1..%d bytes", maxRecipeBytes)
	}
	if strings.Count(e.Recipe, "\n")+1 > maxRecipeLines {
		return fmt.Errorf("working method recipe must be at most %d lines", maxRecipeLines)
	}
	if n := len(e.RetireWhen); n < 1 || n > maxRetireWhenBytes {
		return fmt.Errorf("working method retire_when must be 1..%d bytes", maxRetireWhenBytes)
	}
	for _, text := range entryTexts(e) {
		if !utf8.ValidString(text) {
			return fmt.Errorf("working method text must be valid UTF-8")
		}
		if forbiddenItemID.MatchString(text) {
			return fmt.Errorf("working method names an item id (%q); write it in repository terms", forbiddenItemID.FindString(text))
		}
		if forbiddenRunID.MatchString(text) {
			return fmt.Errorf("working method names a run id (%q); write it in repository terms", forbiddenRunID.FindString(text))
		}
		if strings.Contains(text, ".yolo/durable") || strings.Contains(text, "YOLO_DURABLE_DIR") {
			return fmt.Errorf("working method cites a durable scratch path; write the command, not the scratch location")
		}
	}
	return nil
}

// ValidateEntries validates one ending call's entries: at most MaxWorkingMethodsPerRun,
// each valid, no repeated key.
func ValidateEntries(entries []WorkingMethodEntry) error {
	if len(entries) > MaxWorkingMethodsPerRun {
		return fmt.Errorf("an ending call carries at most %d working methods, got %d", MaxWorkingMethodsPerRun, len(entries))
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if err := ValidateEntry(e); err != nil {
			return err
		}
		key := strings.TrimSpace(e.MethodKey)
		if seen[key] {
			return fmt.Errorf("working method %q is repeated in one ending call", key)
		}
		seen[key] = true
	}
	return nil
}

func entryTexts(e WorkingMethodEntry) []string {
	texts := []string{e.MethodKey, e.Summary, e.Symptom, e.Recipe, e.RetireWhen}
	texts = append(texts, e.Commands...)
	return append(texts, e.Paths...)
}

// RenderEntry renders one entry as its canonical tracked-Markdown section. The entry must
// already be valid; the output carries no item or run id because ValidateEntry refuses
// them.
func RenderEntry(e WorkingMethodEntry) string {
	e = NormalizeEntry(e)
	var b strings.Builder
	fmt.Fprintf(&b, "### %s: %s\n\n", e.MethodKey, e.Summary)
	fmt.Fprintf(&b, "- **Commands:** %s\n", joinSpans(e.Commands))
	if len(e.Paths) > 0 {
		fmt.Fprintf(&b, "- **Paths:** %s\n", joinSpans(e.Paths))
	}
	if e.Symptom != "" {
		fmt.Fprintf(&b, "- **Symptom:** %s\n", codeSpan(e.Symptom))
	}
	fmt.Fprintf(&b, "- **Retire when:** %s\n", e.RetireWhen)
	b.WriteString("- **Recipe:**\n")
	for _, l := range strings.Split(e.Recipe, "\n") {
		if l == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString(recipeIndent + l + "\n")
	}
	return b.String()
}

// RenderWorkingMethods renders the canonical tracked file: a fixed title, then every
// entry ordered by method_key. Parsing the output returns the same entries.
func RenderWorkingMethods(entries []WorkingMethodEntry) string {
	sorted := make([]WorkingMethodEntry, len(entries))
	for i, e := range entries {
		sorted[i] = NormalizeEntry(e)
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].MethodKey < sorted[j].MethodKey })
	var b strings.Builder
	b.WriteString(workingMethodsHeader)
	for _, e := range sorted {
		b.WriteString("\n")
		b.WriteString(RenderEntry(e))
	}
	return b.String()
}

// EntryHash is the content_hash of an entry: sha256 of its canonical section.
func EntryHash(e WorkingMethodEntry) string {
	sum := sha256.Sum256([]byte(RenderEntry(e)))
	return hex.EncodeToString(sum[:])
}

// WorkingMethodProblem is one tracked section that did not parse or validate. Key is the
// heading's method key when the heading named one, so a broken body does not read as a
// deleted heading.
type WorkingMethodProblem struct {
	Key     string
	Line    int
	Message string
}

// ParseWorkingMethods reads the tracked Markdown file. Every level-3 section is one entry;
// text outside sections (a title, an introduction) is ignored. A section that is
// malformed or invalid, or repeats an earlier key, is reported as a problem and left out
// of the entries. Entries are returned in file order, normalized.
func ParseWorkingMethods(content []byte) ([]WorkingMethodEntry, []WorkingMethodProblem) {
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	var entries []WorkingMethodEntry
	var problems []WorkingMethodProblem
	seen := map[string]bool{}
	for i := 0; i < len(lines); i++ {
		m := methodHeading.FindStringSubmatch(lines[i])
		if m == nil || strings.HasPrefix(lines[i], "####") {
			continue
		}
		start := i
		end := i + 1
		for end < len(lines) && !anyHeading.MatchString(lines[end]) {
			end++
		}
		i = end - 1
		key := ""
		if hm := methodHeadingBody.FindStringSubmatch(m[1]); hm != nil {
			key = hm[1]
		}
		e, err := parseSection(m[1], lines[start+1:end])
		if err == nil {
			err = ValidateEntry(e)
		}
		if err == nil && seen[e.MethodKey] {
			err = fmt.Errorf("working method %q is repeated in the file", e.MethodKey)
		}
		if err != nil {
			problems = append(problems, WorkingMethodProblem{Key: key, Line: start + 1, Message: err.Error()})
			continue
		}
		seen[e.MethodKey] = true
		entries = append(entries, e)
	}
	return entries, problems
}

func parseSection(heading string, body []string) (WorkingMethodEntry, error) {
	hm := methodHeadingBody.FindStringSubmatch(heading)
	if hm == nil {
		return WorkingMethodEntry{}, fmt.Errorf("heading must read `### <method_key>: <summary>`")
	}
	e := WorkingMethodEntry{MethodKey: hm[1], Summary: hm[2]}
	seen := map[string]bool{}
	for i := 0; i < len(body); i++ {
		line := body[i]
		if strings.TrimSpace(line) == "" {
			continue
		}
		fm := methodField.FindStringSubmatch(line)
		if fm == nil {
			return e, fmt.Errorf("unexpected line %q in a working method section", line)
		}
		field, value := fm[1], strings.TrimSpace(fm[2])
		if seen[field] {
			return e, fmt.Errorf("field %s is repeated", field)
		}
		seen[field] = true
		switch field {
		case "Commands":
			spans, err := parseSpans(value)
			if err != nil {
				return e, fmt.Errorf("Commands: %v", err)
			}
			e.Commands = spans
		case "Paths":
			spans, err := parseSpans(value)
			if err != nil {
				return e, fmt.Errorf("Paths: %v", err)
			}
			e.Paths = spans
		case "Symptom":
			spans, err := parseSpans(value)
			if err != nil || len(spans) != 1 {
				return e, fmt.Errorf("Symptom must be one code span")
			}
			e.Symptom = spans[0]
		case "Retire when":
			e.RetireWhen = value
		case "Recipe":
			if value != "" {
				return e, fmt.Errorf("Recipe lines go on indented lines below the field")
			}
			var recipe []string
			for i+1 < len(body) {
				next := body[i+1]
				if next != "" && !strings.HasPrefix(next, recipeIndent) {
					if strings.TrimSpace(next) == "" {
						next = ""
					} else {
						break
					}
				}
				recipe = append(recipe, strings.TrimPrefix(next, recipeIndent))
				i++
			}
			e.Recipe = strings.Join(recipe, "\n")
		}
	}
	return NormalizeEntry(e), nil
}

// codeSpan renders s as a Markdown code span whose fence is longer than any backtick run in s.
func codeSpan(s string) string {
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		return fence + " " + s + " " + fence
	}
	return fence + s + fence
}

func joinSpans(items []string) string {
	spans := make([]string, len(items))
	for i, s := range items {
		spans[i] = codeSpan(s)
	}
	return strings.Join(spans, ", ")
}

// parseSpans reads a comma-separated list of code spans, the inverse of joinSpans.
func parseSpans(s string) ([]string, error) {
	var out []string
	rest := strings.TrimSpace(s)
	for rest != "" {
		n := 0
		for n < len(rest) && rest[n] == '`' {
			n++
		}
		if n == 0 {
			return nil, fmt.Errorf("expected a code span at %q", rest)
		}
		fence := rest[:n]
		body := rest[n:]
		closeAt := -1
		for i := 0; i < len(body); {
			if body[i] != '`' {
				i++
				continue
			}
			j := i
			for j < len(body) && body[j] == '`' {
				j++
			}
			if j-i == n {
				closeAt = i
				break
			}
			i = j
		}
		if closeAt < 0 {
			return nil, fmt.Errorf("unclosed code span %s", fence)
		}
		content := body[:closeAt]
		if len(content) >= 2 && strings.HasPrefix(content, " ") && strings.HasSuffix(content, " ") && strings.TrimSpace(content) != "" {
			content = content[1 : len(content)-1]
		}
		out = append(out, content)
		rest = strings.TrimSpace(body[closeAt+n:])
		if rest == "" {
			break
		}
		if !strings.HasPrefix(rest, ",") {
			return nil, fmt.Errorf("expected a comma between code spans at %q", rest)
		}
		rest = strings.TrimSpace(rest[1:])
		if rest == "" {
			return nil, fmt.Errorf("trailing comma")
		}
	}
	return out, nil
}
