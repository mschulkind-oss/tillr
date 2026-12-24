package triage

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
)

// A worker run has two endings (docs/reference/tillr-judge-and-lifecycle.md, D-JL11). Its goal
// is the commit. The only other ending is an obstacle: a report that ends `RESULT: blocked`
// and names, on an `OBSTACLE: <kind>` line, one of the kinds below together with that
// kind's required fields. Each kind leads to a different action, and none of them sends the
// same worker the same brief again:
//
//   - definition: the item's own words are wrong or contradict the tree. The design seat
//     amends the block.
//   - trunk: the base is red and this item did not cause it. The named checks are replayed
//     on the base; a red replay files (or attaches to) the trunk fixer, and the item waits
//     on it.
//   - tooling: the harness or a tool is defective. A defect item is filed with the
//     evidence, and the item waits on it.
//   - seat: the task exceeds the model this run was given. The next run is a fresh run on
//     the next backend of the seat's escalation list, and past its end the design seat
//     plans or splits the item.
//   - owner: a decision only the owner can make. The design seat answers it from the
//     documents, or objects naming the owner with the question.
//   - access: credentials, a subscription, a spending limit, or a host setting outside the
//     repository is missing. The item is held for the owner in the same pass with the
//     worker's words, and no design run is dispatched.
//
// Anything else is not an ending. `RESULT: failed`, a `blocked` report with no kind or
// with a field missing, and a run that stops with neither commit nor obstacle are a
// missing output: the run goes back to its own session with what is missing, the way a
// run that committed nothing does. The identical-repeat rule (repeatedEnding) is what ends
// that, never a count. `failed` is still read in records written before the contract.

// ObstacleField is the report line naming an obstacle's kind. Its last occurrence wins.
const ObstacleField = "OBSTACLE"

// The obstacle kinds. The set is closed: a kind outside it is a missing output.
// Note: `fence` was retired on 2026-11-19 when per-item allow-lists were replaced by the global deny-list.
const (
	ObstacleAccess     = "access"
	ObstacleDefinition = "definition"
	ObstacleTrunk      = "trunk"
	ObstacleTooling    = "tooling"
	ObstacleSeat       = "seat"
	ObstacleOwner      = "owner"
)

// ObstacleRequired is each kind's required fields, in the order a brief lists them.
var ObstacleRequired = map[string][]string{
	ObstacleAccess:     {"MISSING", "EVIDENCE"},
	ObstacleDefinition: {"CRITERIA", "EVIDENCE"},
	ObstacleTrunk:      {"CHECKS", "BASE"},
	ObstacleTooling:    {"COMMAND", "EVIDENCE", "PATHS"},
	ObstacleSeat:       {"TRIED", "MISSING"},
	ObstacleOwner:      {"QUESTION"},
}

// ObstacleOptional is each kind's optional fields: a report may carry them, and omitting
// one never makes the obstacle incomplete. A definition obstacle may list the settled
// decision IDs it breaks on DECISIONS.
var ObstacleOptional = map[string][]string{
	ObstacleAccess:     {"CONDITION"},
	ObstacleDefinition: {"DECISIONS"},
}

// obstacleFields is every field name an obstacle report may carry.
var obstacleFields = func() map[string]bool {
	fields := map[string]bool{ObstacleField: true}
	for _, names := range ObstacleOptional {
		for _, name := range names {
			fields[name] = true
		}
	}
	for _, names := range ObstacleRequired {
		for _, name := range names {
			fields[name] = true
		}
	}
	return fields
}()

// Obstacle is a worker's named obstacle as its report states it: the kind and every field
// it wrote. Problem is "" when the obstacle is complete, else what is missing from it.
type Obstacle struct {
	Kind    string
	Fields  map[string]string
	Problem string
}

// Field answers one field's value, trimmed.
func (o Obstacle) Field(name string) string { return strings.TrimSpace(o.Fields[name]) }

