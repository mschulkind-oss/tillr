package evidencebrief

import (
	"regexp"
	"strings"
)

var (
	wholeGoTest = regexp.MustCompile(`go\s+(?:-C\s+\S+\s+)?test\s+\./\.\.\.`)
	wholeShards = regexp.MustCompile(`tillr-gate\b.*\bshards\s+(\S+)`)
)

// RewriteVerification rewrites each whole-suite line in verification (D-ER7): a
// `go test ./...` and a whole-module `tillr-gate shards <module>` become a compile check
// (`go test -exec true ./...`) with a note that the gate runs the suite once and that
// targeted `-run` tests cover the change. A line that already carries `-exec true`, a
// `-run` selection or a `-c`/`-list` flag is left alone, and so is everything when granted
// is true (the item holds a loop-staged suite grant).
func RewriteVerification(verification string, granted bool) string {
	if granted || verification == "" {
		return verification
	}
	lines := strings.Split(verification, "\n")
	for i, line := range lines {
		if narrowed(line) {
			continue
		}
		switch {
		case wholeGoTest.MatchString(line):
			lines[i] = note(wholeGoTest.ReplaceAllString(line, "go test -exec true ./..."))
		case wholeShards.MatchString(line):
			m := wholeShards.FindStringSubmatch(line)
			module := strings.Trim(m[1], "`'\"")
			lines[i] = note("cd " + module + " && go test -exec true ./...")
		}
	}
	return strings.Join(lines, "\n")
}

func narrowed(line string) bool {
	for _, tok := range []string{"-exec true", " -run ", " -c ", " -list "} {
		if strings.Contains(line, tok) {
			return true
		}
	}
	return false
}

func note(rewritten string) string {
	return rewritten + " (compile check only: the landing gate runs the full suite once; run targeted tests with `go test ./<pkg> -run '^TestName$'`)"
}
