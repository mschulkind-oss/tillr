package reviewcheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/reviewrules"
)

// Compliance brief size bounds (bytes of embedded file content and diff) so large
// candidates stay within backend model working context windows.
const (
	ComplianceMaxTotalBytes = 128 * 1024
	ComplianceMaxFileBytes  = 64 * 1024
)

// Compliance verdict outcomes.
const (
	OutcomePass      = "pass"
	OutcomeObjection = "objection"
)

// ComplianceFile is one changed file the compliance officer reads: its whole content
// at the head and its base..head diff.
type ComplianceFile struct{ Path, Content, Diff string }

// ComplianceInput is what the loop fills into the one compliance brief.
type ComplianceInput struct {
	BaseSHA, HeadSHA string
	// Policies are every matched rulebook with the files it covers (one run, many policies).
	Policies        []reviewrules.RulebookMatch
	Files           []ComplianceFile
	VerdictPath     string
	FactCheckReport string
	RulingsRoadmap  string
}

const complianceInstructions = `You are the compliance officer for a change before it lands. You did not write
it. Nothing you do may change this worktree.

Check each file only against the policies listed for it below. Object only when
you can quote both of these, word for word:
- the rule: the text of one rule of that policy, and the heading (rule id) it sits under;
- the offending line: one line of the file's content that breaks that rule.

Do not object to anything you cannot quote a rule for. Do not object from taste,
propose a rewrite or write replacement text. Pass is the answer when nothing can be quoted.

"policy" is the bare rulebook ID exactly as it follows "Policy " in the headings below, written
without the "Policy " prefix. All JSON string values must be valid escaped JSON: a double quote
inside any value (including "line_quote") must be written as \" and a backslash as \\.

Write your verdict to the file named below as one JSON object with this exact schema
(do not add extra keys):
{"outcome": "pass"|"objection",
 "findings": [{"policy": "<policy>", "heading": "<heading>", "rule_quote": "<rule_quote>", "file": "<file>", "place": "<place>", "line_quote": "<line_quote>", "why": "<why>"}],
 "notes": ["<note>"]}
"place" is the question id or nearest heading of the offending line. "why" is one
sentence. Every finding names a policy and file listed below. An objection carries at
least one finding; a pass carries none ("findings": []). "notes" is optional.`

// ComplianceBrief builds the single multi-policy compliance-seat prompt.
func ComplianceBrief(in ComplianceInput) string {
	var b strings.Builder
	b.WriteString(complianceInstructions)
	fmt.Fprintf(&b, "\n\n## Files\n\n- Change: %s..%s\n- Verdict file: %s\n", in.BaseSHA, in.HeadSHA, in.VerdictPath)
	b.WriteString("\n## Policies\n")
	for _, m := range in.Policies {
		rb := m.Rulebook
		fmt.Fprintf(&b, "\n### Policy %s\n\n", rb.ID)
		if s := strings.TrimSpace(rb.Summary); s != "" {
			b.WriteString(s + "\n\n")
		}
		actor := rb.RepairActor
		if actor == "" {
			actor = reviewrules.DefaultRepairActor
		}
		fmt.Fprintf(&b, "Repaired by: %s\n\nApplies to:\n", actor)
		for _, f := range m.Files {
			fmt.Fprintf(&b, "- %s\n", f)
		}
		for _, r := range rb.Rules {
			fmt.Fprintf(&b, "\n#### %s\n\n%s\n", r.ID, strings.TrimSpace(r.Text))
		}
	}
	appendContextPreflight(&b, in.FactCheckReport, in.RulingsRoadmap)
	b.WriteString("\n## Changed files\n")
	remaining := ComplianceMaxTotalBytes
	for _, f := range in.Files {
		content := strings.TrimRight(f.Content, "\n")
		diff := strings.TrimRight(f.Diff, "\n")
		fileBudget := min(ComplianceMaxFileBytes, remaining)
		if fileBudget <= 0 {
			fmt.Fprintf(&b, "\n### %s\n\nContent and diff omitted: compliance brief size budget (%d bytes) reached; read %s in the worktree.\n",
				f.Path, ComplianceMaxTotalBytes, f.Path)
			continue
		}
		var contentShown, diffShown string
		var contentTrunc, diffTrunc bool
		if len(content)+len(diff) <= fileBudget {
			contentShown, diffShown = content, diff
		} else {
			diffBudget := min(len(diff), max(fileBudget/3, fileBudget-len(content)))
			diffShown, diffTrunc = truncateComplianceText(diff, diffBudget)
			contentBudget := fileBudget - len(diffShown)
			contentShown, contentTrunc = truncateComplianceText(content, contentBudget)
		}
		remaining -= len(contentShown) + len(diffShown)
		if contentTrunc {
			contentShown += fmt.Sprintf("\n... [truncated: showed %d of %d bytes; read %s in worktree]", len(contentShown), len(content), f.Path)
		}
		if diffTrunc {
			diffShown += fmt.Sprintf("\n... [truncated: showed %d of %d bytes]", len(diffShown), len(diff))
		}
		fmt.Fprintf(&b, "\n### %s\n\nContent at %s:\n\n```text\n%s\n```\n\nDiff %s..%s:\n\n```diff\n%s\n```\n",
			f.Path, in.HeadSHA, contentShown, in.BaseSHA, in.HeadSHA, diffShown)
	}
	return b.String()
}

