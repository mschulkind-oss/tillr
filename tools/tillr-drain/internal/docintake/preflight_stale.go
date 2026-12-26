package docintake

import (
	"regexp"
	"sort"
	"strings"
)

// MaxPreflightCandidates caps the screening leads one pre-dispatch pass verifies.
const MaxPreflightCandidates = 3

// DefaultStaleCommitWindow is the bounded first-parent trunk history a pass screens.
const DefaultStaleCommitWindow = 5000

// Match bases for a screening lead. Priority orders them: lower wins.
const (
	BasisResolvesVia    = "resolves-via"
	BasisExplicitID     = "explicit-id"
	BasisSubjectOverlap = "subject-overlap"
)

// PreflightCandidate is one screening lead: a commit or landed item that may already
// satisfy the item. A lead is never a closure by itself; the verifier decides.
type PreflightCandidate struct {
	SHA      string
	Basis    string
	Priority int
	Shared   int
	Ratio    float64
	Pos      int
}

// StaleCommit is one first-parent trunk commit, newest first; Pos is its index.
type StaleCommit struct {
	SHA     string
	Subject string
	Pos     int
}

// StaleCommitInput is the item identity that commit screening matches against.
type StaleCommitInput struct {
	ItemID  string
	BodyRef string
	Title   string
}

var (
	resolvesViaLine = regexp.MustCompile(`(?i)^\s*(?:[-*+]\s+)?(?:\*\*)?(?:resolves|closes)[- ]via:(?:\*\*)?(.*)$`)
	commitPointer   = regexp.MustCompile(`^commit:([0-9a-fA-F]{7,40})$`)
	itemPointer     = regexp.MustCompile(`^item:([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	conventionalPre = regexp.MustCompile(`^[a-zA-Z]+(\([^)]+\))?!?:[[:space:]]*`)
	taskTitlePre    = regexp.MustCompile(`(?i)^task\s+[^:]*:\s*`)
	taskRef         = regexp.MustCompile(`#task-([a-zA-Z0-9]+)`)
	nonAlnum        = regexp.MustCompile(`[^a-z0-9]+`)
)

var stopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "that": true, "this": true,
	"into": true, "onto": true, "when": true, "where": true, "all": true, "both": true, "not": true,
	"are": true, "was": true, "were": true, "has": true, "have": true, "had": true, "its": true,
	"per": true, "via": true, "use": true, "add": true, "fix": true, "still": true, "already": true,
	"more": true, "than": true, "only": true, "before": true, "after": true, "under": true, "over": true,
	"between": true, "within": true, "without": true,
}

// ExtractResolvesViaLeads reads optional `Resolves via:` / `Closes via:` lines outside
// fenced code blocks. It returns lowercase full-or-short commit hex from strict
// `commit:<hex>` pointers and non-self `item:<id>` pointers, deduplicated in order.
// Untyped prose, doc: pointers, and malformed tokens are ignored.
func ExtractResolvesViaLeads(text, selfID string) (commits, items []string) {
	seenC := map[string]bool{}
	seenI := map[string]bool{}
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		m := resolvesViaLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, tok := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '*' }) {
			tok = strings.TrimRight(tok, ".;")
			if c := commitPointer.FindStringSubmatch(tok); c != nil {
				hex := strings.ToLower(c[1])
				if !seenC[hex] {
					seenC[hex] = true
					commits = append(commits, hex)
				}
				continue
			}
			if it := itemPointer.FindStringSubmatch(tok); it != nil && it[1] != selfID {
				if !seenI[it[1]] {
					seenI[it[1]] = true
					items = append(items, it[1])
				}
			}
		}
	}
	return commits, items
}

