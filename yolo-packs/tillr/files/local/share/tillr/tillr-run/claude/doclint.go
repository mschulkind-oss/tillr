package claude

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// docLintSectionSign matches a section sign before a letter-suffixed section number, such as §12a.
var docLintSectionSign = regexp.MustCompile(`§[0-9]+[a-zA-Z]`)

const docLintSnippetBytes = 160

// docLintRefusal judges the lines that base..head adds to tracked Markdown and returns a
// terse refusal naming each offending file, line and snippet, or "" when none are found.
// It applies the same scratch rule as tools/gate/scratch.sh and the section-sign rule from
// docs/reference/document-evidence-rules.md. Fenced code is a specimen and is not judged.
func docLintRefusal(cwd, base, head string) (string, error) {
	diff, err := gitRun(cwd, "diff", "-U0", "--no-renames", "--no-color", "--diff-filter=AM", base, head, "--", "*.md")
	if err != nil {
		return "", err
	}
	added := docLintAddedLines(diff)
	paths := make([]string, 0, len(added))
	for path := range added {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var findings []string
	for _, path := range paths {
		content, err := gitRun(cwd, "show", head+":"+path)
		if err != nil {
			return "", err
		}
		inFence := false
		for i, line := range strings.Split(content, "\n") {
			lineNo := i + 1
			if docLintIsFence(line) {
				inFence = !inFence
				continue
			}
			if inFence || !added[path][lineNo] {
				continue
			}
			if finding := docLintViolation(path, lineNo, line); finding != "" {
				findings = append(findings, finding)
			}
		}
	}
	if len(findings) == 0 {
		return "", nil
	}
	return "Doc lint refused these added Markdown lines:\n" + strings.Join(findings, "\n") +
		"\nFix them, commit, and call `land` again.", nil
}

// docLintAddedLines maps each Markdown path in a -U0 diff to the set of added line numbers.
// Content lines begin with '+', '-' or ' ', so a line beginning with "diff --git " or "@@"
// is always a header.
func docLintAddedLines(diff string) map[string]map[int]bool {
	added := map[string]map[int]bool{}
	var path string
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			if idx := strings.LastIndex(line, " b/"); idx >= 0 {
				path = line[idx+len(" b/"):]
			}
		case strings.HasPrefix(line, "@@ "):
			start, count := docLintNewRange(line)
			if path == "" {
				continue
			}
			if added[path] == nil {
				added[path] = map[int]bool{}
			}
			for n := start; n < start+count; n++ {
				added[path][n] = true
			}
		}
	}
	return added
}

// docLintNewRange reads the "+start[,count]" part of a hunk header such as "@@ -1,2 +3,4 @@".
func docLintNewRange(header string) (start, count int) {
	fields := strings.Fields(header)
	if len(fields) < 3 {
		return 0, 0
	}
	spec := strings.TrimPrefix(fields[2], "+")
	startText, countText, hasCount := strings.Cut(spec, ",")
	start, _ = strconv.Atoi(startText)
	count = 1
	if hasCount {
		count, _ = strconv.Atoi(countText)
	}
	return start, count
}

func docLintIsFence(line string) bool {
	trimmed := strings.TrimLeft(line, " \t\v\f\r")
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

// docLintViolation returns a refusal line for one added prose line, or "" when it passes.
func docLintViolation(path string, lineNo int, line string) string {
	snippet := strings.TrimSpace(line)
	if len(snippet) > docLintSnippetBytes {
		snippet = snippet[:docLintSnippetBytes] + "..."
	}
	location := path + ":" + strconv.Itoa(lineNo) + ":"
	if (strings.Contains(line, ".yolo/durable") || strings.Contains(line, "YOLO_DURABLE_DIR")) &&
		!docLintScratchExcused(path, line) {
		return fmt.Sprintf("%s %q cites durable scratch; state the command, result and date, or copy the artifact into the repo.", location, snippet)
	}
	if docLintSectionSign.MatchString(line) {
		return fmt.Sprintf("%s %q uses a section sign on a letter-suffixed section; link it by heading anchor instead, e.g. [Section 4a](#4a-title).", location, snippet)
	}
	return ""
}

// docLintScratchExcused mirrors the documented locations that tools/gate/scratch.sh allows.
func docLintScratchExcused(path, line string) bool {
	const packPrefix = "yolo-packs/tillr/files/local/share/tillr/"
	name := path
	if rest, ok := strings.CutPrefix(path, packPrefix); ok {
		if strings.HasPrefix(rest, "docs/") {
			name = rest
		} else {
			name = "tools/" + rest
		}
	}
	switch name {
	case "docs/reference/tillr-distribution.md":
		return strings.Contains(line, "$YOLO_DURABLE_DIR/bin")
	case "tools/tillr-view/README.md":
		return strings.Contains(line, "tillr-observatory/<key>/`, where `<key>`") ||
			strings.Contains(line, "`<checkout>/.yolo/durable/tillr-observatory/logs/<hostname>-<port>/` and prints it at")
	}
	return false
}