// List answers a list field as its entries. An invalid fence request yields no paths.
func (o Obstacle) List(name string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(o.Field(name), func(r rune) bool { return r == ',' || r == '\n' || r == ' ' || r == '\t' }) {
		if part = strings.Trim(strings.TrimSpace(part), "`*-"); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ObstacleCheckID matches a valid gate check ID token in an obstacle's CHECKS field.
var ObstacleCheckID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./:-]*$`)

var (
	commandWordRe = regexp.MustCompile(`^(?:\.?/[A-Za-z0-9_./-]+|[A-Za-z0-9][A-Za-z0-9_./-]*)$`)
	envAssignRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

var proseStarters = map[string]bool{
	"a": true, "all": true, "an": true, "because": true, "broken": true,
	"check": true, "checks": true, "failed": true, "failing": true, "fails": true,
	"it": true, "no": true, "not": true, "red": true, "see": true,
	"some": true, "suite": true, "suites": true, "test": true, "tests": true,
	"that": true, "the": true, "these": true, "this": true, "those": true,
}

var proseWords = map[string]bool{
	"already": true, "and": true, "are": true, "because": true, "both": true,
	"broken": true, "cannot": true, "did": true, "does": true, "fail": true,
	"failed": true, "failing": true, "fails": true, "from": true, "has": true,
	"have": true, "in": true, "is": true, "missing": true, "not": true,
	"now": true, "on": true, "pass": true, "passed": true, "passes": true,
	"passing": true, "the": true, "was": true, "were": true, "when": true,
	"with": true,
}

// WithEvidence returns a copy of o with evidence appended to its EVIDENCE field
// when evidence is non-empty and not already present.
func (o Obstacle) WithEvidence(evidence string) Obstacle {
	evidence = strings.TrimSpace(evidence)
	if evidence == "" {
		return o
	}
	fields := make(map[string]string, len(o.Fields)+1)
	for k, v := range o.Fields {
		fields[k] = v
	}
	if existing := strings.TrimSpace(fields["EVIDENCE"]); existing == "" {
		fields["EVIDENCE"] = evidence
	} else if !strings.Contains(existing, evidence) {
		fields["EVIDENCE"] = existing + "\n" + evidence
	}
	o.Fields = fields
	return o
}

// TrunkCheckEntries splits CHECKS on commas and newlines, trimming whitespace and backticks.
func (o Obstacle) TrunkCheckEntries() []string {
	var out []string
	for _, entry := range strings.FieldsFunc(o.Field("CHECKS"), func(r rune) bool { return r == ',' || r == '\n' }) {
		item := strings.Trim(strings.TrimSpace(entry), "`")
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

// TrunkChecks reads whole entries, never individual words in an explanation. Reject
// the entire claim if any entry is not an ID; a partial claim is not what was reported.
func (o Obstacle) TrunkChecks() []string {
	entries := o.TrunkCheckEntries()
	for _, id := range entries {
		if !ObstacleCheckID.MatchString(id) {
			return nil
		}
	}
	return entries
}

// RejectedTrunkCheck names one CHECKS entry that was not accepted and the reason why.
type RejectedTrunkCheck struct {
	Entry  string
	Reason string
}

// FormatRejectedTrunkChecks formats rejected CHECKS entries for diagnostics.
func FormatRejectedTrunkChecks(rejected []RejectedTrunkCheck) string {
	if len(rejected) == 0 {
		return "no checks named"
	}
	parts := make([]string, 0, len(rejected))
	for _, r := range rejected {
		if r.Entry == "" {
			parts = append(parts, r.Reason)
			continue
		}
		parts = append(parts, fmt.Sprintf("%q: %s", r.Entry, r.Reason))
	}
	return strings.Join(parts, "; ")
}

// FormatInvalidTrunkObstacle formats the summary of an invalid trunk obstacle's CHECKS entries.
func FormatInvalidTrunkObstacle(named []string, rejected []RejectedTrunkCheck) string {
	rej := FormatRejectedTrunkChecks(rejected)
	if len(named) == 0 || len(named) == len(rejected) {
		return rej
	}
	return fmt.Sprintf("named: %s; rejected: %s", strings.Join(named, ", "), rej)
}

// LooksLikePlainCommand answers whether a CHECKS entry looks like a plain shell command rather than prose.
func LooksLikePlainCommand(entry string, knownGateChecks map[string]bool) bool {
	if strings.ContainsAny(entry, "—–“”‘’") {
		return false
	}
	fields := strings.Fields(entry)
	if len(fields) == 0 {
		return false
	}
	i := 0
	for i < len(fields) && envAssignRe.MatchString(fields[i]) {
		i++
	}
	if i >= len(fields) {
		return false
	}
	cmd := fields[i]
	if len(fields) == 1 && ObstacleCheckID.MatchString(cmd) {
		return false
	}
	if knownGateChecks[cmd] {
		return false
	}
	if !commandWordRe.MatchString(cmd) {
		return false
	}
	if proseStarters[strings.ToLower(cmd)] {
		return false
	}
	last := fields[len(fields)-1]
	if len(last) >= 2 && last[len(last)-1] == '.' && isASCIIAlpha(last[len(last)-2]) && !strings.ContainsAny(last[:len(last)-1], "/.") {
		return false
	}
	if !hasCommandFlag(fields[i+1:]) {
		for _, tok := range fields[i+1:] {
			if proseWords[strings.ToLower(tok)] {
				return false
			}
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasCommandFlag(args []string) bool {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			return true
		}
	}
	return false
}

const InvalidTrunkObstacleDetailPrefix = "The run's trunk obstacle did not name only trunk check IDs: "

// IsInvalidTrunkObstacleDetail reports whether detail is a recoverable obstacle-schema refusal.
func IsInvalidTrunkObstacleDetail(detail string) bool {
	return strings.HasPrefix(strings.TrimSpace(detail), InvalidTrunkObstacleDetailPrefix)
}

// InvalidTrunkObstacleDetail builds the worker refusal detail for an invalid trunk obstacle.
func InvalidTrunkObstacleDetail(o Obstacle, rejected ...RejectedTrunkCheck) string {
	detail := InvalidTrunkObstacleDetailPrefix + o.Field("CHECKS")
	if len(rejected) > 0 {
		detail += " (" + FormatRejectedTrunkChecks(rejected) + ")"
	}
	return detail +
		". A failing test within your own fence, including in a fork checkout, is work to continue, not a trunk check to wait on. Continue the work and commit. Use CHECKS only for exact trunk check IDs, separated by commas or newlines."
}

// fieldLine answers the field a report line opens, and the value after it. A line opens a
// field when its text before the first colon, stripped of Markdown emphasis and code marks,
// is a known field name in any case.
func fieldLine(line string) (string, string, bool) {
	name, value, ok := strings.Cut(strings.TrimSpace(line), ":")
	if !ok {
		return "", "", false
	}
	label := strings.TrimSpace(name)
	name = strings.ToUpper(strings.Trim(name, " \t*`-"))
	if !obstacleFields[name] {
		return "", "", false
	}
	if name == "PATHS" {
		// Close markup opened by the label (`**PATHS:**`), but leave the entries
		// themselves intact for validation (`a*` is not a path prefix).
		if strings.HasPrefix(label, "- ") || strings.HasPrefix(label, "* ") {
			label = strings.TrimSpace(label[2:])
		}
		for _, mark := range []string{"**", "*", "`"} {
			if strings.HasPrefix(label, mark) {
				if !strings.HasSuffix(label, mark) {
					value = strings.TrimPrefix(value, mark)
				}
				break
			}
		}
		return name, strings.TrimSpace(value), true
	}
	return name, strings.TrimSpace(strings.Trim(strings.TrimSpace(value), "*`")), true
}

// ParseObstacle reads a report's obstacle. A field's value is the rest of its line and
// every following line up to the next field, the `RESULT:` footer, or the end. A legacy
// `RESULT: trunk-broken` footer reads as the trunk kind, so its fields are what decides.
func ParseObstacle(report string) Obstacle {
	lines := make([]string, 0, strings.Count(report, "\n")+1)
	for _, raw := range strings.Split(report, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, policy.ReportFooter) {
			tail := line[len(policy.ReportFooter):]
			if at := strings.Index(tail, ObstacleField+":"); at > 0 {
				lines = append(lines, line[:len(policy.ReportFooter)+at], tail[at:])
				continue
			}
		}
		lines = append(lines, raw)
	}

	o := Obstacle{Fields: map[string]string{}}
	current := ""
	var value []string
	flush := func() {
		if current != "" {
			o.Fields[current] = strings.TrimSpace(strings.Join(value, "\n"))
		}
		current, value = "", nil
	}
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), policy.ReportFooter) {
			flush()
			continue
		}
		if name, rest, ok := fieldLine(line); ok {
			flush()
			if name == ObstacleField {
				o.Kind = strings.ToLower(rest)
				continue
			}
			current, value = name, []string{rest}
			continue
		}
		if current != "" {
			value = append(value, line)
		}
	}
	flush()
	if o.Kind == "" && policy.ReportFooterWord(report) == "trunk-broken" {
		o.Kind = ObstacleTrunk
	}
	o.Problem = o.ValidateProblem()
	return o
}

