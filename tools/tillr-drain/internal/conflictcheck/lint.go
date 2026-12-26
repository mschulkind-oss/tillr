package conflictcheck

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// LintInputs carries the head_sha facts the deterministic path and symbol pre-check
// reads. It is pure data plus lookups, so the linter needs no git or Go parser.
type LintInputs struct {
	// Exists reports whether a normalized repo-relative path exists at head_sha.
	Exists func(string) bool
	// ReadFile reads a normalized repo-relative file at head_sha.
	ReadFile func(string) ([]byte, error)
	// SymbolExists reports whether a qualified symbol (pkg.Symbol) is live in
	// non-docs/ repository files at head_sha.
	SymbolExists func(string) bool
	// RootDirs holds the top-level directory names at head_sha.
	RootDirs map[string]bool
	// PackageDirs maps a non-docs/ directory basename to its repo-relative directories.
	PackageDirs map[string][]string
}

// lintSkipDirs are directories the pre-check never walks.
var lintSkipDirs = map[string]bool{".git": true, ".tillr": true, ".forks": true, "node_modules": true, "vendor": true}

// lintMaxFileBytes bounds the size of a file whose text is searched for symbols.
const lintMaxFileBytes = 2 << 20

// RootLintInputs walks root once and returns LintInputs over that checkout. Symbol
// lookups search the text captured during that single walk, never the tree again.
func RootLintInputs(root string) LintInputs {
	dirs := map[string]bool{}
	pkgDirs := map[string][]string{}
	texts := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if lintSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			if !strings.Contains(rel, "/") {
				dirs[rel] = true
			}
			if rel == "docs" || strings.HasPrefix(rel, "docs/") {
				return nil
			}
			pkgDirs[d.Name()] = append(pkgDirs[d.Name()], rel)
			return nil
		}
		if rel == "docs" || strings.HasPrefix(rel, "docs/") {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > lintMaxFileBytes {
			return nil
		}
		raw, readErr := os.ReadFile(p)
		if readErr != nil || bytes.IndexByte(raw, 0) >= 0 {
			return nil
		}
		texts[rel] = string(raw)
		return nil
	})
	symCache := map[string]bool{}
	return LintInputs{
		Exists:      RootExists(root),
		ReadFile:    RootReadFile(root),
		RootDirs:    dirs,
		PackageDirs: pkgDirs,
		SymbolExists: func(sym string) bool {
			if v, ok := symCache[sym]; ok {
				return v
			}
			found := symbolInTexts(texts, sym)
			symCache[sym] = found
			return found
		},
	}
}

// symbolInTexts applies RootSymbolExists's matching rule to already-loaded file texts.
func symbolInTexts(texts map[string]string, sym string) bool {
	sym = strings.TrimSpace(sym)
	if sym == "" {
		return false
	}
	var prefix, member string
	if dot := strings.LastIndex(sym, "."); dot > 0 && dot < len(sym)-1 {
		prefix, member = sym[:dot], sym[dot+1:]
	}
	for rel, text := range texts {
		if containsSymbol(text, sym) {
			return true
		}
		if member != "" && containsSymbol(text, member) {
			if containsSymbol(text, prefix) || strings.Contains(rel, prefix) {
				return true
			}
		}
	}
	return false
}

// Lint finding messages. Each tells answer, in its warm session, how to state intent.
const (
	lintPathActual = "path %s does not exist at head_sha (if this is a new file to create, state explicitly on the line that it is new or to be created)"
	lintSymActual  = "symbol %s was not found in %s at head_sha (if this is a new symbol to add, state explicitly on the line that it is new or to be added)"
	lintPkgActual  = "symbol %s was not found in repository code at head_sha (if this is a new symbol to add, state explicitly on the line that it is new or to be added)"
)

// LintAnswerDiff runs the deterministic path and symbol pre-check over the added lines
// of the docs/ files in a unified diff (candBase..head). It returns the contradictions
// it finds, deduplicated and sorted; no findings means the diff passes to `check`.
func LintAnswerDiff(diff string, in LintInputs) []Contradiction {
	var out []Contradiction
	for _, a := range addedDocLines(diff, in) {
		out = append(out, lintLine(a.doc, a.text, in)...)
	}
	return dedupeContradictions(out)
}

