package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/testbudgets"
)

const timingDeclarationsPath = "tools/gate-timing-declarations.json"

var (
	deliveredPackTreesRe = regexp.MustCompile(`^yolo-packs/[^/]+/files/`)
	goDeltaDirectRe      = regexp.MustCompile(`time\.Since\([^)]*\)\s*(?:[<>]=?)`)
	goDeltaInlineRe      = regexp.MustCompile(`(\w+)\s*:=\s*time\.Since\([^)]*\)\s*;\s*\w+\s*(?:[<>]=?)`)
	goDeltaAssignRe      = regexp.MustCompile(`(\w+)\s*:?=\s*time\.Since\(`)
	jsDeltaDirectRe      = regexp.MustCompile(`(?:performance\.now\(\)|Date\.now\(\))\s*-\s*[\w.$]+\s*(?:[<>]=?)`)
	jsDeltaAssignRe      = regexp.MustCompile(`(?:const|let|var)\s+(\w+)\s*=\s*(?:performance\.now\(\)|Date\.now\(\))\s*-\s*[\w.$]+`)
	pyDeltaDirectRe      = regexp.MustCompile(`time\.(?:monotonic|time|perf_counter)\(\)\s*-\s*[\w.]+\s*(?:[<>]=?)`)
	pyDeltaAssignRe      = regexp.MustCompile(`(\w+)\s*=\s*time\.(?:monotonic|time|perf_counter)\(\)\s*-\s*[\w.]+`)
)

const (
	undeclaredTimingPrefix = "a check asserts elapsed time, which the gate's timing rule forbids; assert a count, an order or an equality over what the product recorded, or declare it in tools/gate-timing-declarations.json with its reason and its repair: "
	shortDeadlinePrefix    = "a Go test waits with a short positive deadline (< 5m), which a loaded machine can miss; wait with hangGuard (5 minutes) instead of a short positive deadline, or declare it in tools/gate-timing-declarations.json with its reason and its repair: "
	staleTimingPrefix      = "a timing declaration no longer matches a hit, so it is a silencer rather than a record; remove it or fix the snippet: "
	hangGuardSeconds       = 5 * 60.0
)

var (
	allowedDurationNames = map[string]bool{
		"hangGuard":           true,
		"heartbeatStallBound": true,
	}
	goTimeUnits = map[string]float64{
		"Nanosecond":  1e-9,
		"Microsecond": 1e-6,
		"Millisecond": 1e-3,
		"Second":      1.0,
		"Minute":      60.0,
		"Hour":        3600.0,
	}
	goConstLineRe       = regexp.MustCompile(`^\s*const\s+(\w+)(?:\s+[\w.*\[\]]+)?\s*=\s*(.+)$`)
	goConstBlockStartRe = regexp.MustCompile(`^\s*const\s*\(\s*$`)
	goConstBlockEndRe   = regexp.MustCompile(`^\s*\)\s*$`)
	goConstBlockEntryRe = regexp.MustCompile(`^\s*(\w+)(?:\s+[\w.*\[\]]+)?\s*=\s*(.+)$`)
	goDirectAfterCaseRe = regexp.MustCompile(`^\s*case\s*<-\s*time\.After\(`)
	goAssignAfterRe     = regexp.MustCompile(`^\s*(\w+)\s*:?=\s*time\.After\(`)
	goAssignNowAddRe    = regexp.MustCompile(`^\s*(?:for\s+)?(\w+)\s*:?=\s*time\.Now\(\)\.Add\(`)
	goAssignTimerRe     = regexp.MustCompile(`^\s*(\w+)\s*:?=\s*time\.NewTimer\(`)
	goFailOrKillRe      = regexp.MustCompile(`\b(?:t\.(?:Fatal|Fatalf|Error|Errorf|Fail|FailNow)|panic|Process\.Kill)\s*\(`)
	goFuncDeclRe        = regexp.MustCompile(`^\s*func\b`)
)

type timingDeclaration struct {
	File    string `json:"file"`
	Snippet string `json:"snippet"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Repair  string `json:"repair"`
}

type timingHit struct {
	name    string
	number  int
	snippet string
}

func isTimingTestPath(name string) bool {
	if deliveredPackTreesRe.MatchString(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".forks" || part == "node_modules" || part == ".yolo" {
			return false
		}
	}
	base := path.Base(name)
	return strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(base, "_test.py")
}

func matchGoInline(line string) bool {
	m := goDeltaInlineRe.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	// Verify the same variable is compared after ';'
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(m[1]) + `\s*:=\s*time\.Since\([^)]*\)\s*;\s*` + regexp.QuoteMeta(m[1]) + `\s*(?:[<>]=?)`)
	return re.MatchString(line)
}

func elapsedTimeHitsInText(name, text string) []timingHit {
	var directRe, assignRe *regexp.Regexp
	checkInline := false
	switch {
	case strings.HasSuffix(name, ".go"):
		directRe = goDeltaDirectRe
		assignRe = goDeltaAssignRe
		checkInline = true
	case strings.HasSuffix(name, ".mjs") || strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".js"):
		directRe = jsDeltaDirectRe
		assignRe = jsDeltaAssignRe
	case strings.HasSuffix(name, ".py"):
		directRe = pyDeltaDirectRe
		assignRe = pyDeltaAssignRe
	default:
		return nil
	}

	var hits []timingHit
	deltas := make(map[string]*regexp.Regexp)
	for i, line := range splitLines(text) {
		number := i + 1
		if directRe.MatchString(line) || (checkInline && matchGoInline(line)) {
			hits = append(hits, timingHit{name: name, number: number, snippet: strings.Join(strings.Fields(line), " ")})
			continue
		}
		if m := assignRe.FindStringSubmatch(line); m != nil {
			if _, exists := deltas[m[1]]; !exists {
				deltas[m[1]] = regexp.MustCompile(`\b` + regexp.QuoteMeta(m[1]) + `\b\s*(?:[<>]=?)`)
			}
			continue
		}
		for _, re := range deltas {
			if re.MatchString(line) {
				hits = append(hits, timingHit{name: name, number: number, snippet: strings.Join(strings.Fields(line), " ")})
				break
			}
		}
	}
	return hits
}

func stripGoLineComment(line string) string {
	inDouble := false
	inRaw := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inRaw {
			if ch == '`' {
				inRaw = false
			}
		} else if inDouble {
			if ch == '\\' {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
		} else {
			if ch == '`' {
				inRaw = true
			} else if ch == '"' {
				inDouble = true
			} else if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
				return line[:i]
			}
		}
	}
	return line
}