// ValidateProblem answers what makes the obstacle incomplete, or "".
func (o Obstacle) ValidateProblem() string {
	if o.Kind == "" {
		return "the report names no obstacle: a `" + ObstacleField + ": <kind>` line is missing, where the kind is one of " + strings.Join(ObstacleKinds(), ", ")
	}
	required, ok := ObstacleRequired[o.Kind]
	if !ok {
		return "`" + ObstacleField + ": " + o.Kind + "` is not an obstacle kind; the kinds are " + strings.Join(ObstacleKinds(), ", ")
	}
	var missing []string
	for _, name := range required {
		if o.Field(name) == "" {
			missing = append(missing, "`"+name+":`")
		}
	}
	if len(missing) > 0 {
		return "the " + o.Kind + " obstacle is missing " + strings.Join(missing, ", ")
	}
	if o.Kind == ObstacleTooling {
		if problem := run.ToolingObstacleCommandProblem(o.Field("COMMAND")); problem != "" {
			return problem
		}
		for _, path := range o.List("PATHS") {
			if clean := filepath.ToSlash(filepath.Clean(path)); filepath.IsAbs(path) || clean == ".." || strings.HasPrefix(clean, "../") {
				return "the " + o.Kind + " obstacle's `PATHS:` must be repository-relative, and " + path + " is not"
			}
		}
	}
	return ""
}