type addedLine struct {
	doc  string
	text string
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// addedDocLines returns the added, non-fenced lines of changed docs/ files in diff.
func addedDocLines(diff string, in LintInputs) []addedLine {
	var out []addedLine
	var doc string
	var newLine int
	var fenced map[int]bool
	fileFenced := map[string]map[int]bool{}
	var fenceMarker string
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			doc = ""
		case strings.HasPrefix(line, "+++ "):
			p := strings.TrimPrefix(strings.TrimPrefix(line, "+++ "), "b/")
			doc = ""
			if norm, err := NormalizePath(p); err == nil && strings.HasPrefix(norm, "docs/") {
				doc = norm
				if _, ok := fileFenced[doc]; !ok && in.ReadFile != nil {
					fileFenced[doc] = fenceLines(in.ReadFile, doc)
				}
			}
		case hunkHeader.MatchString(line):
			m := hunkHeader.FindStringSubmatch(line)
			fmt.Sscanf(m[1], "%d", &newLine)
			fenced = fileFenced[doc]
			fenceMarker = ""
		case doc == "":
			continue
		case strings.HasPrefix(line, "+"):
			text := line[1:]
			skip := fenceLine(text, &fenceMarker)
			if fenced != nil {
				skip = fenced[newLine]
			}
			if !skip {
				out = append(out, addedLine{doc: doc, text: text})
			}
			newLine++
		case strings.HasPrefix(line, " "):
			if fenced == nil {
				fenceLine(line[1:], &fenceMarker)
			}
			newLine++
		}
	}
	return out
}

// fenceLine reports whether line is a Markdown code-fence delimiter and updates the
// open-fence marker. A fenced line is skipped by the linter.
func fenceLine(line string, marker *string) bool {
	t := strings.TrimSpace(line)
	if *marker != "" {
		if strings.HasPrefix(t, *marker) {
			*marker = ""
		}
		return true
	}
	for _, m := range []string{"```", "~~~"} {
		if strings.HasPrefix(t, m) {
			*marker = m
			return true
		}
	}
	return false
}

// fenceLines marks, per 1-based line of doc at head, the lines inside or on a fence.
func fenceLines(read func(string) ([]byte, error), doc string) map[int]bool {
	raw, err := read(doc)
	if err != nil {
		return nil
	}
	out := map[int]bool{}
	marker := ""
	for i, line := range strings.Split(string(raw), "\n") {
		if fenceLine(line, &marker) {
			out[i+1] = true
		}
	}
	return out
}

var (
	inlineCode   = regexp.MustCompile("`([^`\\s]+)`")
	linkTarget   = regexp.MustCompile(`\]\(([^()\s]+)\)`)
	identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)
	pkgSymbol    = regexp.MustCompile(`^([a-z][a-z0-9_]*)\.([A-Z][A-Za-z0-9_]*)$`)
	// versionSpan is a trailing line suffix: `:N`, `:N-M`, `:N,M` or `:N:M`.
	versionSpan = regexp.MustCompile(`(?::\d+(?:[-,]\d+)*)+$`)
	// lineAnchor is a `#L12` fragment, which names a line and not a symbol.
	lineAnchor = regexp.MustCompile(`^L\d+(?:-L?\d+)?$`)
	// literalCode is a multi-backtick span. Backticks inside it are literal text.
	literalCode = regexp.MustCompile("``+[^`].*?``+")
	// wordBefore captures the word that ends a line prefix, up to an opening backtick.
	wordBefore = regexp.MustCompile(`([A-Za-z]+)\s+$`)
	// listGap is the text allowed between symbols listed in `file` (`Sym`, `Sym2`).
	listGap = regexp.MustCompile(`^[\s,;/&+]*(?:(?:and|or|the|func|type|struct|interface|const|var|method|function|class)\s+)*$`)
)

// stdlibNames are common package names that collide with ordinary words; a
// `name.Symbol` token with one of these names is never checked against the tree.
var stdlibNames = map[string]bool{}