func extractBalancedParens(text string, openParenIdx int) (string, int, bool) {
	if openParenIdx < 0 || openParenIdx >= len(text) || text[openParenIdx] != '(' {
		return "", 0, false
	}
	depth := 0
	for idx := openParenIdx; idx < len(text); idx++ {
		switch text[idx] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return text[openParenIdx+1 : idx], idx + 1, true
			}
		}
	}
	return "", 0, false
}

func extractGoConsts(lines []string) map[string]string {
	consts := make(map[string]string)
	inBlock := false
	for _, raw := range lines {
		code := strings.TrimRight(stripGoLineComment(raw), " \t\r\n")
		if inBlock {
			if goConstBlockEndRe.MatchString(code) {
				inBlock = false
				continue
			}
			if m := goConstBlockEntryRe.FindStringSubmatch(code); m != nil {
				consts[m[1]] = strings.TrimSpace(m[2])
			}
		} else {
			if goConstBlockStartRe.MatchString(code) {
				inBlock = true
				continue
			}
			if m := goConstLineRe.FindStringSubmatch(code); m != nil {
				consts[m[1]] = strings.TrimSpace(m[2])
			}
		}
	}
	return consts
}

func resolveGoDurationSeconds(expr string, consts map[string]string, visiting map[string]bool) (float64, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" || allowedDurationNames[expr] {
		return 0, false
	}
	node, err := parser.ParseExpr(expr)
	if err != nil {
		return 0, false
	}
	var eval func(ast.Expr) (float64, bool)
	eval = func(e ast.Expr) (float64, bool) {
		switch n := e.(type) {
		case *ast.ParenExpr:
			return eval(n.X)
		case *ast.BasicLit:
			if n.Kind == token.INT || n.Kind == token.FLOAT {
				v, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
				if err == nil {
					return v, true
				}
			}
			return 0, false
		case *ast.Ident:
			if allowedDurationNames[n.Name] || visiting[n.Name] {
				return 0, false
			}
			if cExpr, ok := consts[n.Name]; ok {
				next := make(map[string]bool, len(visiting)+1)
				for k, v := range visiting {
					next[k] = v
				}
				next[n.Name] = true
				return resolveGoDurationSeconds(cExpr, consts, next)
			}
			return 0, false
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && x.Name == "time" {
				if unit, ok := goTimeUnits[n.Sel.Name]; ok {
					return unit, true
				}
			}
			return 0, false
		case *ast.UnaryExpr:
			v, ok := eval(n.X)
			if !ok {
				return 0, false
			}
			switch n.Op {
			case token.ADD:
				return v, true
			case token.SUB:
				return -v, true
			}
			return 0, false
		case *ast.BinaryExpr:
			left, okL := eval(n.X)
			right, okR := eval(n.Y)
			if !okL || !okR {
				return 0, false
			}
			switch n.Op {
			case token.ADD:
				return left + right, true
			case token.SUB:
				return left - right, true
			case token.MUL:
				return left * right, true
			case token.QUO:
				if right != 0 {
					return left / right, true
				}
			}
			return 0, false
		}
		return 0, false
	}
	return eval(node)
}

func expandTabs4(s string) string {
	var b strings.Builder
	col := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\t' {
			spaces := 4 - (col % 4)
			for k := 0; k < spaces; k++ {
				b.WriteByte(' ')
			}
			col += spaces
		} else {
			b.WriteByte(s[i])
			col++
		}
	}
	return b.String()
}

func indentWidth4(s string) int {
	trimmed := strings.TrimLeft(s, " \t")
	return len(expandTabs4(s)) - len(expandTabs4(trimmed))
}

func caseBodyFails(lines []string, caseIdx int, colonPos int) bool {
	caseLine := lines[caseIdx]
	caseIndent := indentWidth4(caseLine)
	inlineRest := strings.TrimSpace(stripGoLineComment(caseLine[colonPos+1:]))
	var bodyParts []string
	if inlineRest != "" {
		bodyParts = append(bodyParts, inlineRest)
	}
	for j := caseIdx + 1; j < len(lines); j++ {
		code := stripGoLineComment(lines[j])
		stripped := strings.TrimLeft(code, " \t")
		if strings.TrimSpace(stripped) == "" {
			continue
		}
		lineIndent := indentWidth4(code)
		if lineIndent <= caseIndent && (strings.HasPrefix(stripped, "case ") ||
			strings.HasPrefix(stripped, "case\t") ||
			strings.HasPrefix(stripped, "default:") ||
			strings.HasPrefix(stripped, "}")) {
			break
		}
		bodyParts = append(bodyParts, stripped)
	}
	if len(bodyParts) == 0 {
		return false
	}
	return goFailOrKillRe.MatchString(strings.Join(bodyParts, "\n"))
}

func varPassedToCall(code, v string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(v) + `\b`)
	for _, loc := range re.FindAllStringIndex(code, -1) {
		start := loc[0]
		if start >= 2 && code[start-2:start] == "<-" {
			continue
		}
		prefix := code[:start]
		if strings.Count(prefix, "(") > strings.Count(prefix, ")") {
			return true
		}
	}
	return false
}

