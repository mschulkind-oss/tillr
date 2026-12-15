package diffreview

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// IsCodeLanding reports whether a landing is reviewed (D-DR7): false when it
// changes nothing or every changed path matches a document pattern, true when
// any changed path does not. Patterns are slash-separated globs in which "*"
// stays within one segment and a "**" segment matches zero or more segments.
func IsCodeLanding(changedPaths, documentPatterns []string) bool {
	for _, p := range changedPaths {
		if !matchesAny(p, documentPatterns) {
			return true
		}
	}
	return false
}

func matchesAny(name string, patterns []string) bool {
	segments := strings.Split(name, "/")
	for _, pattern := range patterns {
		if matchSegments(strings.Split(pattern, "/"), segments) {
			return true
		}
	}
	return false
}

func matchSegments(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		for skip := 0; skip <= len(name); skip++ {
			if matchSegments(pattern[1:], name[skip:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, err := path.Match(pattern[0], name[0])
	return err == nil && ok && matchSegments(pattern[1:], name[1:])
}

// Candidate names the commits a review reads. BaseSHA..WorkerHeadSHA is what the
// author wrote; WorkerHeadSHA..HeadSHA is what the automation added afterwards.
// An empty WorkerHeadSHA means the automation added nothing.
type Candidate struct {
	BaseSHA, WorkerHeadSHA, HeadSHA string
}

// HasMaintenance reports whether the loop added commits to the author's work.
func (c Candidate) HasMaintenance() bool {
	return c.WorkerHeadSHA != "" && c.WorkerHeadSHA != c.HeadSHA
}

// FormatDiff builds candidate.diff. authorDiff is BaseSHA..WorkerHeadSHA (or
// BaseSHA..HeadSHA when there is no maintenance) and maintenanceDiff is
// WorkerHeadSHA..HeadSHA; the second part is added, and labelled as made by the
// automation, only when the candidate has maintenance commits.
func FormatDiff(c Candidate, authorDiff, maintenanceDiff string) string {
	if !c.HasMaintenance() {
		return authorDiff
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Part 1: the author's change, %s..%s\n", c.BaseSHA, c.WorkerHeadSHA)
	b.WriteString(withNewline(authorDiff))
	fmt.Fprintf(&b, "\n# Part 2: automation maintenance, %s..%s\n# No agent wrote this part: the loop added it after the author finished.\n", c.WorkerHeadSHA, c.HeadSHA)
	b.WriteString(withNewline(maintenanceDiff))
	return b.String()
}

func withNewline(s string) string {
	if s == "" || strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}

// Criterion is one item criterion with its id.
type Criterion struct{ ID, Text string }

// Objection is an earlier review objection and, when the worker has answered, the answer.
type Objection struct{ Text, Answer string }

// BriefInput is what the loop fills into the reviewer's brief.
type BriefInput struct {
	ItemTitle, ItemText string
	Criteria            []Criterion
	CommitMessage       string
	PassedChecks        []string
	Earlier             []Objection
	// EvaluatorInstructions is the workflow evaluator's extra instruction, if any (D-DR12).
	EvaluatorInstructions string
	DiffPath, VerdictPath string
}

const reviewerInstructions = `You are reviewing a change before it lands on the main branch. You did not
write it. Nothing you do may change this worktree.

1. Read the diff first: candidate.diff, and the commit message. Read all of
   it. Before you read anything else, write down in your own words what the
   change does and anything that looks wrong. A second part of the diff, when
   present, was made by the automation after the author finished.

2. Then read the item and its criteria, below. For each criterion decide: met,
   not met, or cannot be decided. "Met" needs a place in the diff or the tree
   that shows it.

3. Then read as much of the tree as you need: the code around the change, the
   tests, the design the item came from. The checks listed below already
   passed; do not run them again.

4. Last, read any earlier review and the author's answer to it. They are
   claims. Check them; do not cite them.

Object when a criterion is not met, or when you can point at one of these:
- accidental: debug output, a leftover or unrelated file, generated junk
- removed-check: a test deleted or skipped, a check disabled or loosened
- secret: a credential, a token, or a name or e-mail address typed by hand
- bug: code that is wrong, shown by the diff or by the code it touches
- missing-test: behavior changed and no test changed with it
- criterion-not-met: a criterion is marked not met; name its id in what
- message-mismatch: the commit message says something the change does not do
- unrelated: a change the item did not ask for and the message does not explain

Do not object to style, naming or formatting. Do not ask for a different
design. Do not write code or propose a rewrite.

Write your verdict to the file named below as one JSON object with this exact schema
(do not add extra keys):
{"outcome": "pass"|"objection"|"cannot-judge",
 "criteria": [{"id": "<id>", "status": "met"|"not-met"|"undecided"}],
 "findings": [{"category": "<category>", "path": "<path>", "line": <int>, "what": "<what>", "why": "<why>"}],
 "paths": [{"path": "<path>", "read": true|false}]}
Include one entry in "criteria" for every criterion above, and one entry in "paths" for
every changed path. Pass means every criterion met, no finding, and every path read.`

// Brief builds the reviewer's brief (tillr-diff-review.md Section 6).
func Brief(in BriefInput) string {
	var b strings.Builder
	b.WriteString(reviewerInstructions)
	b.WriteString("\n\n## Files\n\n")
	fmt.Fprintf(&b, "- Diff: %s\n- Verdict file: %s\n", in.DiffPath, in.VerdictPath)
	b.WriteString("\n## Item\n\n" + strings.TrimSpace(in.ItemTitle) + "\n")
	if t := strings.TrimSpace(in.ItemText); t != "" {
		b.WriteString("\n" + t + "\n")
	}
	b.WriteString("\n## Criteria\n\n")
	if len(in.Criteria) == 0 {
		b.WriteString("This item has no criteria; judge the diff against the item's words and the findings list.\n")
	}
	for _, c := range in.Criteria {
		fmt.Fprintf(&b, "- **%s:** %s\n", c.ID, strings.TrimSpace(c.Text))
	}
	b.WriteString("\n## Commit message\n\n```text\n" + strings.TrimRight(in.CommitMessage, "\n") + "\n```\n")
	b.WriteString("\n## Checks that passed\n\n")
	if len(in.PassedChecks) == 0 {
		b.WriteString("None recorded.\n")
	}
	for _, id := range in.PassedChecks {
		fmt.Fprintf(&b, "- %s\n", id)
	}
	if len(in.Earlier) > 0 {
		b.WriteString("\n## Earlier reviews\n")
		for i, o := range in.Earlier {
			fmt.Fprintf(&b, "\n### Objection %d\n\n%s\n", i+1, strings.TrimSpace(o.Text))
			if a := strings.TrimSpace(o.Answer); a != "" {
				fmt.Fprintf(&b, "\nThe author's answer:\n\n%s\n", a)
			}
		}
	}
	if x := strings.TrimSpace(in.EvaluatorInstructions); x != "" {
		b.WriteString("\n## Workflow evaluator instructions\n\n" + x + "\n")
	}
	return b.String()
}

// Finding is the part of a diff finding the evidence key reads.
type Finding struct{ Category, Path string }

// EvidenceKey is the wording-independent key of an objection (D-DR10): the sorted
// unmet criterion ids, then the sorted (category, path) pairs. Two objections with
// equal keys are the same objection however they are worded.
func EvidenceKey(unmetCriterionIDs []string, findings []Finding) string {
	ids := append([]string(nil), unmetCriterionIDs...)
	sort.Strings(ids)
	pairs := make([]string, len(findings))
	for i, f := range findings {
		pairs[i] = f.Category + "\x1f" + f.Path
	}
	sort.Strings(pairs)
	return "criteria:" + strings.Join(ids, "\x1e") + "\nfindings:" + strings.Join(pairs, "\x1e")
}