// SeatNeedsAttempt is what a seat obstacle from a run that changed nothing is missing. A
// seat obstacle moves the item to another model, so its evidence is the attempt itself: a
// commit or an uncommitted change in the worktree. Reading and searching the tree is how an
// attempt starts, not what it tried. Measured 2026-11-18: three Sol 6.2 runs of one item
// each named a seat obstacle after two or three read-only commands, the way the same model
// ended with `RESULT: failed` before the contract.
const SeatNeedsAttempt = "the seat obstacle names no attempt: the worktree is unchanged from the base, so there is nothing tried for another model to start from. Make the change you can, run its tests, and name a seat obstacle only when that attempt shows what this model cannot do"

// ObstacleKinds answers the closed set of kinds, sorted.
func ObstacleKinds() []string {
	kinds := make([]string, 0, len(ObstacleRequired))
	for kind := range ObstacleRequired {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

// LandingOfferFinding holds CAUSE, EVIDENCE, and WHY_NO_CHANGE from a no_change report.
type LandingOfferFinding struct {
	Cause       string
	Evidence    string
	WhyNoChange string
}

// ParseNoChangeFinding reads CAUSE:, EVIDENCE:, and WHY_NO_CHANGE: from a report before
// its RESULT: no_change footer.
func ParseNoChangeFinding(report string) (LandingOfferFinding, string) {
	fields := map[string]string{}
	current := ""
	var value []string
	flush := func() {
		if current != "" {
			fields[current] = strings.TrimSpace(strings.Join(value, "\n"))
		}
		current, value = "", nil
	}
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), policy.ReportFooter) {
			flush()
			continue
		}
		if name, rest, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			key := strings.ToUpper(strings.Trim(name, " \t*`-"))
			if key == "CAUSE" || key == "EVIDENCE" || key == "WHY_NO_CHANGE" {
				flush()
				current, value = key, []string{strings.TrimSpace(strings.Trim(strings.TrimSpace(rest), "*`"))}
				continue
			}
		}
		if current != "" {
			value = append(value, line)
		}
	}
	flush()
	f := LandingOfferFinding{Cause: fields["CAUSE"], Evidence: fields["EVIDENCE"], WhyNoChange: fields["WHY_NO_CHANGE"]}
	var missing []string
	for _, pair := range [][2]string{{"`CAUSE:`", f.Cause}, {"`EVIDENCE:`", f.Evidence}, {"`WHY_NO_CHANGE:`", f.WhyNoChange}} {
		if pair[1] == "" {
			missing = append(missing, pair[0])
		}
	}
	if len(missing) > 0 {
		return LandingOfferFinding{}, "no_change finding is missing " + strings.Join(missing, ", ")
	}
	return f, ""
}