func init() {
	for _, n := range strings.Fields(`os io fmt fs sql http json path filepath strings bytes errors context time sort slices regexp testing sync exec syscall unix net url bufio crypto math reflect runtime strconv flag log ast parser token types html text image archive compress debug encoding hash index mime plugin unicode unsafe`) {
		stdlibNames[n] = true
	}
}

// carveWords mark a line as new, future, absent, or illustrative prose (D-CAPSL3).
var carveWords = []string{
	"new", "create", "creates", "creating", "created", "add", "adds", "adding", "added",
	"introduce", "introduces", "introducing", "introduced", "propose", "proposed", "proposing",
	"author", "authoring", "define", "defines", "defining", "implement", "implements", "implementing",
	"to be created", "to be added", "will live", "not yet", "planned",
	"does not exist", "do not exist", "doesn't exist", "missing", "absent", "no such", "not found",
	"removed", "deleted", "renamed", "replaced", "replaces", "instead of", "rather than", "no longer", "formerly", "retired", "graduated",
	"never", "forbid", "forbids", "forbidden", "e.g.", "example", "for example", "hypothetical", "illustrative",
}

// declWords let a single-word symbol with no capital letter count as a checked symbol.
// The word must come directly before the symbol, not merely appear on its line.
var declWords = map[string]bool{
	"func": true, "type": true, "struct": true, "interface": true, "const": true,
	"var": true, "method": true, "function": true, "class": true,
}

// denial matches prose that ends by saying the next name is absent, with at most one
// word between: "no", "no default", "without", "lacks the".
var denial = regexp.MustCompile(`(?i)(?:^|[^A-Za-z])(?:no|not|without|lacks)\s+(?:[A-Za-z-]+\s+)?$`)

// deniedBefore reports whether the prose directly before byte offset at says the name
// that starts there is absent.
func deniedBefore(line string, at int) bool {
	return denial.MatchString(line[:at])
}

var carveRes = func() []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, w := range carveWords {
		out = append(out, regexp.MustCompile(`(^|[^a-z0-9])`+regexp.QuoteMeta(w)+`($|[^a-z0-9])`))
	}
	return out
}()

// carvedOut reports whether the line's prose, outside backticked spans, marks a new,
// future, absent, or illustrative name.
func carvedOut(line string) bool {
	prose := strings.ToLower(inlineCode.ReplaceAllString(line, " "))
	for _, re := range carveRes {
		if re.MatchString(prose) {
			return true
		}
	}
	return false
}

// precedingWord returns the lowercase word directly before byte offset at, or "".
func precedingWord(line string, at int) string {
	m := wordBefore.FindStringSubmatch(line[:at])
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1])
}

// lintLine returns the findings for one added docs/ line.
func lintLine(doc, line string, in LintInputs) []Contradiction {
	if carvedOut(line) {
		return nil
	}
	var out []Contradiction
	claim := strings.TrimSpace(line)
	line = literalCode.ReplaceAllString(line, " ")
	add := func(cat, checked, sym, actual string) {
		out = append(out, Contradiction{Category: cat, Path: doc, Claim: claim, Checked: checked, SymbolOrKey: sym, Actual: actual})
	}
	// Rule A and Rule B.1 over backticked tokens.
	for _, m := range inlineCode.FindAllStringSubmatchIndex(line, -1) {
		if deniedBefore(line, m[0]) {
			continue
		}
		tok := strings.ReplaceAll(line[m[2]:m[3]], "(*", "(")
		if strings.ContainsAny(tok, "<>*?{}[]~") || strings.Contains(tok, "...") ||
			strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "$") || strings.Contains(tok, "://") || strings.HasPrefix(tok, "mailto:") {
			continue
		}
		if i := strings.Index(tok, "#"); i > 0 {
			checkFileSymbol(tok[:i], tok[i+1:], in, add)
			continue
		}
		clean := versionSpan.ReplaceAllString(tok, "")
		if !strings.Contains(clean, "/") || strings.Contains(clean, ":") || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "./") ||
			strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "~") {
			continue
		}
		checkPath(clean, in, add)
	}
	// Rule B.2 co-citation of a file and backticked symbols.
	coCited, checkedInFile := lintCoCitations(doc, claim, line, in)
	out = append(out, coCited...)
	// Rule B.3 repo-package-qualified symbols not already checked against a cited file.
	for _, m := range inlineCode.FindAllStringSubmatchIndex(line, -1) {
		tok := line[m[2]:m[3]]
		if checkedInFile[tok] || deniedBefore(line, m[0]) {
			continue
		}
		pm := pkgSymbol.FindStringSubmatch(tok)
		if pm == nil || stdlibNames[pm[1]] || in.PackageDirs == nil || len(in.PackageDirs[pm[1]]) == 0 || in.SymbolExists == nil {
			continue
		}
		if in.SymbolExists(tok) {
			continue
		}
		checked := pm[1]
		if dirs := in.PackageDirs[pm[1]]; len(dirs) == 1 {
			checked = dirs[0]
		}
		add(CategoryWrongSymbolOrType, checked, tok, fmt.Sprintf(lintPkgActual, tok))
	}
	return out
}