func shortDeadlineHitsInText(name, text string) []timingHit {
	if !strings.HasSuffix(name, "_test.go") {
		return nil
	}
	lines := splitLines(text)
	consts := extractGoConsts(lines)
	var hits []timingHit

	for idx, rawLine := range lines {
		code := stripGoLineComment(rawLine)
		snippet := strings.Join(strings.Fields(rawLine), " ")

		if loc := goDirectAfterCaseRe.FindStringIndex(code); loc != nil {
			if expr, afterIdx, ok := extractBalancedParens(code, loc[1]-1); ok {
				rest := strings.TrimLeft(code[afterIdx:], " \t")
				if strings.HasPrefix(rest, ":") {
					colonPos := afterIdx + strings.IndexByte(code[afterIdx:], ':')
					if dur, ok := resolveGoDurationSeconds(expr, consts, nil); ok && dur > 0 && dur < hangGuardSeconds {
						if caseBodyFails(lines, idx, colonPos) {
							hits = append(hits, timingHit{name: name, number: idx + 1, snippet: snippet})
						}
					}
				}
			}
			continue
		}

		if loc := goAssignAfterRe.FindStringSubmatchIndex(code); loc != nil {
			v := code[loc[2]:loc[3]]
			expr, _, ok := extractBalancedParens(code, loc[1]-1)
			if !ok {
				continue
			}
			dur, ok := resolveGoDurationSeconds(expr, consts, nil)
			if !ok || dur <= 0 || dur >= hangGuardSeconds {
				continue
			}
			caseRe := regexp.MustCompile(`^\s*case\s*<-\s*` + regexp.QuoteMeta(v) + `\s*:`)
			reassignRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(v) + `\s*:?=`)
			for k := idx + 1; k < len(lines); k++ {
				codeK := stripGoLineComment(lines[k])
				if goFuncDeclRe.MatchString(codeK) || reassignRe.MatchString(codeK) {
					break
				}
				if caseRe.MatchString(codeK) {
					colonPos := strings.IndexByte(codeK, ':')
					if caseBodyFails(lines, k, colonPos) {
						hits = append(hits, timingHit{name: name, number: idx + 1, snippet: snippet})
						break
					}
				} else if varPassedToCall(codeK, v) {
					hits = append(hits, timingHit{name: name, number: idx + 1, snippet: snippet})
					break
				}
			}
			continue
		}

		if loc := goAssignNowAddRe.FindStringSubmatchIndex(code); loc != nil {
			v := code[loc[2]:loc[3]]
			expr, afterIdx, ok := extractBalancedParens(code, loc[1]-1)
			if !ok {
				continue
			}
			dur, ok := resolveGoDurationSeconds(expr, consts, nil)
			if !ok || dur <= 0 || dur >= hangGuardSeconds {
				continue
			}
			pollRe := regexp.MustCompile(`\btime\.(?:Now\(\)\.(?:After|Before)|Until)\(\s*` + regexp.QuoteMeta(v) + `\s*\)`)
			if pollRe.MatchString(code[afterIdx:]) {
				hits = append(hits, timingHit{name: name, number: idx + 1, snippet: snippet})
				continue
			}
			reassignRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(v) + `\s*:?=`)
			for k := idx + 1; k < len(lines); k++ {
				codeK := stripGoLineComment(lines[k])
				if goFuncDeclRe.MatchString(codeK) || reassignRe.MatchString(codeK) {
					break
				}
				if pollRe.MatchString(codeK) {
					hits = append(hits, timingHit{name: name, number: idx + 1, snippet: snippet})
					break
				}
			}
			continue
		}

		if loc := goAssignTimerRe.FindStringSubmatchIndex(code); loc != nil {
			v := code[loc[2]:loc[3]]
			expr, _, ok := extractBalancedParens(code, loc[1]-1)
			if !ok {
				continue
			}
			dur, ok := resolveGoDurationSeconds(expr, consts, nil)
			if !ok || dur <= 0 || dur >= hangGuardSeconds {
				continue
			}
			caseRe := regexp.MustCompile(`^\s*case\s*<-\s*` + regexp.QuoteMeta(v) + `\.C\s*:`)
			reassignRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(v) + `\s*:?=`)
			for k := idx + 1; k < len(lines); k++ {
				codeK := stripGoLineComment(lines[k])
				if goFuncDeclRe.MatchString(codeK) || reassignRe.MatchString(codeK) {
					break
				}
				if caseRe.MatchString(codeK) {
					colonPos := strings.IndexByte(codeK, ':')
					if caseBodyFails(lines, k, colonPos) {
						hits = append(hits, timingHit{name: name, number: idx + 1, snippet: snippet})
						break
					}
				}
			}
		}
	}
	return hits
}