// NormalizeSubjectTokens returns the significant lowercase tokens of a commit subject
// (isCommit true: one leading conventional-commit prefix is stripped) or an item title
// (isCommit false: one leading `Task <id>:` prefix is stripped). Duplicates, tokens
// shorter than three characters, and stop words are dropped.
func NormalizeSubjectTokens(s string, isCommit bool) []string {
	s = strings.TrimSpace(s)
	if isCommit {
		s = conventionalPre.ReplaceAllString(s, "")
	} else {
		s = taskTitlePre.ReplaceAllString(s, "")
	}
	seen := map[string]bool{}
	var out []string
	for _, tok := range nonAlnum.Split(strings.ToLower(s), -1) {
		if len(tok) < 3 || stopWords[tok] || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

// LocalTaskID extracts the `<local-id>` from a `#task-<local-id>-...` companion-plan
// reference, lowercased, or "" when the reference names no task.
func LocalTaskID(bodyRef string) string {
	m := taskRef.FindStringSubmatch(strings.ToLower(bodyRef))
	if m == nil {
		return ""
	}
	return m[1]
}

// explicitIDMatch reports a delimiter-bounded item id or a task-marker match in subject.
func explicitIDMatch(subject string, in StaleCommitInput) bool {
	lower := strings.ToLower(subject)
	if in.ItemID != "" && delimitedIn(lower, strings.ToLower(in.ItemID)) {
		return true
	}
	local := LocalTaskID(in.BodyRef)
	if local == "" {
		return false
	}
	if delimitedIn(lower, "task "+local) || delimitedIn(lower, "tillr-task: "+local) {
		return true
	}
	if len(local) >= 3 && hasLetter(local) && hasDigit(local) {
		return strings.Contains(lower, "("+local+")") || strings.Contains(lower, "["+local+"]")
	}
	return false
}

// delimitedIn reports whether needle appears in haystack with no letter or digit
// immediately before or after it.
func delimitedIn(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	for start := 0; ; {
		i := strings.Index(haystack[start:], needle)
		if i < 0 {
			return false
		}
		i += start
		end := i + len(needle)
		if (i == 0 || !isAlnum(haystack[i-1])) && (end == len(haystack) || !isAlnum(haystack[end])) {
			return true
		}
		start = i + 1
	}
}

func isAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func hasLetter(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'a' && s[i] <= 'z' {
			return true
		}
	}
	return false
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

// EvaluateStaleCommitPreflight screens first-parent trunk commits (newest first) against
// the item identity. It returns explicit-id and subject-overlap leads, unranked; the
// caller merges them with resolves-via leads through RankPreflightCandidates.
func EvaluateStaleCommitPreflight(in StaleCommitInput, commits []StaleCommit) []PreflightCandidate {
	itemTokens := NormalizeSubjectTokens(in.Title, false)
	var out []PreflightCandidate
	for _, c := range commits {
		if len(c.SHA) != 40 {
			continue
		}
		if explicitIDMatch(c.Subject, in) {
			out = append(out, PreflightCandidate{SHA: c.SHA, Basis: BasisExplicitID, Priority: 1, Pos: c.Pos})
			continue
		}
		if len(itemTokens) < 3 {
			continue
		}
		commitTokens := NormalizeSubjectTokens(c.Subject, true)
		if len(commitTokens) < 3 {
			continue
		}
		inCommit := map[string]bool{}
		for _, t := range commitTokens {
			inCommit[t] = true
		}
		shared := 0
		for _, t := range itemTokens {
			if inCommit[t] {
				shared++
			}
		}
		minLen := len(itemTokens)
		if len(commitTokens) < minLen {
			minLen = len(commitTokens)
		}
		ratio := float64(shared) / float64(minLen)
		if (shared >= 4 || (minLen == 3 && shared == 3)) && ratio >= 0.60 {
			out = append(out, PreflightCandidate{SHA: c.SHA, Basis: BasisSubjectOverlap, Priority: 2, Shared: shared, Ratio: ratio, Pos: c.Pos})
		}
	}
	return out
}

// RankPreflightCandidates orders leads by priority, then ratio, shared tokens, and
// first-parent position, keeps the best lead per commit SHA, and caps the list at
// MaxPreflightCandidates.
func RankPreflightCandidates(cands []PreflightCandidate) []PreflightCandidate {
	sorted := append([]PreflightCandidate(nil), cands...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Priority != b.Priority {
			return a.Priority < b.Priority
		}
		if a.Ratio != b.Ratio {
			return a.Ratio > b.Ratio
		}
		if a.Shared != b.Shared {
			return a.Shared > b.Shared
		}
		return a.Pos < b.Pos
	})
	seen := map[string]bool{}
	var out []PreflightCandidate
	for _, c := range sorted {
		if seen[c.SHA] {
			continue
		}
		seen[c.SHA] = true
		out = append(out, c)
		if len(out) == MaxPreflightCandidates {
			break
		}
	}
	return out
}