// checkPath applies Rule A to one cleaned backticked path.
func checkPath(clean string, in LintInputs, add func(cat, checked, sym, actual string)) {
	if strings.Contains(clean, "example") || strings.Contains(clean, "foo") || strings.Contains(clean, "bar") ||
		strings.Contains(clean, "baz") || strings.Contains(clean, "path/to") || strings.Contains(clean, "your-") {
		return
	}
	norm, err := NormalizePath(clean)
	if err != nil || in.Exists == nil {
		return
	}
	// A path that does not start at a top-level directory may be shortened, machine-local
	// or from another repository, so its absence here proves nothing.
	if !in.RootDirs[strings.SplitN(norm, "/", 2)[0]] {
		return
	}
	if in.Exists(norm) {
		return
	}
	add(CategoryMissingPath, norm, norm, fmt.Sprintf(lintPathActual, norm))
}

var sourceExts = []string{".go", ".md", ".json", ".toml", ".yaml", ".yml", ".sh", ".py", ".ts", ".tsx", ".js", ".jsx", ".rs", ".sql", ".txt", ".cfg", ".ini"}

func hasSourceExt(base string) bool {
	for _, e := range sourceExts {
		if strings.HasSuffix(base, e) {
			return true
		}
	}
	return false
}

// dataExts are prose and data files. They hold keys and text, not symbol declarations,
// and an unset key is often exactly what a line about one says.
var dataExts = map[string]bool{".md": true, ".json": true, ".toml": true, ".yaml": true, ".yml": true, ".txt": true, ".cfg": true, ".ini": true}

// holdsSymbols reports whether a cited path is one whose symbols the linter checks.
func holdsSymbols(norm string) bool {
	return !strings.HasPrefix(norm, "docs/") && !dataExts[path.Ext(norm)]
}

// checkFileSymbol applies Rule B.1 to a `file#Symbol` token.
func checkFileSymbol(file, sym string, in LintInputs, add func(cat, checked, sym, actual string)) {
	clean := versionSpan.ReplaceAllString(file, "")
	norm, err := NormalizePath(clean)
	if err != nil || in.Exists == nil {
		return
	}
	if !in.Exists(norm) {
		checkPath(clean, in, add)
		return
	}
	if in.ReadFile == nil || !holdsSymbols(norm) {
		return
	}
	s := normalizeSymbol(sym)
	if !identPattern.MatchString(s) || len(s) < 3 || lineAnchor.MatchString(s) || hasSourceExt(s) {
		return
	}
	if text, ok := citedText(in, norm); ok && !textHasSymbol(text, s) {
		add(CategoryWrongSymbolOrType, norm, s, fmt.Sprintf(lintSymActual, s, norm))
	}
}

// receiverPrefix is the parenthesized receiver that opens (*Loop).run or (Loop).run.
var receiverPrefix = regexp.MustCompile(`^\(\*?([A-Za-z_][A-Za-z0-9_]*)\)\.`)

// normalizeSymbol turns pointer-receiver prose like (*Loop).settleNode into Loop.settleNode,
// and a call like settleNode(ctx) into the called name, settleNode.
func normalizeSymbol(s string) string {
	s = receiverPrefix.ReplaceAllString(strings.TrimSpace(s), "$1.")
	if i := strings.Index(s, "("); i > 0 && strings.HasSuffix(s, ")") {
		s = s[:i]
	}
	return s
}