func appendContextPreflight(b *strings.Builder, factCheckReport, rulingsRoadmap string) {
	if s := strings.TrimSpace(factCheckReport); s != "" {
		b.WriteString("\n## Fact-Check Preflight\n\n")
		b.WriteString(s)
		b.WriteByte('\n')
	}
	if s := strings.TrimSpace(rulingsRoadmap); s != "" {
		b.WriteString("\n## Rulings & Roadmap Digest (`docs:rulings-roadmap`)\n\n")
		b.WriteString(s)
		b.WriteByte('\n')
	}
	b.WriteString("\n## Targeted context expansion\n\n" +
		"If this review/compliance brief leaves a necessary Context DAG fact unresolved, use only `tillr-drain context query <node_id> [--param k=v]` to expand it. " +
		"Request the narrow node and parameters; do not fall back to broad repository, store, or log probing.\n")
}

func truncateComplianceText(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if nl := strings.LastIndexByte(s[:cut], '\n'); nl > cut/2 {
		cut = nl
	}
	return s[:cut], true
}

// ComplianceFinding is one quoted objection of a compliance verdict.
type ComplianceFinding struct {
	Policy    string `json:"policy"`
	Heading   string `json:"heading"`
	RuleQuote string `json:"rule_quote"`
	File      string `json:"file"`
	Place     string `json:"place"`
	LineQuote string `json:"line_quote"`
	Why       string `json:"why"`
}

// ComplianceVerdict is the decoded compliance verdict file.
type ComplianceVerdict struct {
	Outcome  string              `json:"outcome"`
	Findings []ComplianceFinding `json:"findings"`
	Notes    []string            `json:"notes"`
}

// ValidateCompliance decodes a verdict strictly and checks every finding's quotations:
// the rule quote must appear in the named policy's rule text under the named heading,
// and the line quote in the named file's content. Quotes compare with whitespace runs
// collapsed, so a re-wrapped line still matches.
func ValidateCompliance(raw []byte, in ComplianceInput) (ComplianceVerdict, error) {
	var v ComplianceVerdict
	if err := strictDecode(raw, &v); err != nil {
		return v, err
	}
	switch v.Outcome {
	case OutcomePass:
		if len(v.Findings) > 0 {
			return v, fmt.Errorf("outcome pass carries %d findings", len(v.Findings))
		}
		return v, nil
	case OutcomeObjection:
		if len(v.Findings) == 0 {
			return v, fmt.Errorf("outcome objection carries no finding")
		}
	default:
		return v, fmt.Errorf("outcome %q is not pass or objection", v.Outcome)
	}
	rules := map[string]map[string]string{}
	covers := map[string]map[string]bool{}
	for _, m := range in.Policies {
		rules[m.Rulebook.ID] = map[string]string{}
		for _, r := range m.Rulebook.Rules {
			rules[m.Rulebook.ID][r.ID] = r.Text
		}
		covers[m.Rulebook.ID] = map[string]bool{}
		for _, f := range m.Files {
			covers[m.Rulebook.ID][f] = true
		}
	}
	content := map[string]string{}
	for _, f := range in.Files {
		content[f.Path] = f.Content
	}
	for i, f := range v.Findings {
		at := fmt.Sprintf("finding %d", i+1)
		if _, ok := rules[f.Policy]; !ok {
			if bare, found := strings.CutPrefix(f.Policy, "Policy "); found {
				if _, ok := rules[bare]; ok {
					f.Policy = bare
					v.Findings[i].Policy = bare
				}
			}
		}
		byHeading, ok := rules[f.Policy]
		if !ok {
			return v, fmt.Errorf("%s: policy %q is not matched by this change", at, f.Policy)
		}
		text, ok := byHeading[f.Heading]
		if !ok {
			return v, fmt.Errorf("%s: heading %q is not a rule of policy %s", at, f.Heading, f.Policy)
		}
		if !covers[f.Policy][f.File] {
			return v, fmt.Errorf("%s: file %q is not covered by policy %s", at, f.File, f.Policy)
		}
		if strings.TrimSpace(f.RuleQuote) == "" || !strings.Contains(squash(text), squash(f.RuleQuote)) {
			return v, fmt.Errorf("%s: rule_quote is not word for word in policy %s under %s", at, f.Policy, f.Heading)
		}
		if strings.TrimSpace(f.LineQuote) == "" || !strings.Contains(squash(content[f.File]), squash(f.LineQuote)) {
			return v, fmt.Errorf("%s: line_quote is not word for word in %s", at, f.File)
		}
		if strings.TrimSpace(f.Place) == "" || strings.TrimSpace(f.Why) == "" {
			return v, fmt.Errorf("%s: place and why are required", at)
		}
	}
	return v, nil
}