func parseTimingDeclarations(raw []byte, label string) ([]timingDeclaration, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if len(top) != 1 || top["declarations"] == nil {
		return nil, fmt.Errorf("%s: expected a single 'declarations' key", label)
	}
	var rawEntries []json.RawMessage
	if err := json.Unmarshal(top["declarations"], &rawEntries); err != nil {
		return nil, fmt.Errorf("%s: 'declarations' must be a list", label)
	}
	entries := make([]timingDeclaration, 0, len(rawEntries))
	seen := make(map[[2]string]bool)
	required := []string{"file", "snippet", "kind", "reason", "repair"}
	for idx, rawEntry := range rawEntries {
		where := fmt.Sprintf("%s: declarations[%d]", label, idx)
		var obj map[string]any
		if err := json.Unmarshal(rawEntry, &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("%s: expected an object", where)
		}
		if len(obj) != len(required) {
			keys := make([]string, 0, len(obj))
			for k := range obj {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			return nil, fmt.Errorf("%s: expected keys file, snippet, kind, reason, repair; got %v", where, keys)
		}
		for _, k := range required {
			v, ok := obj[k]
			if !ok {
				keys := make([]string, 0, len(obj))
				for okKey := range obj {
					keys = append(keys, okKey)
				}
				sort.Strings(keys)
				return nil, fmt.Errorf("%s: expected keys file, snippet, kind, reason, repair; got %v", where, keys)
			}
			s, isStr := v.(string)
			if !isStr || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("%s needs a non-empty '%s'", where, k)
			}
		}
		var td timingDeclaration
		if err := json.Unmarshal(rawEntry, &td); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if td.Kind != "liveness" && td.Kind != "backlog" {
			return nil, fmt.Errorf("%s names kind %q, which is not liveness or backlog", where, td.Kind)
		}
		key := [2]string{td.File, td.Snippet}
		if seen[key] {
			return nil, fmt.Errorf("%s repeats the declaration for %v", where, key)
		}
		seen[key] = true
		entries = append(entries, td)
	}
	return entries, nil
}

func blobBytes(root, rev, filePath string) ([]byte, bool, error) {
	listing, err := gitRun(root, true, "ls-tree", "-z", rev, "--", filePath)
	if err != nil {
		return nil, false, err
	}
	if listing == "" {
		return nil, false, nil
	}
	entry, _, _ := strings.Cut(listing, "\x00")
	meta, found, ok := strings.Cut(entry, "\t")
	if !ok || found != filePath {
		return nil, false, nil
	}
	fields := strings.Fields(meta)
	if len(fields) != 3 {
		return nil, false, nil
	}
	mode, kind, obj := fields[0], fields[1], fields[2]
	if kind != "blob" || (mode != "100644" && mode != "100755") {
		return nil, false, nil
	}
	cmd := exec.Command(gitExecutable(), "-C", root, "cat-file", "blob", obj)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = fmt.Sprintf("cannot read blob %s", obj)
		}
		return nil, false, errors.New(msg)
	}
	return stdout.Bytes(), true, nil
}

func readBlobsBatch(root string, revPaths map[string][]string) (map[[2]string][]byte, error) {
	keyToObj := make(map[[2]string]string)
	seenObj := make(map[string]bool)
	var uniqueObjs []string

	revs := make([]string, 0, len(revPaths))
	for rev := range revPaths {
		revs = append(revs, rev)
	}
	sort.Strings(revs)

	const chunkSize = 500
	for _, rev := range revs {
		paths := revPaths[rev]
		if len(paths) == 0 {
			continue
		}
		seenPath := make(map[string]bool, len(paths))
		dedup := make([]string, 0, len(paths))
		for _, p := range paths {
			if p != "" && !seenPath[p] {
				seenPath[p] = true
				dedup = append(dedup, p)
			}
		}
		for start := 0; start < len(dedup); start += chunkSize {
			end := start + chunkSize
			if end > len(dedup) {
				end = len(dedup)
			}
			args := append([]string{"ls-tree", "-z", rev, "--"}, dedup[start:end]...)
			listing, err := gitRun(root, true, args...)
			if err != nil {
				return nil, err
			}
			for _, entry := range strings.Split(listing, "\x00") {
				if entry == "" {
					continue
				}
				meta, found, ok := strings.Cut(entry, "\t")
				if !ok || !seenPath[found] {
					continue
				}
				fields := strings.Fields(meta)
				if len(fields) != 3 {
					continue
				}
				mode, kind, obj := fields[0], fields[1], fields[2]
				if kind != "blob" || (mode != "100644" && mode != "100755") {
					continue
				}
				keyToObj[[2]string{rev, found}] = obj
				if !seenObj[obj] {
					seenObj[obj] = true
					uniqueObjs = append(uniqueObjs, obj)
				}
			}
		}
	}

	out := make(map[[2]string][]byte, len(keyToObj))
	if len(uniqueObjs) == 0 {
		return out, nil
	}

	var stdinBuf bytes.Buffer
	for _, obj := range uniqueObjs {
		stdinBuf.WriteString(obj)
		stdinBuf.WriteByte('\n')
	}
	cmd := exec.Command(gitExecutable(), "-C", root, "cat-file", "--batch")
	cmd.Stdin = &stdinBuf
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = "git cat-file --batch failed"
		}
		return nil, errors.New(msg)
	}

	objContent := make(map[string][]byte, len(uniqueObjs))
	r := bufio.NewReader(&stdout)
	for _, obj := range uniqueObjs {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("read cat-file header for %s: %w", obj, err)
		}
		header = strings.TrimSuffix(header, "\n")
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			return nil, fmt.Errorf("cannot read blob %s", obj)
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected cat-file header %q", header)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid cat-file size %q: %w", fields[2], err)
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("read blob %s: %w", obj, err)
		}
		if nl, err := r.ReadByte(); err != nil || nl != '\n' {
			return nil, fmt.Errorf("read blob %s trailing newline: %v", obj, err)
		}
		objContent[obj] = data
	}

	for key, obj := range keyToObj {
		out[key] = objContent[obj]
	}
	return out, nil
}