// citedText reads a cited path. It reports false for a directory or any other path it
// cannot read: that says nothing about whether a symbol exists.
func citedText(in LintInputs, file string) (string, bool) {
	raw, err := in.ReadFile(file)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func textHasSymbol(text, sym string) bool {
	if containsSymbol(text, sym) {
		return true
	}
	if dot := strings.LastIndex(sym, "."); dot > 0 {
		prefix, member := sym[:dot], sym[dot+1:]
		return containsSymbol(text, prefix) && containsSymbol(text, member)
	}
	return false
}

// lintCoCitations applies Rule B.2: a cited existing file bound to backticked symbols
// by `Sym` in `file`, `Sym` (`file`), `Sym` (in `file`), or `file` (`Sym`, ...), or a
// Markdown link to the file in place of the backticked file. It also returns every
// symbol it could check against a file, found or not.
func lintCoCitations(doc, claim, line string, in LintInputs) ([]Contradiction, map[string]bool) {
	checked := map[string]bool{}
	if in.ReadFile == nil || in.Exists == nil {
		return nil, checked
	}
	var out []Contradiction
	candidates := map[string]string{} // raw citation text -> resolved repo-relative path
	for _, m := range inlineCode.FindAllStringSubmatch(line, -1) {
		raw := versionSpan.ReplaceAllString(strings.SplitN(m[1], "#", 2)[0], "")
		if strings.Contains(raw, "/") || hasSourceExt(raw) {
			candidates[raw] = raw
		}
	}
	for _, m := range linkTarget.FindAllStringSubmatch(line, -1) {
		raw := versionSpan.ReplaceAllString(strings.SplitN(m[1], "#", 2)[0], "")
		if raw == "" || strings.Contains(raw, "://") || strings.HasPrefix(raw, "mailto:") {
			continue
		}
		resolved := raw
		if !in.Exists(raw) {
			resolved = path.Clean(path.Join(path.Dir(doc), raw))
		}
		candidates[raw] = resolved
	}
	for raw, resolved := range candidates {
		norm, err := NormalizePath(resolved)
		if err != nil || !in.Exists(norm) || !holdsSymbols(norm) {
			continue
		}
		bound := boundSymbols(line, raw, norm)
		if len(bound) == 0 {
			continue
		}
		text, ok := citedText(in, norm)
		if !ok {
			continue
		}
		for _, b := range bound {
			s := normalizeSymbol(b.name)
			if !identPattern.MatchString(s) || len(s) < 3 || hasSourceExt(s) || b.denied {
				continue
			}
			if !strings.ContainsAny(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_.") && !declWords[b.before] {
				continue
			}
			checked[s] = true
			if textHasSymbol(text, s) {
				continue
			}
			out = append(out, Contradiction{
				Category: CategoryWrongSymbolOrType, Path: doc, Claim: claim,
				Checked: norm, SymbolOrKey: s, Actual: fmt.Sprintf(lintSymActual, s, norm),
			})
		}
	}
	return out, checked
}

// boundSymbol is a backticked token bound to a cited file, with the word directly
// before its opening backtick and whether the prose there says the name is absent.
type boundSymbol struct {
	name   string
	before string
	denied bool
}

func newBoundSymbol(line string, m []int) boundSymbol {
	return boundSymbol{name: line[m[2]:m[3]], before: precedingWord(line, m[0]), denied: deniedBefore(line, m[0])}
}

// labelNamesOther reports whether a link label at line[from:to] is itself a path other
// than norm, as in [`some/dir`](some/dir/file.go). The prose then cites the label's
// path, so the link target does not bind symbols.
func labelNamesOther(line string, from, to int, norm string) bool {
	if from < 0 {
		return false
	}
	label := versionSpan.ReplaceAllString(strings.Trim(line[from:to], "`"), "")
	return strings.Contains(label, "/") && path.Clean(label) != norm
}

// nextCitation matches a list separator and the backticked span or link that follows it.
var nextCitation = regexp.MustCompile("^(?:\\s*[,/&+]\\s*(?:(?:and|or)\\s+)?|\\s+(?:and|or)\\s+)(?:`([^`\\s]+)`|\\[[^\\]]*\\]\\(([^()\\s]+)\\))")

// fileListContinues reports whether the text after a cited file goes on to another code
// file, as in `Sym` in `a.go`, `b.go`. Either file may hold the symbol, so the line does
// not bind it to the first one.
func fileListContinues(rest string) bool {
	m := nextCitation.FindStringSubmatch(rest)
	if m == nil {
		return false
	}
	next := versionSpan.ReplaceAllString(strings.SplitN(m[1]+m[2], "#", 2)[0], "")
	if strings.Contains(next, "://") || path.Ext(next) == ".md" {
		return false
	}
	return strings.Contains(next, "/") || hasSourceExt(next)
}

// boundSymbols returns the backticked symbols the line binds to the file norm, which
// the line cites as raw.
func boundSymbols(line, raw, norm string) []boundSymbol {
	q := regexp.QuoteMeta(raw) + `(?::\d+(?:[-,]\d+)*)*`
	ref := "(?:`" + q + "`|\\[([^\\]]*)\\]\\(" + q + "(?:#[^)]*)?\\))"
	var syms []boundSymbol
	// `Sym` in `file`, `Sym` (`file`), `Sym` (in `file`), `Sym` ([x](file))
	for i, p := range []*regexp.Regexp{
		regexp.MustCompile("`([^`\\s]+)` in " + ref),
		regexp.MustCompile("`([^`\\s]+)` \\(" + ref + "\\)"),
		regexp.MustCompile("`([^`\\s]+)` \\(in " + ref + "\\)"),
	} {
		for _, m := range p.FindAllStringSubmatchIndex(line, -1) {
			// Only the form without parentheses can run on into a list of files.
			if i == 0 && fileListContinues(line[m[1]:]) {
				continue
			}
			if !labelNamesOther(line, m[4], m[5], norm) {
				syms = append(syms, newBoundSymbol(line, m))
			}
		}
	}
	// `file` (`Sym`, `Sym2`) and [x](file) (`Sym`)
	for _, m := range regexp.MustCompile(ref+" \\(").FindAllStringSubmatchIndex(line, -1) {
		if !labelNamesOther(line, m[2], m[3], norm) {
			syms = append(syms, listedSymbols(line[m[1]:])...)
		}
	}
	return syms
}

// listedSymbols reads the symbol list that opens a parenthetical, given the text after
// its opening parenthesis. Parentheses inside backticks, as in `(*Loop).run`, do not
// close it. The list ends at the first prose; a parenthetical that also names another
// file, or never closes, binds nothing.
func listedSymbols(rest string) []boundSymbol {
	depth, end := 1, -1
	inCode := false
	for i := 0; i < len(rest) && end < 0; i++ {
		switch {
		case rest[i] == '`':
			inCode = !inCode
		case inCode:
		case rest[i] == '(':
			depth++
		case rest[i] == ')':
			if depth--; depth == 0 {
				end = i
			}
		}
	}
	if end < 0 {
		return nil
	}
	body := rest[:end]
	if linkTarget.MatchString(body) {
		return nil
	}
	var syms []boundSymbol
	prev, listing := 0, true
	for _, m := range inlineCode.FindAllStringSubmatchIndex(body, -1) {
		name := body[m[2]:m[3]]
		if strings.Contains(name, "/") || hasSourceExt(name) {
			return nil
		}
		listing = listing && listGap.MatchString(body[prev:m[0]])
		if listing {
			syms = append(syms, newBoundSymbol(body, m))
		}
		prev = m[1]
	}
	return syms
}

// dedupeContradictions keeps the first finding per (category, checked, symbol) and
// sorts the rest deterministically.
func dedupeContradictions(cs []Contradiction) []Contradiction {
	seen := map[keyTuple]bool{}
	var out []Contradiction
	for _, c := range cs {
		k := keyTuple{c.Category, c.Checked, c.SymbolOrKey}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		for _, pair := range [][2]string{
			{a.Category, b.Category}, {a.Checked, b.Checked}, {a.SymbolOrKey, b.SymbolOrKey},
			{a.Path, b.Path}, {a.Claim, b.Claim},
		} {
			if pair[0] != pair[1] {
				return pair[0] < pair[1]
			}
		}
		return false
	})
	return out
}