// WorkerEndingProblem answers why a worker's report is not one of its two endings, or ""
// when it is: `RESULT: done`, or `RESULT: blocked` (or the legacy `trunk-broken`) with a
// complete obstacle. Whether a `done` run committed is the settlement's own question.
func WorkerEndingProblem(report string) string {
	switch footer := policy.ReportFooterWord(report); footer {
	case "done":
		return ""
	case "blocked", "trunk-broken":
		return ParseObstacle(report).Problem
	case "":
		return "the report has no `RESULT:` footer"
	default:
		return "`RESULT: " + footer + "` is not an ending: a run ends with its commit and `RESULT: done`, or with `RESULT: blocked` and a named obstacle"
	}
}

// MissingOutputDetail is the refusal detail a worker's run is returned with when its report
// is not one of its endings. It says what the two endings are, so the next turn of the same
// session is told what to produce rather than to try again.
func MissingOutputDetail(problem string) string {
	return "The run ended without its commit, and its report is not an obstacle: " + problem + ". " + ObstacleContract
}

// ObstacleContract is the one statement of the worker's two endings, the text every
// return to a worker carries.
const ObstacleContract = "A worker run has two endings. The goal is the commit, ending `RESULT: done`. The only other ending is `RESULT: blocked` with a line `OBSTACLE: <kind>` and that kind's fields: `definition` (CRITERIA, EVIDENCE, and optional DECISIONS: the IDs of the settled decisions it breaks, as `<id>, ...` or `<path>#<id>`) when the item's words are wrong or contradict the tree; `trunk` (CHECKS with exact trunk check IDs separated by commas or newlines, BASE) when the base is red and this change did not cause it; `tooling` (COMMAND, EVIDENCE, PATHS) when a tool or the harness is defective; `seat` (TRIED, MISSING) when an attempt you made and tested shows the task exceeds this model; `owner` (QUESTION) when only the owner can decide; `access` (MISSING, EVIDENCE) when credentials, a subscription, a spending limit, or a host setting outside the repository is missing. A merge conflict, a patch to reconcile, a failing test, a long suite and unfinished work are work to continue, not obstacles. Never run `git checkout -- .`, `git restore .`, `git reset --hard`, or `git clean` before raising an obstacle or parking: leave passing edits in the working tree (or committed on the lane branch) so the loop preserves them automatically."

