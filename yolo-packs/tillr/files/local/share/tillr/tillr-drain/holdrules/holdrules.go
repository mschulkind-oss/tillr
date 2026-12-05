// Architecture and invariants: docs/reference/observatory-redesign.md
//
// Package holdrules is the one table of how a recorded hold reason is shown: its
// class, where it sits, and what moves it. It is a leaf package (no store, no
// writer DDL) so the read-only view can import it, and the drain package's own
// tests require a row for every exported Reason constant, so a reason cannot
// land without its display rule.
//
// Adding a hold reason: declare the Reason constant in the drain package, then add
// its row to Rules here. TestEveryReasonConstantHasAHoldRule fails until you do.
package holdrules

import (
	"sort"
	"strings"
)

// Rule is how one reason is displayed: Class is one of "alarm", "needs you",
// "parked", "waits on work", "needs a cause", "ready", "moving" or "waits on the loop";
// Where is the stage; Mover is what clears it.
type Rule struct{ Class, Where, Mover string }

// IsOperatorMover reports whether a hold rule's mover names the operator.
func IsOperatorMover(mover string) bool {
	m := strings.ToLower(strings.TrimSpace(mover))
	for _, p := range []string{"the operator", "operator"} {
		if rest, ok := strings.CutPrefix(m, p); ok && (rest == "" || !isWordByte(rest[0])) {
			return true
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-'
}

// ReservedDecisions names, for each reason whose mover is the operator, the decision
// the rulebook reserves to the operator (D-UD7). A reason moved by the operator with
// no entry here fails the table tests; a reason moved by anyone else needs none.
var ReservedDecisions = map[string]string{}

// ReservedDecisionProblems lists every operator-moved row of rules that declares no
// reserved decision in reserved. Both the table test here and the drain package's
// reason test read the same check.
func ReservedDecisionProblems(rules map[string]Rule, reserved map[string]string) []string {
	var problems []string
	for reason, rule := range rules {
		if IsOperatorMover(rule.Mover) && strings.TrimSpace(reserved[reason]) == "" {
			problems = append(problems, reason+": mover "+rule.Mover+" is the operator but no decision is reserved (D-UD7)")
		}
	}
	sort.Strings(problems)
	return problems
}

// Classes lists the valid Rule.Class spellings.
var Classes = []string{"alarm", "needs you", "parked", "waits on work", "needs a cause", "ready", "moving", "waits on the loop"}

// Unknown is the rule for a recorded reason with no row.
var Unknown = Rule{"needs a cause", "queue", "add a history rule for this recorded reason"}

// Rules maps an exact reason spelling to its rule. Entries that no drain pass writes
// any more stay, because a recorded decision that carries one is history.
var Rules = map[string]Rule{
	"words-missing":         {"needs a cause", "fence", "inspect the missing words file and authorize a retry"},
	"words-altered":         {"needs a cause", "fence", "restore the saved words unchanged and authorize a retry"},
	"idea-no-outcome":       {"needs a cause", "fence", "add item blocks carrying from the idea and authorize a retry"},
	"Vantage not answering": {"needs a cause", "queue", "check Vantage availability"},
	"node-output-missing":   {"needs a cause", "lane", "inspect the named node's output declarations and saved artifacts"},
	"report-missing":        {"needs a cause", "lane", "the run returns to its builder with a refusal naming the missing report"},
	"owner-only-owed":       {"needs you", "queue", "the owner"},
	"workflow-invalid":      {"needs you", "queue", "correct the named workflow file and run `tillr drain workflow check`"},
	"node-failed":           {"needs you", "lane", "inspect the named node and authorize a retry"},
	// A node recorded blocked whose own report does not say blocked: a misread answer
	// left by a loop built before footers were read through Markdown emphasis. No
	// settlement writes it now; the retry keeps every read-only node that passed.
	"node-answer-unread": {"needs you", "lane", "authorize a retry: `tillr drain retry --item <item> --run <its latest finished run>`; read-only nodes that passed are kept"},
	"gate-stall-rerun":   {"waits on work", "gate", "same candidate reruns when fewer gates are in flight or none other are"},
	"gate-stalled":       {"needs you", "gate", "diagnose the stalled check and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate"},
	// A gate that ran and reached no verdict judged nothing: the next pass gates the same
	// candidate again, uncounted, with no operator.
	"gate-no-verdict": {"waits on the loop", "gate", "the loop gates the same candidate again when a lane is available"},
	// Now only the gate STEP failing (the drain could not run the gate or read or record
	// what it answered, an Externalf from Steps.Gate), and holds recorded before 2026-11-18.
	"gate-harness-error":            {"needs you", "gate", "diagnose the gate and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate"},
	"installed-gate-fault":          {"waits on work", "gate", "drain; file a deduplicated defect item for the installed gate fault"},
	"land-harness-error":            {"needs you", "land", "repair what the lander refused and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate"},
	"land-record-missing":           {"needs you", "land", "repair the land program so it writes its record and lock observation, then tillr drain clear-fault; or tillr drain retry naming the held run, which supersedes its candidate"},
	"candidate-lost":                {"needs you", "lane", "restore the missing commits or start fresh with tillr drain retry"},
	"pack-sync-failed":              {"needs you", "lane", "supersede the candidate with tillr drain retry naming the held run, or fix the mirror regeneration error, then tillr drain clear-fault"},
	"host-boundary-violation":       {"needs you", "fence", "inspect the recorded violation and clear the fault"},
	"candidate-record-mismatch":     {"needs you", "lane", "restore the recorded candidate and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate"},
	"definition-sync-failed":        {"needs you", "queue", "correct the item's block on the trunk as the detail says; the next document sync applies it and ends the hold"},
	"backend-window":                {"alarm", "backend", "drain; wait for the recorded quota reset or fail over"},
	"lane-holds-unlanded-change":    {"needs you", "lane", "land the change, or reset the lane deliberately"},
	"lane-branch-held":              {"needs you", "lane", "remove the worktree holding the lane's branch, or stage a different lane id"},
	"lane-holds-uncommitted-work":   {"needs you", "lane", "commit or remove the files, or reset the lane deliberately"},
	"lane-run-children-live":        {"waits on work", "lane", "wait for the named processes to exit, or end them with the recorded kill command"},
	"run-processes-live":            {"needs you", "lane", "end the surviving processes the detail lists, then tillr drain clear-fault"},
	"preserve-failed":               {"needs you", "lane", "correct the preservation failure named in the detail"},
	"untracked-save-bound-exceeded": {"needs you", "lane", "inspect or remove the large untracked files in the lane, then tillr drain clear-fault"},
	"preserve-incomplete":           {"waits on work", "lane", "drain; reset or recover the incomplete staged index"},
	"preserved-work-missing":        {"waits on work", "lane", "drain; restart from the item's base or file a deduplicated defect item"},
	"predecessor-unstaged":          {"waits on work", "lane", "drain; restage predecessor run or start fresh"},
	"item-definition-fault":         {"needs you", "queue", "design seat; inspect the missing item body source in the hold detail and restore or name it, then tillr drain clear-fault"},
	"stale-base":                    {"needs you", "queue", "design seat; inspect what was searched in the hold detail and update the item's base or landing, then tillr drain clear-fault"},
	"decision-collision":            {"needs a cause", "loop", "fix the drain defect the fault names, then tillr drain clear-fault"},
	// History only: Signal A now routes repeated unfixed criteria directly to design.
	"verify-triage":              {"waits on work", "queue", "design"},
	"repeated-unfixed-criterion": {"waits on work", "queue", "design"},
	"adapter-refused":            {"needs you", "lane", "correct what the adapter's words name, then tillr drain clear-fault"},
	"stage-failed":               {"waits on work", "lane", "drain; retry staging or file a deduplicated defect item"},
	"store-read-failed":          {"waits on work", "queue", "drain; retry store read or file a deduplicated defect item"},
	"settle-failed":              {"waits on work", "loop", "drain; recover settlement or file a deduplicated defect item"},
	// Every backend on the seat's list ended a session repeating one identical call (pi's
	// loop_detected): nothing automatic is left to try.
	"repeating-call":       {"waits on work", "lane", "drain; start a fresh session or file a deduplicated defect item"},
	"tooling-defect":       {"waits on work", "queue", "the tooling defect item to land or close"},
	"triage-no-block":      {"waits on work", "queue", "triage on the design seat"},
	"conflict-design":      {"waits on work", "queue", "design"},
	"split-call-design":    {"waits on work", "queue", "design"},
	"rewrite-call-design":  {"waits on work", "queue", "design"},
	"filing-read":          {"waits on work", "queue", "the pre-worker filing flaw reader"},
	"charter-sync-failed":  {"waits on work", "queue", "drain; retry charter sync or file a deduplicated defect item"},
	"left-undone-design":   {"waits on work", "queue", "design"},
	"design-under-comment": {"waits on work", "queue", "the comment item"},
	"conflict-owner":       {"needs you", "queue", "owner"},
	"conflict-whale":       {"waits on work", "queue", "whale"},
	"conflict-answered":    {"ready", "queue", "the next pass"},
	"restaged: the earlier run's base lacked what made the item ready":              {"ready", "queue", "the next pass"},
	"restarted in a fresh session: the earlier session repeated one identical call": {"ready", "queue", "the next pass"},
	"failover: the earlier sessions repeated one identical call":                    {"ready", "queue", "the next pass"},
	"ready":                        {"ready", "queue", "the next pass"},
	"blocked":                      {"waits on work", "queue", "the owner; clear the item's blocked state"},
	"not-ready":                    {"needs you", "queue", "the owner"},
	"not-due":                      {"waits on the loop", "queue", "the due time to arrive"},
	"run-link-missing":             {"waits on work", "lane", "drain; recover run outcome or file a deduplicated defect item"},
	"boundary-scope-escape":        {"waits on work", "fence", "builder; repair the fence violation or escalate to design"},
	"node-scope-outside-fence":     {"needs you", "fence", "correct the named node's write_scope"},
	"candidate-no-op":              {"needs a cause", "lane", "inspect the run's report for why it committed nothing, then authorize a retry"},
	"complete-item-fault":          {"needs a cause", "lane", "repair the fault the detail names, then authorize a retry"},
	"run-release-failed":           {"needs you", "lane", "repair the external resource release failure and run tillr drain retry naming the held run"},
	"criteria-unjudged":            {"needs a cause", "lane", "the judge seat; inspect the judge run and authorize a retry"},
	"run-unjudged":                 {"needs a cause", "lane", "authorize a retry acknowledging the unjudged run: `tillr drain retry --item <item> --run <the held run>`"},
	"judge-unreadable":             {"waits on work", "judge", "drain; re-judge or file a deduplicated defect item"},
	"eval-failed":                  {"waits on work", "judge", "amend the candidate against the judge's reason"},
	"judge-blocked":                {"waits on work", "judge", "the recorded waiter; answer the judge's blocker"},
	"judge-defective":              {"waits on work", "judge", "the design seat; supersede the defective criterion and return the item to the queue"},
	"gate-failed":                  {"needs a cause", "gate", "inspect the gate verdict; the item's worker repairs the failing check"},
	"gate-replay":                  {"waits on the loop", "gate", "the loop's post-verdict trunk replay for the candidate to finish and record its refusal or inherited pass"},
	"red-cap":                      {"waits on work", "land", "the heavy runner; prove trunk or file its fixer"},
	"over-budget-throttle":         {"waits on work", "queue", "over-budget check speedup to land so ordinary dispatch resumes"},
	"unrelated-failure-stop":       {"waits on work", "queue", "the defect item the stop names to land so dispatch resumes"},
	"release-mode":                 {"waits on work", "queue", "release mode stabilization; wait for the heavy gate to turn green or disable release mode"},
	"land-refused":                 {"needs you", "land", "inspect the refused landing and authorize a retry"},
	"delivery-order":               {"waits on work", "land", "the worker lands the fork before offering the repository candidate"},
	"no-policy":                    {"needs you", "queue", "the owner"},
	"capacity":                     {"waits on work", "queue", "the next pass"},
	"no-lane":                      {"waits on work", "queue", "a free lane"},
	"agent-limit":                  {"waits on work", "queue", "a running ordinary agent to finish"},
	"exclusive-busy":               {"waits on work", "queue", "running work to finish so the exclusive item can run solo"},
	"exclusive-active":             {"waits on work", "queue", "the running exclusive item to finish"},
	"exclusive-waiting":            {"waits on work", "queue", "an earlier exclusive item waiting for idle capacity"},
	"worktree-bound":               {"waits on work", "queue", "a running node holding a worktree to finish"},
	"waits on a desk":              {"waits on work", "desk", "a design desk to free up"},
	"waits on the document's desk": {"waits on work", "desk", "the document's desk to finish its current item"},
	"no-fence":                     {"needs you", "queue", "the owner"},
	"run-lost":                     {"waits on work", "lane", "drain; recover or restart the lost run"},
	"resume-failed":                {"waits on work", "lane", "drain; start a fresh session or file a deduplicated defect item"},
	"session-lost":                 {"waits on work", "lane", "drain; start a fresh session or file a deduplicated defect item"},
	"candidate-record-incomplete":  {"waits on work", "lane", "drain; rebuild candidate record or file a deduplicated defect item"},
	"run-live":                     {"waits on work", "lane", "the run from the earlier loop to finish; `tillr drain stop --end-runs` ends it"},
	"run-reprompted":               {"needs you", "lane", "save the lane's commit under a ref, end the run, and retry the item"},
	"run-ending-call-failed":       {"needs you", "lane", "save the lane's commit under a ref, end the run, and retry the item"},
	"run-committed-not-ended":      {"needs you", "lane", "save the lane's commit under a ref, end the run, and retry the item"},
	"prose-criteria-count":         {"needs you", "queue", "the owner; reconcile the original criteria"},
	"awaits-rewrite":               {"waits on work", "queue", "the prose rewrite to land"},
	"icebox":                       {"parked", "queue", "owner; move the design out of the roadmap Icebox, or close the item"},
	"needs-companion-plan-slice":   {"needs you", "queue", "write the companion plan (<topic>-plan.md) with ### Task <local_id>: <Title> headings, then tillr drain clear-fault or tillr drain retry"},
	"waits-on-pieces":              {"waits on work", "queue", "the design's companion-plan tasks to land or be answered"},
	// History only: OQ-QM2 and OQ-QM3 were ruled by the owner on 2026-11-27.
	"awaiting-oq-qm2":           {"needs you", "queue", "owner; answer OQ-QM2 in docs/design/tillr-queue-mirrors-designs.md"},
	"awaiting-oq-qm3":           {"needs you", "queue", "owner; answer OQ-QM3 in docs/design/tillr-queue-mirrors-designs.md"},
	"fork-held":                 {"waits on work", "queue", "the fork lane landing the shared patch branch; the next pass"},
	"shared-path-held":          {"waits on work", "queue", "the active lane or landing holding the shared file; the next pass"},
	"failover":                  {"ready", "queue", "the next pass"},
	"seat-degraded":             {"ready", "queue", "the next pass"},
	"diagnosis-ticket-held":     {"waits on work", "queue", "the item's diagnosis ticket to clear: a named change in its clearing-condition field, or its checked clearing condition (Retry-After, quota reset, lock holder) verified clear"},
	"diagnosis-fleet-suspended": {"waits on work", "queue", "the tripped fingerprint's diagnosis ticket to clear; admission under that inputs_hash is suspended meanwhile"},
	"infrastructure-repeat":     {"waits on work", "backend", "drain; fail over backend or file a deduplicated defect item"},
	"backend-closed":            {"alarm", "backend", "drain while a probe is owed or running; triage while triage is pending; drain; <item_id> while an open repair item tracks it; operator-session or owner with the required action or question once escalated"},
	"backend-missing":           {"waits on work", "backend", "drain; fail over to an available backend or wait for policy"},
	"seat-unmapped":             {"waits on work", "backend", "drain; wait for policy mapping the named seat"},
	"judge-backend-unavailable": {"alarm", "judge", "drain while a probe of the closed review backend is owed or running; otherwise the projected mover of backend-closed, with the candidate's lane intact"},
	"command-fault":             {"needs a cause", "lane", "repair the command process and authorize a retry"},

	"judge-defective-evidence-mismatch": {"needs you", "judge", "inspect the verifier run and authorize a retry with the corrected verdict meaning"},
	"judge-defective-close-refused":     {"needs you", "judge", "resolve the recorded close refusal before authorizing a retry"},

	// History only: an infrastructure failure now closes the backend, not the item.
	"run-infra-exhausted": {"waits on work", "backend", "a successful tillr-drain probe-backend or a non-infrastructure run"},
	// History only: older operator retry decisions used this reason.
	"harness-refused": {"ready", "queue", "the next pass"},
	"operator-retry":  {"ready", "queue", "dispatch the authorized retry"},
	// A worker run's refused ending goes back to the item's worker with its evidence,
	// uncounted (the owner's ruling of 2026-11-17).
	"returned-with-evidence": {"ready", "queue", "the next pass"},
	// A landing the full suite proved broke the trunk is reverted by tillr and its item
	// goes back to its worker, whose next gate runs the failing check (OQ-GP1).
	"landing-reverted": {"ready", "queue", "the next pass returns it to its worker with the failing check"},
	// A landed item whose live-run check failed is reopened on the same item and goes back
	// to its worker with the scrubbed failure log, to repair forward on the trunk.
	"live-run-failed":           {"ready", "queue", "the next pass returns it to its worker with the live failure log"},
	"retry-judged":              {"needs you", "gate", "the owner"},
	"retry-unjudged":            {"needs you", "lane", "the owner"},
	"question-removed":          {"needs you", "queue", "restore the removed question under the item's block and land it"},
	"question-open":             {"needs you", "queue", "question not recorded"},
	"question-blocked":          {"needs you", "queue", "owner; answer the upstream question blocker"},
	"question-blocked-external": {"needs you", "queue", "owner; satisfy the external blocker and answer the question"},
	"dependency-cycle":          {"needs you", "queue", "owner; break question dependency cycle"},
	"dependency-target-missing": {"waits on work", "queue", "designer; fix broken reference in source document"},
	"awaiting-replan":           {"waits on work", "drain", "drain; reconcile <topic>-plan.md with newly answered question in <topic>.md"},
	"questions-unknown":         {"needs a cause", "queue", "restore the Vantage index command (--questions-cmd)"},
	"design-doc-missing":        {"needs you", "queue", "the owner"},
	"trunk-path-dirty":          {"waits on work", "land", "commit, restore, or change your edit; the landing proceeds as soon as it no longer conflicts"},
	"trunk-rewritten":           {"needs you", "trunk", "restore the trunk's history"},
	"trunk-broken":              {"waits on work", "trunk", "the trunk fixer to land, or a heavy proof green past its red commit"},
	"fixer-package-busy":        {"waits on work", "queue", "the active trunk fixer on the same package or fence; the next pass"},
	"trunk-unproved":            {"waits on work", "trunk", "the heavy runner; prove the trunk"},
	"obstacle-access":           {"needs you", "queue", "the owner; grant the access or answer with tillr drain retry, or close the item"},
	"obstacle-owner":            {"needs you", "queue", "the owner; answer the question with tillr drain retry, or close the item"},

	"blocker-landing-not-on-trunk": {"needs you", "trunk", "the owner; restore the named landing to the trunk, or map its replacement with tillr drain accept-rewrite"},

	"obstacle-trunk":                 {"waits on work", "trunk", "returns when the named checks are green"},
	"obstacle-tooling":               {"needs you", "queue", "repair the tool or harness and retry the run"},
	"obstacle-seat":                  {"needs you", "queue", "change seat or split the request, then retry the run"},
	"obstacle-definition":            {"needs you", "queue", "refile or close the item, or retry the run"},
	"conflict-repair-staging-failed": {"needs you", "land", "correct the reported staging cause; the next pass retries the retained candidate"},
	"item-unstagleable":              {"needs a cause", "queue", "correct the item's staging fault the detail names; the next pass stages it"},
	"staging-failed":                 {"needs you", "lane", "correct the reported staging cause on the named lane; then tillr drain retry or clear the lane condition"},
	// A terminal item leaves this view, so the rule names the settlement for history reads.
	"item-already-terminal": {"moving", "lane", "the next pass settles the run without judging it"},
	// Historical decisions remain readable after a planner removes a reason.
	"fence-overlap": {"waits on work", "queue", "the item holding the overlapping fence to land"},
	// The owner's ruling of 2026-11-17 removed these three: nothing is re-admitted because
	// an input changed, and a retry that names an old run no longer holds the item. A
	// pass writes none of them; a recorded decision that carries one is history.
	"inputs-changed":        {"ready", "queue", "the next pass"},
	"readmission-exhausted": {"needs you", "lane", "automatic re-admission failed; run `tillr drain retry` after diagnosis"},
	"retry-stale":           {"needs you", "lane", "the owner"},
	// A conflict now returns to its producer through policy row 11, so an item parked under
	// this reason is history and is returned at the next pass.
	"conflict-fix":               {"ready", "land", "the next pass"},
	"conflict-exhausted":         {"ready", "queue", "the next pass"},
	"pi-extensions-build-failed": {"waits on work", "roll", "the next extension or patch-branch landing, or tillr-run pi-build-agent-dir"},
	"held behind release cutoff": {"parked", "queue", "the owner; clear or advance the release cutoff with tillr-drain release-mode --clear-cutoff"},
	"live-proof-owed":            {"waits on work", "live", "the live runner or owner to record the owed live-run proof on the blocker"},
	"upstream-live-failed":       {"waits on work", "land", "reopened blocker to land its fix and pass live proof"},
}

// For resolves a recorded reason to its rule. Drain appends detail to a few reasons
// ("node-failed: <node>"), so a declared prefix resolves to its base row; any other
// unrecognized reason is Unknown, never guessed.
func For(reason string) Rule {
	if strings.HasPrefix(reason, "held behind release cutoff ") {
		return Rules["held behind release cutoff"]
	}
	if strings.HasPrefix(reason, "workflow-invalid: ") {
		return Rules["workflow-invalid"]
	}
	for _, named := range []string{"node-failed", "run-link-missing", "node-answer-unread", "node-scope-outside-fence", "boundary-scope-escape", "prose-criteria-count", "backend-missing", "seat-unmapped", "icebox", "run-lost", "resume-failed", "session-lost", "candidate-record-incomplete", "adapter-refused"} {
		if strings.HasPrefix(reason, named+": ") {
			return Rules[named]
		}
	}
	if lane, ok := strings.CutPrefix(reason, "staging-failed: "); ok && lane != "" {
		r := Rules["staging-failed"]
		r.Mover = "correct the reported staging cause on " + lane + "; then tillr drain retry or clear the lane condition"
		return r
	}
	if rule, ok := Rules[reason]; ok {
		return rule
	}
	for _, prefix := range []string{"trunk-rewritten: ", "blocker-landing-not-on-trunk: ", "red-cap: ", "trunk-path-dirty: ", "inputs-changed: ", "seat-degraded: seat ", "staging-failed: "} {
		if strings.HasPrefix(reason, prefix) {
			return Rules[baseOf(prefix)]
		}
	}
	return Unknown
}

func baseOf(prefix string) string {
	if i := strings.Index(prefix, ":"); i >= 0 {
		return prefix[:i]
	}
	return prefix
}