// ComplianceKey is the repeat key of a compliance objection: the sorted, de-duplicated
// (policy, heading, file, finding location) tuples (D-DP8, D-RJ4). The location carries
// both the reported place and the exact offending line, so a new term under the same rule
// is forward progress rather than an identical repeat.
func ComplianceKey(findings []ComplianceFinding) string {
	tuples := make([]string, 0, len(findings))
	for _, f := range findings {
		tuples = append(tuples, strings.Join([]string{f.Policy, f.Heading, f.File, complianceFindingPlace(f.Place, f.LineQuote)}, "\x1f"))
	}
	return "compliance:" + joinSorted(tuples)
}

// ComplianceKeyFromObjections builds the compliance repeat key for a subset of
// compliance objections (for example, after prose-only findings are downgraded to
// advisory). Returns empty string when no objection carries a policy id.
func ComplianceKeyFromObjections(objs []Objection) string {
	tuples := make([]string, 0, len(objs))
	for _, o := range objs {
		if o.Policy == "" {
			continue
		}
		tuples = append(tuples, strings.Join([]string{o.Policy, o.Heading, o.File, complianceFindingPlace(o.Place, o.LineQuote)}, "\x1f"))
	}
	if len(tuples) == 0 {
		return ""
	}
	return "compliance:" + joinSorted(tuples)
}

// ComplianceKeyTuples decodes the (policy, heading, file, finding location) tuples encoded
// in a key produced by ComplianceKey. Non-compliance or unparseable keys return nil.
func ComplianceKeyTuples(key string) [][4]string {
	body, ok := strings.CutPrefix(key, "compliance:")
	if !ok || body == "" {
		return nil
	}
	var out [][4]string
	for _, entry := range strings.Split(body, "\x1e") {
		parts := strings.Split(entry, "\x1f")
		if len(parts) != 4 {
			continue
		}
		out = append(out, [4]string{parts[0], parts[1], parts[2], parts[3]})
	}
	return out
}

<<<<<<< ours
// ComplianceRepeats returns the (policy, heading, file, place) tuples of objs that a prior
// recorded compliance key already objected to, as sorted, de-duplicated wording-independent
// keys. A finding that moved to another place is forward progress, not an identical repeat.
// A non-empty result is an identical repeat for the owner (OQ-DR2); nothing is counted, so
// no attempt or round budget exists (OQ-PT6).
=======
// ComplianceRepeats returns the (policy, heading, file, finding location) tuples of objs
// that a prior recorded compliance key already objected to. A changed place or offending
// line names a different finding, even when it invokes the same rule in the same file. A
// non-empty result is an identical repeat for the owner (OQ-DR2); nothing is counted, so no
// attempt or round budget exists (OQ-PT6).
>>>>>>> theirs
func ComplianceRepeats(prior []string, objs []Objection) []string {
	seen := map[[4]string]bool{}
	for _, k := range prior {
		for _, t := range ComplianceKeyTuples(k) {
			seen[t] = true
		}
	}
	var hits []string
	for _, o := range objs {
<<<<<<< ours
		key := [4]string{o.Policy, o.Heading, o.File, o.Place}
=======
		key := [4]string{o.Policy, o.Heading, o.File, complianceFindingPlace(o.Place, o.LineQuote)}
>>>>>>> theirs
		if o.Policy != "" && seen[key] {
			hits = append(hits, "compliance-repeat:"+strings.Join(key[:], "\x1f"))
		}
	}
	sort.Strings(hits)
	var out []string
	for i, h := range hits {
		if i == 0 || h != hits[i-1] {
			out = append(out, h)
		}
	}
	return out
}

func strictDecode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("verdict is not the expected JSON: %w", err)
	}
	if dec.More() {
		return fmt.Errorf("verdict holds more than one JSON value")
	}
	return nil
}

func complianceFindingPlace(place, lineQuote string) string {
	if lineQuote == "" {
		return place
	}
	return place + "\x1d" + squash(lineQuote)
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func joinSorted(items []string) string {
	sorted := append([]string(nil), items...)
	sort.Strings(sorted)
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\x1e")
}