// ObstacleDesignInstruction is what the design seat is told to do with a worker's
// obstacle, by kind, or "" for a report that names none.
func ObstacleDesignInstruction(o Obstacle) string {
	switch o.Kind {
	case ObstacleDefinition:
		return "The worker named a definition obstacle: the item's words are wrong or contradict the tree. Amend the item's block so it is buildable as written, or object."
	case ObstacleOwner:
		return "The worker named an owner obstacle, asking: " + o.Field("QUESTION") + " Answer it from settled documents and amend the block. If a genuine owner choice remains, amend the owning design document with a contextualized Vantage OQ-* open question and let the roadmap hold on question-open; never emit a conflict-owner or obstacle-owner hold."
	case ObstacleSeat:
		return "The worker named a seat obstacle: the task exceeds it. Tried: " + o.Field("TRIED") + " Missing: " + o.Field("MISSING") + " Write the plan the worker lacks into the block, or split the item into parts a build seat can do."
	}
	return ""
}

// DefinitionDesignRules is what the design seat is told to do with a definition obstacle on
// a filed request: answer within settled decisions, revise only a designer decision the
// request named or the repository shows wrong, and never overturn an owner ruling without
// the owner's dated words.
const DefinitionDesignRules = "Answer a tree-fact mismatch or missing detail in the design documents under docs/ within the settled decisions. " +
	"Revise a `D-*` designer decision in docs/ only when the request explicitly named that `D-*` ID for revision or repository evidence shows the row is wrong, and mark the row as the designer's. " +
	"Never alter or supersede an owner ruling (an `R-*` row, an answered `OQ-*` question, or an active decision the owner made) unless the request carries dated verbatim owner words superseding it. " +
	"When the request collides with standing rulings or needs owner design rulings, amend the owning design or author and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with explicit contextualized Vantage `OQ-*` open questions, so the roadmap holds on question-open; never emit an owner conflict hold; " +
	"otherwise commit nothing and end with `NEXT-ACTOR: build` (the request can be built within the existing decision)."

// RequestObstacleDesignInstruction is what the design seat is told to do with a worker's
// obstacle on a filed request, by kind, or "" for a report that names none. A filed
// request has no item block, and the design seat must never add one: it answers in the
// design documents under docs/, or objects.
func RequestObstacleDesignInstruction(o Obstacle, designProvenanceRule string) string {
	const noBlock = " The item is a filed request and has no item block: do not add, edit or remove a `<!-- tillr: item … -->` comment."
	provenance := " " + designProvenanceRule
	object := " Otherwise object with `" + DesignNextActorField + ": build` (the request stands as written) or `" + DesignNextActorField + ": owner` (only the owner can rule)."
	switch o.Kind {
	case ObstacleDefinition:
		return "The worker named a definition obstacle: the request's words amend or overturn a decision, or contradict the tree. Read the whole request against `config/tillr/request-flaws.json` (P6). Edit a design document under docs/ only when a design decision is missing or changes. " + DefinitionDesignRules + noBlock + provenance + " End with `amendment-statement.json` (naming any changed `design_sections`), `split-statement.json`, `NO-AMENDMENT: <reason>`, or `OBSTACLE: owner`." + object
	case ObstacleOwner:
		return "The worker named an owner obstacle, asking: " + o.Field("QUESTION") + " Resolve it from the design documents under docs/ when they settle it." + noBlock + provenance + " If a genuine owner choice remains, amend the owning design with a contextualized Vantage OQ-* open question and let the roadmap hold on question-open; never emit an owner conflict hold."
	case ObstacleSeat:
		return "The worker named a seat obstacle. Tried: " + o.Field("TRIED") + " Missing: " + o.Field("MISSING") + " Answer on the item, write the plan the worker lacks into the design documents under docs/ when a design decision is needed, or amend/split the request." + noBlock + provenance + " End with `amendment-statement.json` (naming any changed `design_sections`), `split-statement.json`, `NO-AMENDMENT: <reason>`, or `OBSTACLE: owner`." + object
	}
	return ""
}