type structuralFinding struct {
	Rule      string `json:"rule"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Symbol    string `json:"symbol"`
	Construct string `json:"construct"`
	Snippet   string `json:"snippet,omitempty"`
	Severity  string `json:"severity"`
	Remedy    string `json:"remedy"`
}

func renderASTNode(fset *token.FileSet, node any) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, node); err != nil {
		return ""
	}
	return buf.String()
}

func renderASTSingleLine(fset *token.FileSet, node any) string {
	return strings.Join(strings.Fields(renderASTNode(fset, node)), " ")
}

func funcDeclKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return fn.Name.Name + "#" + strings.TrimSpace(fmt.Sprintf("%T", fn.Recv.List[0].Type))
}

func diffScopedGoTestFuncs(filePath string, baseBytes []byte, hasBase bool, headBytes []byte) (*token.FileSet, *ast.File, []*ast.FuncDecl) {
	fsetHead := token.NewFileSet()
	headFile, err := parser.ParseFile(fsetHead, filePath, headBytes, parser.ParseComments)
	if err != nil {
		return nil, nil, nil
	}
	baseFuncs := make(map[string]string)
	if hasBase {
		fsetBase := token.NewFileSet()
		if baseFile, err := parser.ParseFile(fsetBase, filePath, baseBytes, parser.ParseComments); err == nil {
			for _, decl := range baseFile.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					baseFuncs[funcDeclKey(fn)] = renderASTNode(fsetBase, fn)
				}
			}
		} else {
			hasBase = false
		}
	}
	var inScope []*ast.FuncDecl
	for _, decl := range headFile.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if !hasBase {
			inScope = append(inScope, fn)
			continue
		}
		if prev, exists := baseFuncs[funcDeclKey(fn)]; !exists || prev != renderASTNode(fsetHead, fn) {
			inScope = append(inScope, fn)
		}
	}
	return fsetHead, headFile, inScope
}

func isTimeCall(call *ast.CallExpr, method string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != method {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "time"
}

func isExecGoBuildCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "exec" {
		return false
	}
	var cmdIdx int
	switch sel.Sel.Name {
	case "Command":
		cmdIdx = 0
	case "CommandContext":
		cmdIdx = 1
	default:
		return false
	}
	if len(call.Args) <= cmdIdx+1 {
		return false
	}
	cmdLit, ok := call.Args[cmdIdx].(*ast.BasicLit)
	if !ok || cmdLit.Kind != token.STRING {
		return false
	}
	cmdVal, err := strconv.Unquote(cmdLit.Value)
	if err != nil || cmdVal != "go" {
		return false
	}
	subLit, ok := call.Args[cmdIdx+1].(*ast.BasicLit)
	if !ok || subLit.Kind != token.STRING {
		return false
	}
	subVal, err := strconv.Unquote(subLit.Value)
	if err != nil {
		return false
	}
	if subVal == "build" {
		return true
	}
	if subVal == "test" {
		for _, arg := range call.Args[cmdIdx+2:] {
			if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if v, err := strconv.Unquote(lit.Value); err == nil && v == "-c" {
					return true
				}
			}
		}
	}
	return false
}

func testingTParamName(fn *ast.FuncDecl) string {
	if fn.Recv != nil || fn.Type == nil || fn.Type.Params == nil {
		return ""
	}
	for _, field := range fn.Type.Params.List {
		star, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "testing" || sel.Sel.Name != "T" {
			continue
		}
		if len(field.Names) > 0 {
			return field.Names[0].Name
		}
	}
	return ""
}

func hasOptOutComment(fset *token.FileSet, file *ast.File, fn *ast.FuncDecl, marker string) bool {
	if marker == "" {
		return false
	}
	if fn.Doc != nil {
		for _, c := range fn.Doc.List {
			if strings.Contains(c.Text, marker) {
				return true
			}
		}
	}
	fnLine := fset.Position(fn.Pos()).Line
	fnEnd := fn.End()
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			if !strings.Contains(c.Text, marker) {
				continue
			}
			cLine := fset.Position(c.Pos()).Line
			if cLine == fnLine || (c.Pos() >= fn.Pos() && c.End() <= fnEnd) {
				return true
			}
		}
	}
	return false
}

func callsMethodOnIdent(body *ast.BlockStmt, identName, methodName string) bool {
	if body == nil || identName == "" || identName == "_" {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != methodName {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if ok && id.Name == identName {
			found = true
			return false
		}
		return true
	})
	return found
}

func matchesPackagePrefix(pkgDir string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	normDir := strings.TrimSuffix(pkgDir, "/")
	for _, raw := range prefixes {
		p := strings.TrimSuffix(strings.TrimSpace(raw), "/")
		if p == "" {
			continue
		}
		if normDir == p || strings.HasPrefix(normDir+"/", p+"/") {
			return true
		}
	}
	return false
}

func collectStructuralFindingsForFile(
	filePath string,
	baseBytes []byte,
	hasBase bool,
	headBytes []byte,
	tb testbudgets.Policy,
	sleepDeclared map[[2]string]timingDeclaration,
	buildDeclared map[[2]string]timingDeclaration,
	matched map[[2]string]bool,
) []structuralFinding {
	fset, file, inScope := diffScopedGoTestFuncs(filePath, baseBytes, hasBase, headBytes)
	if fset == nil || len(inScope) == 0 {
		return nil
	}
	headLines := splitLines(string(headBytes))
	snippetAt := func(line int) string {
		if line >= 1 && line <= len(headLines) {
			return strings.Join(strings.Fields(headLines[line-1]), " ")
		}
		return ""
	}

	sleepMode := tb.Structural.ForbidExplicitSleep.Mode
	buildMode := tb.Structural.ForbidRedundantBuilds.Mode
	parallelMode := tb.Structural.RequireParallelTests.Mode
	optOut := tb.Structural.RequireParallelTests.OptOutMarker
	if optOut == "" {
		optOut = "tillr:serial"
	}
	pkgMatches := matchesPackagePrefix(path.Dir(filePath), tb.Structural.RequireParallelTests.Packages)

	var findings []structuralFinding
	for _, fn := range inScope {
		if fn.Body == nil {
			continue
		}
		if sleepMode == "profile" || sleepMode == "block" {
			var commSkip ast.Node
			var inspectSleep func(ast.Node)
			inspectSleep = func(n ast.Node) {
				if n == nil {
					return
				}
				switch node := n.(type) {
				case *ast.CommClause:
					if node.Comm != nil {
						switch comm := node.Comm.(type) {
						case *ast.ExprStmt:
							commSkip = comm.X
						case *ast.AssignStmt:
							if len(comm.Rhs) == 1 {
								commSkip = comm.Rhs[0]
							}
						}
					}
					ast.Inspect(node, func(child ast.Node) bool {
						if child == nil {
							return false
						}
						if child == commSkip {
							return false
						}
						if child != node {
							if cc, ok := child.(*ast.CommClause); ok {
								inspectSleep(cc)
								return false
							}
						}
						if call, ok := child.(*ast.CallExpr); ok && isTimeCall(call, "Sleep") {
							line := fset.Position(call.Pos()).Line
							snip := snippetAt(line)
							if _, ok := sleepDeclared[[2]string{filePath, snip}]; ok {
								matched[[2]string{filePath, snip}] = true
								return false
							}
							findings = append(findings, structuralFinding{
								Rule:      "forbid_explicit_sleep",
								File:      filePath,
								Line:      line,
								Symbol:    fn.Name.Name,
								Construct: renderASTSingleLine(fset, call),
								Snippet:   snip,
								Severity:  sleepMode,
								Remedy:    "replace time.Sleep/<-time.After with a deterministic condition wait or channel signal, or declare it in tools/gate-timing-declarations.json",
							})
							return false
						}
						if un, ok := child.(*ast.UnaryExpr); ok && un.Op == token.ARROW {
							if call, ok := un.X.(*ast.CallExpr); ok && isTimeCall(call, "After") {
								line := fset.Position(un.Pos()).Line
								snip := snippetAt(line)
								if _, ok := sleepDeclared[[2]string{filePath, snip}]; ok {
									matched[[2]string{filePath, snip}] = true
									return false
								}
								findings = append(findings, structuralFinding{
									Rule:      "forbid_explicit_sleep",
									File:      filePath,
									Line:      line,
									Symbol:    fn.Name.Name,
									Construct: renderASTSingleLine(fset, un),
									Snippet:   snip,
									Severity:  sleepMode,
									Remedy:    "replace time.Sleep/<-time.After with a deterministic condition wait or channel signal, or declare it in tools/gate-timing-declarations.json",
								})
								return false
							}
						}
						return true
					})
					commSkip = nil
					return
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					return false
				}
				if cc, ok := n.(*ast.CommClause); ok {
					inspectSleep(cc)
					return false
				}
				if call, ok := n.(*ast.CallExpr); ok && isTimeCall(call, "Sleep") {
					line := fset.Position(call.Pos()).Line
					snip := snippetAt(line)
					if _, ok := sleepDeclared[[2]string{filePath, snip}]; ok {
						matched[[2]string{filePath, snip}] = true
						return false
					}
					findings = append(findings, structuralFinding{
						Rule:      "forbid_explicit_sleep",
						File:      filePath,
						Line:      line,
						Symbol:    fn.Name.Name,
						Construct: renderASTSingleLine(fset, call),
						Snippet:   snip,
						Severity:  sleepMode,
						Remedy:    "replace time.Sleep/<-time.After with a deterministic condition wait or channel signal, or declare it in tools/gate-timing-declarations.json",
					})
					return false
				}
				if un, ok := n.(*ast.UnaryExpr); ok && un.Op == token.ARROW {
					if call, ok := un.X.(*ast.CallExpr); ok && isTimeCall(call, "After") {
						line := fset.Position(un.Pos()).Line
						snip := snippetAt(line)
						if _, ok := sleepDeclared[[2]string{filePath, snip}]; ok {
							matched[[2]string{filePath, snip}] = true
							return false
						}
						findings = append(findings, structuralFinding{
							Rule:      "forbid_explicit_sleep",
							File:      filePath,
							Line:      line,
							Symbol:    fn.Name.Name,
							Construct: renderASTSingleLine(fset, un),
							Snippet:   snip,
							Severity:  sleepMode,
							Remedy:    "replace time.Sleep/<-time.After with a deterministic condition wait or channel signal, or declare it in tools/gate-timing-declarations.json",
						})
						return false
					}
				}
				return true
			})
		}

		if (buildMode == "profile" || buildMode == "block") && fn.Name.Name != "TestMain" {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					return false
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Do" {
					return false
				}
				if isExecGoBuildCall(call) {
					line := fset.Position(call.Pos()).Line
					snip := snippetAt(line)
					if _, ok := buildDeclared[[2]string{filePath, snip}]; ok {
						matched[[2]string{filePath, snip}] = true
						return false
					}
					findings = append(findings, structuralFinding{
						Rule:      "forbid_redundant_builds",
						File:      filePath,
						Line:      line,
						Symbol:    fn.Name.Name,
						Construct: renderASTSingleLine(fset, call),
						Snippet:   snip,
						Severity:  buildMode,
						Remedy:    "move the go build into TestMain or a shared sync.Once helper, or declare it in tools/gate-timing-declarations.json",
					})
					return false
				}
				return true
			})
		}

		if (parallelMode == "profile" || parallelMode == "block") && pkgMatches {
			if strings.HasPrefix(fn.Name.Name, "Test") && fn.Name.Name != "TestMain" {
				tName := testingTParamName(fn)
				if tName != "" && !hasOptOutComment(fset, file, fn, optOut) && !callsMethodOnIdent(fn.Body, tName, "Parallel") {
					findings = append(findings, structuralFinding{
						Rule:      "require_parallel_tests",
						File:      filePath,
						Line:      fset.Position(fn.Pos()).Line,
						Symbol:    fn.Name.Name,
						Construct: "missing " + tName + ".Parallel()",
						Severity:  parallelMode,
						Remedy:    fmt.Sprintf("call %s.Parallel() in %s or annotate with // %s <reason>", tName, fn.Name.Name, optOut),
					})
				}
			}
		}
	}
	return findings
}

func loadAllowlistMap(root, head, allowlistPath string, defaultDecls map[[2]string]timingDeclaration) (map[[2]string]timingDeclaration, error) {
	if allowlistPath == "" || allowlistPath == timingDeclarationsPath {
		return defaultDecls, nil
	}
	raw, ok, err := blobBytes(root, head, allowlistPath)
	if err != nil {
		return nil, err
	}
	if !ok {
		return map[[2]string]timingDeclaration{}, nil
	}
	decls, err := parseTimingDeclarations(raw, allowlistPath)
	if err != nil {
		return nil, err
	}
	m := make(map[[2]string]timingDeclaration, len(decls))
	for _, d := range decls {
		m[[2]string{d.File, d.Snippet}] = d
	}
	return m, nil
}

func structuralFindingsForDiff(root, base, head string, tb testbudgets.Policy) ([]structuralFinding, error) {
	diffOut, err := gitRun(root, true, "diff", "--name-only", "--no-renames", "-z", base, head)
	if err != nil {
		return nil, err
	}
	var changedGoTests []string
	for _, p := range strings.Split(diffOut, "\x00") {
		if p != "" && isTimingTestPath(p) && strings.HasSuffix(p, "_test.go") {
			changedGoTests = append(changedGoTests, p)
		}
	}
	if len(changedGoTests) == 0 {
		return nil, nil
	}
	sort.Strings(changedGoTests)

	defaultDecls := make(map[[2]string]timingDeclaration)
	if rawDecl, ok, err := blobBytes(root, head, timingDeclarationsPath); err != nil {
		return nil, err
	} else if ok {
		decls, err := parseTimingDeclarations(rawDecl, timingDeclarationsPath)
		if err != nil {
			return nil, err
		}
		for _, d := range decls {
			defaultDecls[[2]string{d.File, d.Snippet}] = d
		}
	}
	sleepDeclared, err := loadAllowlistMap(root, head, tb.Structural.ForbidExplicitSleep.AllowlistFile, defaultDecls)
	if err != nil {
		return nil, err
	}
	buildDeclared, err := loadAllowlistMap(root, head, tb.Structural.ForbidRedundantBuilds.AllowlistFile, defaultDecls)
	if err != nil {
		return nil, err
	}
	matched := make(map[[2]string]bool)
	var all []structuralFinding
	for _, p := range changedGoTests {
		headBytes, ok, err := blobBytes(root, head, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		baseBytes, hasBase, err := blobBytes(root, base, p)
		if err != nil {
			return nil, err
		}
		all = append(all, collectStructuralFindingsForFile(p, baseBytes, hasBase, headBytes, tb, sleepDeclared, buildDeclared, matched)...)
	}
	return all, nil
}

func elapsedTimeFindings(root, base, head string) ([]string, error) {
	diffOut, err := gitRun(root, true, "diff", "--name-only", "--no-renames", "-z", base, head)
	if err != nil {
		return nil, err
	}
	changedTests := make(map[string]bool)
	declChanged := false
	for _, p := range strings.Split(diffOut, "\x00") {
		if p == "" {
			continue
		}
		if isTimingTestPath(p) {
			changedTests[p] = true
		}
		if p == timingDeclarationsPath {
			declChanged = true
		}
	}
	if len(changedTests) == 0 && !declChanged {
		return nil, nil
	}

	headBatch := make([]string, 0, len(changedTests)+2)
	headBatch = append(headBatch, timingDeclarationsPath, "config/tillr/gate-policy.json")
	for p := range changedTests {
		headBatch = append(headBatch, p)
	}
	var baseBatch []string
	if declChanged {
		baseBatch = append(baseBatch, timingDeclarationsPath)
	}
	for p := range changedTests {
		if strings.HasSuffix(p, "_test.go") {
			baseBatch = append(baseBatch, p)
		}
	}
	blobs, err := readBlobsBatch(root, map[string][]string{
		head: headBatch,
		base: baseBatch,
	})
	if err != nil {
		return nil, err
	}
	getBlob := func(rev, p string) ([]byte, bool, error) {
		if data, ok := blobs[[2]string{rev, p}]; ok {
			return data, true, nil
		}
		if rev == head {
			for _, bp := range headBatch {
				if bp == p {
					return nil, false, nil
				}
			}
		} else if rev == base {
			for _, bp := range baseBatch {
				if bp == p {
					return nil, false, nil
				}
			}
		}
		return blobBytes(root, rev, p)
	}

	var declarations []timingDeclaration
	rawHead, hasHeadDecl := blobs[[2]string{head, timingDeclarationsPath}]
	if hasHeadDecl {
		declarations, err = parseTimingDeclarations(rawHead, timingDeclarationsPath)
		if err != nil {
			return []string{err.Error()}, nil
		}
	}

	addedDeclKeys := make(map[[2]string]bool)
	removedDeclFiles := make(map[string]bool)
	if declChanged {
		rawBase, hasBaseDecl := blobs[[2]string{base, timingDeclarationsPath}]
		var baseDecls []timingDeclaration
		if hasBaseDecl {
			baseDecls, err = parseTimingDeclarations(rawBase, timingDeclarationsPath)
			if err != nil {
				return []string{fmt.Sprintf("base %s: %v", timingDeclarationsPath, err)}, nil
			}
		}
		baseKeys := make(map[[2]string]bool, len(baseDecls))
		for _, d := range baseDecls {
			baseKeys[[2]string{d.File, d.Snippet}] = true
		}
		headKeys := make(map[[2]string]bool, len(declarations))
		for _, d := range declarations {
			k := [2]string{d.File, d.Snippet}
			headKeys[k] = true
			if !baseKeys[k] {
				addedDeclKeys[k] = true
			}
		}
		for k := range baseKeys {
			if !headKeys[k] && isTimingTestPath(k[0]) {
				removedDeclFiles[k[0]] = true
			}
		}
	}

	scanSet := make(map[string]bool)
	for p := range changedTests {
		scanSet[p] = true
	}
	for p := range removedDeclFiles {
		scanSet[p] = true
	}
	for k := range addedDeclKeys {
		if isTimingTestPath(k[0]) {
			scanSet[k[0]] = true
		}
	}
	scanPaths := make([]string, 0, len(scanSet))
	for p := range scanSet {
		scanPaths = append(scanPaths, p)
	}
	sort.Strings(scanPaths)

	declared := make(map[[2]string]timingDeclaration, len(declarations))
	for _, d := range declarations {
		declared[[2]string{d.File, d.Snippet}] = d
	}

	var tb testbudgets.Policy
	rawPolicy, hasPolicy := blobs[[2]string{head, "config/tillr/gate-policy.json"}]
	if hasPolicy {
		tb, err = testbudgets.ParseGatePolicyBytes(rawPolicy, "config/tillr/gate-policy.json")
		if err != nil {
			return []string{err.Error()}, nil
		}
	} else {
		tb = testbudgets.DefaultAbsent()
	}

	sleepDeclared, err := loadAllowlistMap(root, head, tb.Structural.ForbidExplicitSleep.AllowlistFile, declared)
	if err != nil {
		return []string{err.Error()}, nil
	}
	buildDeclared, err := loadAllowlistMap(root, head, tb.Structural.ForbidRedundantBuilds.AllowlistFile, declared)
	if err != nil {
		return []string{err.Error()}, nil
	}

	var elapsedHits, deadlineHits []timingHit
	var structuralHits []structuralFinding
	matched := make(map[[2]string]bool)
	for _, name := range scanPaths {
		content, ok, err := getBlob(head, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		text := string(content)
		elapsedHits = append(elapsedHits, elapsedTimeHitsInText(name, text)...)
		deadlineHits = append(deadlineHits, shortDeadlineHitsInText(name, text)...)
		if tb.Present && changedTests[name] && strings.HasSuffix(name, "_test.go") {
			baseBytes, hasBase, err := getBlob(base, name)
			if err != nil {
				return nil, err
			}
			structuralHits = append(structuralHits, collectStructuralFindingsForFile(
				name, baseBytes, hasBase, content, tb, sleepDeclared, buildDeclared, matched,
			)...)
		}
	}

	var findings []string
	var undeclaredElapsed []string
	for _, h := range elapsedHits {
		k := [2]string{h.name, h.snippet}
		matched[k] = true
		if _, ok := declared[k]; !ok {
			undeclaredElapsed = append(undeclaredElapsed, fmt.Sprintf("%s:%d: %s", h.name, h.number, h.snippet))
		}
	}
	if len(undeclaredElapsed) > 0 {
		findings = append(findings, undeclaredTimingPrefix+strings.Join(undeclaredElapsed, "; "))
	}

	var undeclaredDeadlines []string
	for _, h := range deadlineHits {
		k := [2]string{h.name, h.snippet}
		matched[k] = true
		if _, ok := declared[k]; !ok {
			undeclaredDeadlines = append(undeclaredDeadlines, fmt.Sprintf("%s:%d: %s", h.name, h.number, h.snippet))
		}
	}
	if len(undeclaredDeadlines) > 0 {
		findings = append(findings, shortDeadlinePrefix+strings.Join(undeclaredDeadlines, "; "))
	}

	for _, sf := range structuralHits {
		if sf.Severity == "block" {
			findings = append(findings, fmt.Sprintf("%s: %s:%d (%s): %s; %s",
				sf.Rule, sf.File, sf.Line, sf.Symbol, sf.Construct, sf.Remedy))
		}
	}

	var stale []string
	checkedWholeFile := make(map[string]bool)
	for _, d := range declarations {
		k := [2]string{d.File, d.Snippet}
		if matched[k] || (!changedTests[d.File] && !addedDeclKeys[k]) {
			continue
		}
		// Structural findings cover changed functions only, but a declaration
		// can still match an unchanged function. Check the whole head AST for
		// matches without reporting unrelated pre-existing violations.
		if tb.Present && scanSet[d.File] && strings.HasSuffix(d.File, "_test.go") && !checkedWholeFile[d.File] {
			checkedWholeFile[d.File] = true
			content, ok, err := getBlob(head, d.File)
			if err != nil {
				return nil, err
			}
			if ok {
				collectStructuralFindingsForFile(d.File, nil, false, content, tb, sleepDeclared, buildDeclared, matched)
			}
		}
		if !matched[k] {
			stale = append(stale, fmt.Sprintf("%s: %s", d.File, d.Snippet))
		}
	}
	if len(stale) > 0 {
		findings = append(findings, staleTimingPrefix+strings.Join(stale, "; "))
	}
	return findings, nil
}

func cmdElapsedTime(args []string) int {
	failJudge := func(err error) int {
		fmt.Fprintf(os.Stderr, "elapsed-time: could not judge: %v\n", err)
		return 4
	}
	if len(args) != 2 {
		return failJudge(errors.New("missing base and head arguments; supply BASE HEAD"))
	}
	base, head := args[0], args[1]
	root, err := os.Getwd()
	if err != nil {
		return failJudge(err)
	}
	if err := validateBaseHead(root, base, head); err != nil {
		return failJudge(err)
	}
	findings, err := elapsedTimeFindings(root, base, head)
	if err != nil {
		return failJudge(err)
	}
	if len(findings) > 0 {
		fmt.Println(strings.Join(findings, "\n"))
		return 1
	}
	return 0
}
