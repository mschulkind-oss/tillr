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
type Rule struct {
	Class string
	Where string
	// Mover is human-readable display text only; HandlerKind and HandlerID name
	// the executable handler that moves the hold.
	Mover string
	// HandlerKind is the closed executable-handler class (the Handler* constants).
	HandlerKind HandlerKind
	// HandlerID is the registered live handler key (drain:*, seat:*, rung:whale or
	// rung:owner:*), or "retired" for HandlerHistory.
	HandlerID string
	// HumanPhrase is the plain-English description of this hold reason for Tier 1
	// observatory surfaces, free of internal tillr jargon.
	HumanPhrase string
}

// HandlerKind is the closed set of executable-handler classes a hold reason can bind to.
type HandlerKind string

// The closed HandlerKind values.
const (
	HandlerDrain    HandlerKind = "drain"
	HandlerWorker   HandlerKind = "worker"
	HandlerDesigner HandlerKind = "designer"
	HandlerWhale    HandlerKind = "whale"
	HandlerOwner    HandlerKind = "owner"
	HandlerHook     HandlerKind = "hook"    // pack-declared external hook executable
	HandlerHistory  HandlerKind = "history" // retired reasons; no live writer
)

// HandlerKinds lists the valid HandlerKind spellings.
var HandlerKinds = []HandlerKind{HandlerDrain, HandlerWorker, HandlerDesigner, HandlerWhale, HandlerOwner, HandlerHook, HandlerHistory}

// OwnerHandlerIDs is the closed rung:owner:* allowlist for HandlerOwner.
var OwnerHandlerIDs = []string{"rung:owner:question", "rung:owner:decision", "rung:owner:access", "rung:owner:parked"}

// HandlerRetired is the HandlerID of a HandlerHistory rule.
const HandlerRetired = "retired"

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
var Unknown = Rule{"needs a cause", "queue", "add a history rule for this recorded reason", HandlerWhale, "rung:whale", "Held for an unrecognized reason"}

// Rules maps an exact reason spelling to its rule. Entries that no drain pass writes
// any more stay, because a recorded decision that carries one is history.
var Rules = map[string]Rule{
	"words-missing":         {"needs a cause", "fence", "inspect the missing words file and authorize a retry", HandlerWhale, "rung:whale", "Task description file is missing"},
	"words-altered":         {"needs a cause", "fence", "restore the saved words unchanged and authorize a retry", HandlerWhale, "rung:whale", "Task description was altered unexpectedly"},
	"idea-no-outcome":       {"needs a cause", "fence", "add item blocks carrying from the idea and authorize a retry", HandlerDesigner, "seat:designer", "Idea has no actionable work items yet"},
	"Vantage not answering": {"needs a cause", "queue", "check Vantage availability", HandlerWhale, "rung:whale", "Design question index is not responding"},
	"node-output-missing":   {"needs a cause", "lane", "inspect the named node's output declarations and saved artifacts", HandlerWhale, "rung:whale", "A step finished without producing its expected output"},
	"report-missing":        {"needs a cause", "lane", "authorize a retry: `tillr drain retry --item <item> --run <its latest finished run>`; the builder's refusal names the missing report", HandlerWorker, "seat:worker", "Worker finished without writing its summary report"},
	"owner-only-owed":       {"needs you", "queue", "the owner", HandlerOwner, "rung:owner:decision", "Waiting on your decision"},
	"workflow-invalid":      {"needs you", "queue", "correct the named workflow file and run `tillr drain workflow check`", HandlerWhale, "rung:whale", "Workflow configuration has an error"},
	"node-failed":           {"needs you", "lane", "inspect the named node and authorize a retry", HandlerWhale, "rung:whale", "A workflow step failed"},
	// A node recorded blocked whose own report does not say blocked: emitted by
	// commandNodeHold -> unreadAnswerHold in drain/workflow_order.go. The retry keeps
	// every read-only node that passed.
	"node-answer-unread": {"needs you", "lane", "authorize a retry: `tillr drain retry --item <item> --run <its latest finished run>`; read-only nodes that passed are kept", HandlerWhale, "rung:whale", "Step result could not be read automatically"},
	"gate-stall-rerun":   {"waits on work", "gate", "same candidate reruns when fewer gates are in flight or none other are", HandlerDrain, "drain:requeueGate", "Checks stalled; waiting to rerun when capacity frees up"},
	"gate-stalled":       {"needs you", "gate", "diagnose the stalled check and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate", HandlerWhale, "rung:whale", "Verification checks stalled and need diagnosis"},
	// A gate that ran and reached no verdict judged nothing: the next pass gates the same
	// candidate again, uncounted, with no operator.
	"gate-no-verdict": {"waits on the loop", "gate", "the loop retries the same candidate/base once, then holds it until that binding changes or is explicitly re-gated", HandlerDrain, "drain:requeueGate", "Verification checks did not reach a verdict twice for the same candidate/base binding"},
	// Now only the gate STEP failing (the drain could not run the gate or read or record
	// what it answered, an Externalf from Steps.Gate), and holds recorded before 2026-11-18.
	"gate-harness-error":            {"needs you", "gate", "diagnose the gate and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate", HandlerWhale, "rung:whale", "Verification runner encountered an internal error"},
	"installed-gate-fault":          {"waits on work", "gate", "drain; file a deduplicated defect item for the installed gate fault", HandlerDrain, "drain:recoverOrFileDefect", "Installed verification tool is broken; filing a fix"},
	"land-harness-error":            {"needs you", "land", "repair what the lander refused and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate", HandlerWhale, "rung:whale", "Merge step failed with a harness error"},
	"land-record-missing":           {"needs you", "land", "repair the land program so it writes its record and lock observation, then tillr drain clear-fault; or tillr drain retry naming the held run, which supersedes its candidate", HandlerWhale, "rung:whale", "Merge completed without recording its result"},
	"candidate-lost":                {"needs you", "lane", "restore the missing commits or start fresh with tillr drain retry", HandlerWhale, "rung:whale", "Prepared commits are missing from the workspace"},
	"pack-sync-failed":              {"needs you", "lane", "supersede the candidate with tillr drain retry naming the held run, or fix the mirror regeneration error, then tillr drain clear-fault", HandlerWhale, "rung:whale", "Pack mirror sync failed"},
	"host-boundary-violation":       {"needs you", "fence", "inspect the recorded violation and clear the fault", HandlerWhale, "rung:whale", "Attempted to write outside its allowed workspace"},
	"candidate-record-mismatch":     {"needs you", "lane", "restore the recorded candidate and clear the fault; for a candidate a trunk rewrite orphaned, switch the lane to the pinned commit the detail names and clear the fault; or tillr drain retry naming the held run, which supersedes its candidate", HandlerWhale, "rung:whale", "Workspace commits do not match the recorded attempt"},
	"definition-sync-failed":        {"needs you", "queue", "correct the item's block on the trunk as the detail says; the next document sync applies it and ends the hold", HandlerWhale, "rung:whale", "Item definition in the design doc failed to sync"},
	"backend-window":                {"alarm", "backend", "drain; wait for the recorded quota reset or fail over", HandlerDrain, "drain:waitBackendWindow", "Model quota window reached; waiting for reset or failover"},
	"lane-holds-unlanded-change":    {"needs you", "lane", "land the change, or reset the lane deliberately", HandlerWhale, "rung:whale", "Workspace still holds an unmerged commit"},
	"lane-branch-held":              {"needs you", "lane", "remove the worktree holding the lane's branch, or stage a different lane id", HandlerWhale, "rung:whale", "Workspace branch is already checked out elsewhere"},
	"lane-holds-uncommitted-work":   {"needs you", "lane", "commit or remove the files, or reset the lane deliberately", HandlerWhale, "rung:whale", "Workspace has uncommitted changes"},
	"lane-run-children-live":        {"waits on work", "lane", "wait for the named processes to exit, or end them with the recorded kill command", HandlerDrain, "drain:reapLaneChildren", "Background processes from this run are still active"},
	"run-processes-live":            {"needs you", "lane", "end the surviving processes the detail lists, then tillr drain clear-fault", HandlerWhale, "rung:whale", "Processes from an earlier run are still running"},
	"preserve-failed":               {"needs you", "lane", "correct the preservation failure named in the detail", HandlerWhale, "rung:whale", "Failed to save workspace changes after the run"},
	"untracked-save-bound-exceeded": {"needs you", "lane", "inspect or remove the large untracked files in the lane, then tillr drain clear-fault", HandlerWhale, "rung:whale", "Untracked files in the workspace are too large to save"},
	"preserve-incomplete":           {"waits on work", "lane", "drain; reset or recover the incomplete staged index", HandlerDrain, "drain:recoverStaging", "Saved workspace index was incomplete; recovering"},
	"preserved-work-missing":        {"waits on work", "lane", "the whale; clear the fault with `tillr-drain clear-fault` to authorize a fresh restart from the item's base, or file a deduplicated defect item", HandlerWhale, "rung:whale", "Previously saved work is missing; recovering"},
	"predecessor-unstaged":          {"waits on work", "lane", "drain; restage predecessor run or start fresh", HandlerDrain, "drain:recoverStaging", "Prior step's workspace is not staged yet; recovering"},
	"item-definition-fault":         {"needs you", "queue", "design seat; inspect the missing item body source in the hold detail and restore or name it, then tillr drain clear-fault", HandlerDesigner, "seat:designer", "Item specification is missing or broken"},
	"stale-base":                    {"needs you", "queue", "design seat; inspect what was searched in the hold detail. For a clean lane whose HEAD holds unlanded commits, run tillr drain restage-lane; clear-fault and retry alone raise this hold again while the item base is off trunk", HandlerDesigner, "seat:designer", "Item's starting commit is out of date"},
	"decision-collision":            {"needs a cause", "loop", "fix the drain defect the fault names, then tillr drain clear-fault", HandlerWhale, "rung:whale", "Internal scheduling conflict detected"},
	// History only: Signal A now routes repeated unfixed criteria directly to design.
	"verify-triage":              {"waits on work", "queue", "design", HandlerDesigner, "seat:designer", "Needs design review after repeated verification failures"},
	"repeated-unfixed-criterion": {"waits on work", "queue", "design", HandlerDesigner, "seat:designer", "Same acceptance criterion failed repeatedly; needs design review"},
	"adapter-refused":            {"needs you", "lane", "correct what the adapter's words name, then tillr drain clear-fault", HandlerWhale, "rung:whale", "Agent runner refused to start"},
	"stage-failed":               {"waits on work", "lane", "drain; retry staging or file a deduplicated defect item", HandlerDrain, "drain:recoverOrFileDefect", "Workspace setup failed; retrying"},
	"store-read-failed":          {"waits on work", "queue", "drain; retry store read or file a deduplicated defect item", HandlerDrain, "drain:recoverOrFileDefect", "Could not read state database; retrying"},
	"settle-failed":              {"waits on work", "loop", "drain; recover settlement or file a deduplicated defect item", HandlerDrain, "drain:recoverOrFileDefect", "Failed to finalize run outcome; recovering"},
	// Every backend on the seat's list ended a session repeating one identical call (pi's
	// loop_detected): nothing automatic is left to try.
	"repeating-call":       {"waits on work", "lane", "drain; start a fresh session or file a deduplicated defect item", HandlerDrain, "drain:restartFreshOrFileDefect", "Agent got stuck repeating the same action; restarting fresh"},
	"tooling-defect":       {"waits on work", "queue", "the tooling defect item to land or close", HandlerDrain, "drain:awaitDependency", "Waiting on a tooling fix"},
	"triage-no-block":      {"waits on work", "queue", "triage on the design seat", HandlerDesigner, "seat:designer", "Waiting for alert triage to complete"},
	"conflict-design":      {"waits on work", "queue", "design", HandlerDesigner, "seat:designer", "Merge conflict requires design review"},
	"split-call-design":    {"waits on work", "queue", "design", HandlerDesigner, "seat:designer", "Item needs to be split into smaller tasks"},
	"rewrite-call-design":  {"waits on work", "queue", "design", HandlerDesigner, "seat:designer", "Item specification needs to be rewritten"},
	"filing-read":          {"waits on work", "queue", "the pre-worker filing flaw reader", HandlerDrain, "drain:dispatchFilingRead", "Checking item specification before starting work"},
	"charter-sync-failed":  {"waits on work", "queue", "drain; retry charter sync or file a deduplicated defect item", HandlerDrain, "drain:recoverOrFileDefect", "Failed to sync project charter; retrying"},
	"left-undone-design":   {"waits on work", "queue", "design", HandlerDesigner, "seat:designer", "Worker left part of the request undone; needs design review"},
	"design-under-comment": {"waits on work", "queue", "the comment item", HandlerDrain, "drain:awaitDependency", "Waiting on a related design comment item"},
	"conflict-owner":       {"needs you", "queue", "owner", HandlerOwner, "rung:owner:decision", "Waiting on your decision to resolve a conflict"},
	"workflow-size-budget": {"needs you", "queue", "owner; raise graph_policy.max_expanded_nodes in the charter or shrink the item's workflow", HandlerOwner, "rung:owner:decision", "Expanded workflow exceeds the charter's node size budget"},
	"conflict-whale":       {"waits on work", "queue", "whale", HandlerWhale, "rung:whale", "Waiting on coordinator to resolve a conflict"},
	"conflict-answered":    {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Conflict resolved; ready to resume"},
	"restaged: the earlier run's base lacked what made the item ready":              {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Restaged onto a newer base; ready to run"},
	"restarted in a fresh session: the earlier session repeated one identical call": {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Restarting in a fresh session after a stuck loop"},
	"failover: the earlier sessions repeated one identical call":                    {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Switching to backup model after a stuck loop"},
	"ready":                        {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Ready to run"},
	"blocked":                      {"waits on work", "queue", "the owner; clear the item's blocked state", HandlerOwner, "rung:owner:decision", "Marked as blocked; waiting for unblock"},
	"not-ready":                    {"needs you", "queue", "the owner", HandlerOwner, "rung:owner:parked", "Not marked ready yet"},
	"not-due":                      {"waits on the loop", "queue", "the due time to arrive", HandlerDrain, "drain:waitUntilDue", "Scheduled for a later time"},
	"run-link-missing":             {"waits on work", "lane", "drain; recover run outcome or file a deduplicated defect item", HandlerDrain, "drain:recoverOrFileDefect", "Run record is missing its completion link; recovering"},
	"boundary-scope-escape":        {"waits on work", "fence", "builder; repair the fence violation or escalate to design", HandlerWorker, "seat:worker", "Attempted to edit files outside its allowed scope"},
	"node-scope-outside-fence":     {"needs you", "fence", "correct the named node's write_scope", HandlerDesigner, "seat:designer", "Step's write scope extends outside the item's allowed files"},
	"candidate-no-op":              {"needs a cause", "lane", "inspect the run's report for why it committed nothing, then authorize a retry", HandlerWhale, "rung:whale", "Run finished without making any commits"},
	"complete-item-declined":       {"needs you", "lane", "inspect the judge report and decline reason, then authorize a retry with tillr drain retry", HandlerOwner, "rung:owner:decision", "Judge declined item completion"},
	"complete-item-fault":          {"needs a cause", "lane", "repair the fault the detail names, then authorize a retry", HandlerWhale, "rung:whale", "Failed while recording item completion"},
	"run-release-failed":           {"needs you", "lane", "repair the external resource release failure and run tillr drain retry naming the held run", HandlerWhale, "rung:whale", "Failed to release external run resources"},
	"criteria-unjudged":            {"needs a cause", "lane", "the judge seat; inspect the judge run and authorize a retry", HandlerWhale, "rung:whale", "Acceptance criteria were not evaluated"},
	"run-unjudged":                 {"needs a cause", "lane", "authorize a retry acknowledging the unjudged run: `tillr drain retry --item <item> --run <the held run>`", HandlerWhale, "rung:whale", "Run ended before its work was reviewed"},
	"judge-unreadable":             {"waits on work", "judge", "drain; re-judge or file a deduplicated defect item", HandlerDrain, "drain:rejudgeOrFileDefect", "Review output was unreadable; re-reviewing"},
	"eval-failed":                  {"waits on work", "judge", "amend the candidate against the judge's reason", HandlerWorker, "seat:worker", "Did not meet acceptance criteria; returning to worker"},
	"judge-blocked":                {"waits on work", "judge", "the recorded waiter; answer the judge's blocker", HandlerWhale, "rung:whale", "Reviewer hit a blocker and needs input"},
	"judge-defective":              {"waits on work", "judge", "the design seat; supersede the defective criterion and return the item to the queue", HandlerOwner, "rung:owner:decision", "Acceptance criterion itself appears defective"},
	"gate-failed":                  {"needs a cause", "gate", "inspect the gate verdict; the item's worker repairs the failing check", HandlerWorker, "seat:worker", "Failed verification checks; returning to worker"},
	"gate-replay":                  {"waits on the loop", "gate", "the loop's post-verdict trunk replay for the candidate to finish and record its refusal or inherited pass", HandlerDrain, "drain:settleGateReplay", "Replaying checks against main to confirm"},
	"red-cap":                      {"waits on work", "land", "the heavy runner; prove trunk or file its fixer", HandlerDrain, "drain:proveTrunkOrFileFixer", "Waiting for main branch checks to turn green"},
	"over-budget-throttle":         {"waits on work", "queue", "over-budget check speedup to land so ordinary dispatch resumes", HandlerDrain, "drain:awaitDependency", "Paused while an over-budget check speedup lands"},
	"unrelated-failure-stop":       {"waits on work", "queue", "the defect item the stop names to land so dispatch resumes", HandlerDrain, "drain:awaitDependency", "Paused while an unrelated trunk defect is fixed"},
	"land-refused":                 {"needs you", "land", "inspect the refused landing and authorize a retry", HandlerWhale, "rung:whale", "Merge to main was refused"},
	"delivery-order":               {"waits on work", "land", "the worker lands the fork before offering the repository candidate", HandlerWorker, "seat:worker", "Waiting for fork changes to land first"},
	"no-policy":                    {"needs you", "queue", "the owner", HandlerOwner, "rung:owner:decision", "No model policy configured for this work"},
	"capacity":                     {"waits on work", "queue", "the next pass", HandlerDrain, "drain:scheduleCapacity", "Waiting for an available worker slot"},
	"no-lane":                      {"waits on work", "queue", "a free lane", HandlerDrain, "drain:scheduleCapacity", "Waiting for a free workspace"},
	"agent-limit":                  {"waits on work", "queue", "a running ordinary agent to finish", HandlerDrain, "drain:scheduleCapacity", "At maximum concurrent workers"},
	"backend-capped":               {"waits on work", "queue", "a run on the capped backend to finish, or a higher cap", HandlerDrain, "drain:scheduleCapacity", "At the backend's concurrency cap"},
	"seat-capped":                  {"waits on work", "queue", "a run in the capped seat to finish, or a higher cap", HandlerDrain, "drain:scheduleCapacity", "At the seat's concurrency cap"},
	"work-capped":                  {"waits on work", "queue", "active work of the capped kind to finish, or a higher cap", HandlerDrain, "drain:scheduleCapacity", "At the work kind's concurrency cap"},
	"exclusive-busy":               {"waits on work", "queue", "running work to finish so the exclusive item can run solo", HandlerDrain, "drain:scheduleCapacity", "Waiting for active workers to finish so this can run solo"},
	"exclusive-active":             {"waits on work", "queue", "the running exclusive item to finish", HandlerDrain, "drain:scheduleCapacity", "Waiting for a solo item to finish"},
	"exclusive-waiting":            {"waits on work", "queue", "an earlier exclusive item waiting for idle capacity", HandlerDrain, "drain:scheduleCapacity", "Waiting behind an earlier solo item"},
	"worktree-bound":               {"waits on work", "queue", "a running node holding a worktree to finish", HandlerDrain, "drain:scheduleCapacity", "Waiting for another task using this worktree"},
	"waits on a desk":              {"waits on work", "desk", "a design desk to free up", HandlerDrain, "drain:scheduleCapacity", "Waiting for a design slot to open"},
	"waits on the document's desk": {"waits on work", "desk", "the document's desk to finish its current item", HandlerDrain, "drain:scheduleCapacity", "Waiting for another task editing the same design doc"},
	"no-fence":                     {"needs you", "queue", "the owner", HandlerOwner, "rung:owner:decision", "Item has no allowed file scope defined"},
	"run-lost":                     {"waits on work", "lane", "drain; recover or restart the lost run", HandlerDrain, "drain:recoverOrFileDefect", "Active run record was lost; recovering"},
	"resume-failed":                {"waits on work", "lane", "drain; start a fresh session or file a deduplicated defect item", HandlerDrain, "drain:restartFreshOrFileDefect", "Could not resume earlier session; starting fresh"},
	"session-lost":                 {"waits on work", "lane", "drain; start a fresh session or file a deduplicated defect item", HandlerDrain, "drain:restartFreshOrFileDefect", "Worker session disconnected; starting fresh"},
	"candidate-record-incomplete":  {"waits on work", "lane", "drain; rebuild candidate record or file a deduplicated defect item", HandlerDrain, "drain:recoverOrFileDefect", "Prepared change record is incomplete; recovering"},
	"run-live":                     {"waits on work", "lane", "the run from the earlier loop to finish; `tillr drain stop --end-runs` ends it", HandlerDrain, "drain:awaitPriorRun", "Waiting for an earlier run to finish"},
	"run-reprompted":               {"needs you", "lane", "save the lane's commit under a ref, end the run, and retry the item", HandlerWhale, "rung:whale", "Run was manually continued and needs cleanup before retrying"},
	"run-ending-call-failed":       {"needs you", "lane", "save the lane's commit under a ref, end the run, and retry the item", HandlerWhale, "rung:whale", "Finalizing the run failed"},
	"run-committed-not-ended":      {"needs you", "lane", "save the lane's commit under a ref, end the run, and retry the item", HandlerWhale, "rung:whale", "Worker committed changes but did not close its run"},
	"prose-criteria-count":         {"needs you", "queue", "the owner; reconcile the original criteria", HandlerOwner, "rung:owner:decision", "Acceptance criteria count changed unexpectedly; needs your review"},
	"awaits-rewrite":               {"waits on work", "queue", "the prose rewrite to land", HandlerDrain, "drain:awaitDependency", "Waiting for the item's rewrite to land"},
	"icebox":                       {"parked", "queue", "owner; move the design out of the roadmap Icebox, or close the item", HandlerOwner, "rung:owner:parked", "Parked in the roadmap Icebox"},
	"intake-source-paused":         {"parked", "queue", "the owner; change or clear dispatch_intake_sources with tillr-drain dispatch-scope --all", HandlerOwner, "rung:owner:parked", "Paused by active intake-source filter"},
	"needs-companion-plan-slice":   {"needs you", "queue", "write the companion plan (<topic>-plan.md) with ### Task <local_id>: <Title> headings, then tillr drain clear-fault or tillr drain retry", HandlerDesigner, "seat:designer", "Design needs a companion build plan before work can start"},
	"waits-on-pieces":              {"waits on work", "queue", "the design's companion-plan tasks to land or be answered", HandlerDrain, "drain:awaitDependency", "Waiting on earlier tasks in this design's build plan"},
	// History only: OQ-QM2 and OQ-QM3 were ruled by the owner on 2026-11-27.
	"awaiting-oq-qm2":           {"needs you", "queue", "owner; answer OQ-QM2 in docs/design/tillr-queue-mirrors-designs.md", HandlerOwner, "rung:owner:question", "Waiting on your answer to design question OQ-QM2"},
	"awaiting-oq-qm3":           {"needs you", "queue", "owner; answer OQ-QM3 in docs/design/tillr-queue-mirrors-designs.md", HandlerOwner, "rung:owner:question", "Waiting on your answer to design question OQ-QM3"},
	"fork-held":                 {"waits on work", "queue", "the fork lane landing the shared patch branch; the next pass", HandlerDrain, "drain:scheduleCapacity", "Waiting for another fork task on the same branch"},
	"shared-path-held":          {"waits on work", "queue", "the active lane or landing holding the shared file; the next pass", HandlerDrain, "drain:scheduleCapacity", "Waiting for another task editing the same file"},
	"failover":                  {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Switching to a backup model; ready to run"},
	"seat-degraded":             {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Running on a backup model while primary is degraded"},
	"diagnosis-ticket-held":     {"waits on work", "queue", "the item's diagnosis ticket to clear: a named change in its clearing-condition field, or its checked clearing condition (Retry-After, quota reset, lock holder) verified clear", HandlerDrain, "drain:awaitDependency", "Waiting for an active diagnosis ticket to clear"},
	"diagnosis-fleet-suspended": {"waits on work", "queue", "the tripped fingerprint's diagnosis ticket to clear; admission under that inputs_hash is suspended meanwhile", HandlerDrain, "drain:awaitDependency", "Paused while a shared failure diagnosis clears"},
	"infrastructure-repeat":     {"waits on work", "backend", "drain; wait for the recorded backend to reopen on a passing probe, then recover; a returning repeat waits for a changed-inputs probe", HandlerDrain, "drain:recoverInfrastructureRepeat", "Repeated infrastructure errors; clears automatically when the backend recovers"},
	"backend-closed":            {"alarm", "backend", "drain while a probe is owed or running; triage while triage is pending; drain; <item_id> while an open repair item tracks it; operator-session or owner with the required action or question once escalated", HandlerDrain, "drain:probeBackend", "Model backend is unavailable"},
	"backend-missing":           {"waits on work", "backend", "drain; fail over to an available backend or wait for policy", HandlerDrain, "drain:failoverBackend", "Configured model backend is missing"},
	"seat-unmapped":             {"waits on work", "backend", "drain; wait for policy mapping the named seat", HandlerDrain, "drain:waitPolicyOrEscalateWhale", "No model is assigned to this role in policy"},
	"judge-backend-unavailable": {"alarm", "judge", "drain while a probe of the closed review backend is owed or running; otherwise the projected mover of backend-closed, with the candidate's lane intact", HandlerDrain, "drain:probeBackend", "Reviewer model backend is unavailable"},
	"command-fault":             {"needs a cause", "lane", "repair the command process and authorize a retry", HandlerWhale, "rung:whale", "Command execution failed unexpectedly"},

	"judge-defective-evidence-mismatch": {"needs you", "judge", "inspect the verifier run and authorize a retry with the corrected verdict meaning", HandlerWhale, "rung:whale", "Review verdict did not match recorded evidence"},
	"judge-defective-close-refused":     {"needs you", "judge", "resolve the recorded close refusal before authorizing a retry", HandlerWhale, "rung:whale", "Reviewer refused to close the item"},

	// History only: an infrastructure failure now closes the backend, not the item.
	"run-infra-exhausted": {"waits on work", "backend", "a successful tillr-drain probe-backend or a non-infrastructure run", HandlerDrain, "drain:probeBackend", "Model backend hit repeated infrastructure errors"},
	// History only: older operator retry decisions used this reason.
	"harness-refused": {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Runner refused earlier attempt; ready to retry"},
	"operator-retry":  {"ready", "queue", "dispatch the authorized retry", HandlerDrain, "drain:dispatchReady", "Authorized for retry"},
	// A worker run's refused ending goes back to the item's worker with its evidence,
	// uncounted (the owner's ruling of 2026-11-17).
	"returned-with-evidence": {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Returned to worker with failure evidence"},
	// A landing the full suite proved broke the trunk is reverted by tillr and its item
	// goes back to its worker, whose next gate runs the failing check (OQ-GP1).
	"landing-reverted": {"ready", "queue", "the next pass returns it to its worker with the failing check", HandlerDrain, "drain:dispatchReady", "Merge was reverted after breaking main; returning to worker"},
	// A landed item whose live-run check failed is reopened on the same item and goes back
	// to its worker with the scrubbed failure log, to repair forward on the trunk.
	"live-run-failed":       {"ready", "queue", "the next pass returns it to its worker with the live failure log", HandlerDrain, "drain:dispatchReady", "Post-merge live check failed; returning to worker"},
	"retry-circuit-breaker": {"needs you", "queue", "whale; inspect the failed attempts and amend the item or authorize an explicit retry with tillr drain retry", HandlerWhale, "rung:whale", "Retry circuit breaker tripped after repeated failures or token ceiling"},
	"retry-judged":          {"needs you", "gate", "the owner", HandlerOwner, "rung:owner:decision", "Needs your approval to retry a reviewed attempt"},
	"retry-unjudged":        {"needs you", "lane", "the owner", HandlerOwner, "rung:owner:decision", "Needs your approval to retry an unreviewed attempt"},
	"question-removed":      {"needs you", "queue", "restore the removed question under the item's block and land it", HandlerWhale, "rung:whale", "Linked design question was removed from the document"},
	"question-open":         {"needs you", "queue", "question not recorded", HandlerOwner, "rung:owner:question", "Waiting on your answer to an open design question"},
	// An outside condition hold (docs/design/tillr-outside-condition-holds.md Section 4.1):
	// one condition answer, `tillr drain answer-condition`, releases every waiting item.
	"condition-wait":            {"needs you", "condition", "owner", HandlerOwner, "rung:owner:decision", "Waiting on an outside condition to be satisfied"},
	"condition-wait-probed":     {"waits on the loop", "condition", "drain", HandlerDrain, "drain:probeCondition", "Waiting on an outside condition checked automatically by a probe"},
	"condition-probe-failed":    {"needs a cause", "condition", "triage", HandlerDesigner, "seat:designer", "Condition probe failed and needs diagnosis"},
	"question-blocked":          {"needs you", "queue", "owner; answer the upstream question blocker", HandlerOwner, "rung:owner:question", "Waiting on an upstream design question"},
	"question-blocked-external": {"needs you", "queue", "owner; satisfy the external blocker and answer the question", HandlerOwner, "rung:owner:question", "Waiting on an external dependency and design question"},
	"dependency-cycle":          {"needs you", "queue", "owner; break question dependency cycle", HandlerOwner, "rung:owner:question", "Design questions have a circular dependency"},
	"dependency-target-missing": {"waits on work", "queue", "designer; fix broken reference in source document", HandlerDesigner, "seat:designer", "Design document references a missing dependency"},
	"awaiting-replan":           {"waits on work", "drain", "drain; reconcile <topic>-plan.md with newly answered question in <topic>.md", HandlerDrain, "drain:reconcileReplan", "Updating build plan after a design question was answered"},
	"questions-unknown":         {"needs a cause", "queue", "restore the Vantage index command (--questions-cmd)", HandlerWhale, "rung:whale", "Design question index is unavailable"},
	"design-doc-missing":        {"needs you", "queue", "the owner", HandlerOwner, "rung:owner:decision", "Linked design document is missing"},
	"trunk-path-dirty":          {"waits on work", "land", "commit, restore, or change your edit; the landing proceeds as soon as it no longer conflicts", HandlerWhale, "rung:whale", "Waiting because main checkout has conflicting local edits"},
	"trunk-rewritten":           {"needs you", "trunk", "restore the trunk's history", HandlerOwner, "rung:owner:decision", "Main branch history was rewritten unexpectedly"},
	"trunk-broken":              {"waits on work", "trunk", "the trunk fixer to land, or a heavy proof green past its red commit", HandlerDrain, "drain:proveTrunkOrFileFixer", "Main branch checks are red; waiting for fixer"},
	"fixer-package-busy":        {"waits on work", "queue", "the active trunk fixer on the same package or fence; the next pass", HandlerDrain, "drain:scheduleCapacity", "Waiting for an active fixer on the same package"},
	"trunk-unproved":            {"waits on work", "trunk", "the heavy runner; prove the trunk", HandlerDrain, "drain:proveTrunkOrFileFixer", "Waiting for full main branch verification"},
	"trunk-proof-pending":       {"waits on work", "trunk", "the heavy runner; wait for the trunk proof to complete", HandlerDrain, "drain:proveTrunkOrFileFixer", "Waiting for full main branch proof to complete"},
	"obstacle-access":           {"needs you", "queue", "the owner; grant the access or answer with tillr drain retry, or close the item", HandlerOwner, "rung:owner:access", "Blocked on missing external access or credentials"},
	"obstacle-owner":            {"needs you", "queue", "the owner; answer the question with tillr drain retry, or close the item", HandlerOwner, "rung:owner:decision", "Worker needs your decision to continue"},

	"blocker-landing-not-on-trunk": {"needs you", "trunk", "the owner; restore the named landing to the trunk, or map its replacement with tillr drain accept-rewrite", HandlerOwner, "rung:owner:decision", "Prerequisite landing is missing from main"},

	"obstacle-trunk":                 {"waits on work", "trunk", "returns when the named checks are green", HandlerDrain, "drain:waitTrunkGreen", "Waiting for failing main branch checks to turn green"},
	"obstacle-tooling":               {"needs you", "queue", "repair the tool or harness and retry the run", HandlerWhale, "rung:whale", "Blocked by a broken repository tool"},
	"obstacle-seat":                  {"needs you", "queue", "change seat or split the request, then retry the run", HandlerDesigner, "seat:designer", "Task exceeded worker capability; needs splitting or reassignment"},
	"obstacle-definition":            {"needs you", "queue", "refile or close the item, or retry the run", HandlerDesigner, "seat:designer", "Item specification contradicts the codebase"},
	"conflict-repair-staging-failed": {"needs you", "land", "correct the reported staging cause; the next pass retries the retained candidate", HandlerWhale, "rung:whale", "Failed to stage workspace for conflict repair"},
	"item-unstagleable":              {"needs a cause", "queue", "correct the item's staging fault the detail names; the next pass stages it", HandlerWhale, "rung:whale", "Item could not be staged into a workspace"},
	"staging-failed":                 {"needs you", "lane", "correct the reported staging cause on the named lane; then tillr drain retry or clear the lane condition", HandlerWhale, "rung:whale", "Workspace staging failed"},
	// A terminal item leaves this view, so the rule names the settlement for history reads.
	"item-already-terminal": {"moving", "lane", "the next pass settles the run without judging it", HandlerDrain, "drain:settleTerminalRun", "Item was already closed; wrapping up run"},
	// Historical decisions remain readable after a planner removes a reason.
	"fence-overlap": {"waits on work", "queue", "the item holding the overlapping fence to land", HandlerDrain, "drain:scheduleCapacity", "Waiting for another task touching the same files"},
	// The owner's ruling of 2026-11-17 removed these three: nothing is re-admitted because
	// an input changed, and a retry that names an old run no longer holds the item. A
	// pass writes none of them; a recorded decision that carries one is history.
	"inputs-changed":        {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Inputs changed; ready to run"},
	"readmission-exhausted": {"needs you", "lane", "automatic re-admission failed; run `tillr drain retry` after diagnosis", HandlerWhale, "rung:whale", "Automatic retry limit reached"},
	"retry-stale":           {"needs you", "lane", "the owner", HandlerOwner, "rung:owner:decision", "Retry refers to an outdated run"},
	// A conflict now returns to its producer through policy row 11, so an item parked under
	// this reason is history and is returned at the next pass.
	"conflict-fix":                 {"ready", "land", "the next pass", HandlerDrain, "drain:dispatchConflictFix", "Merge conflict returned to worker"},
	"conflict-exhausted":           {"ready", "queue", "the next pass", HandlerDrain, "drain:dispatchReady", "Conflict resolution attempts exhausted; ready to retry"},
	"held behind milestone cutoff": {"parked", "queue", "the owner; clear or advance the milestone cutoff with tillr-drain cutoff --clear", HandlerOwner, "rung:owner:parked", "Held behind the milestone cutoff"},
	"live-proof-owed":              {"waits on work", "live", "the live runner or owner to record the owed live-run proof on the blocker", HandlerWorker, "seat:live-runner", "Waiting for live verification on a prerequisite"},
	"upstream-live-failed":         {"waits on work", "land", "reopened blocker to land its fix and pass live proof", HandlerDrain, "drain:awaitDependency", "Waiting for a prerequisite to fix its live check failure"},
}

// resolve is the one prefix and key lookup behind For and BaseReason. It returns the
// canonical Rules key a recorded reason belongs to, and false for a reason no rule claims.
// Drain appends detail to a few reasons ("node-failed: <node>"), so a declared prefix
// resolves to its base row; a staging lane names itself in the detail and keeps the base row.
func resolve(reason string) (string, bool) {
	if strings.HasPrefix(reason, "held behind milestone cutoff ") {
		return "held behind milestone cutoff", true
	}
	if strings.HasPrefix(reason, "workflow-invalid: ") {
		return "workflow-invalid", true
	}
	for _, named := range []string{"node-failed", "run-link-missing", "node-answer-unread", "node-scope-outside-fence", "boundary-scope-escape", "prose-criteria-count", "backend-missing", "seat-unmapped", "icebox", "intake-source-paused", "retry-circuit-breaker", "run-lost", "resume-failed", "session-lost", "candidate-record-incomplete", "adapter-refused", "workflow-size-budget", "condition-wait", "condition-wait-probed", "condition-probe-failed"} {
		if strings.HasPrefix(reason, named+": ") {
			return named, true
		}
	}
	if lane, ok := strings.CutPrefix(reason, "staging-failed: "); ok && lane != "" {
		return "staging-failed", true
	}
	if _, ok := Rules[reason]; ok {
		return reason, true
	}
	for _, prefix := range []string{"trunk-rewritten: ", "blocker-landing-not-on-trunk: ", "red-cap: ", "trunk-path-dirty: ", "inputs-changed: ", "seat-degraded: seat ", "staging-failed: "} {
		if strings.HasPrefix(reason, prefix) {
			return baseOf(prefix), true
		}
	}
	return "", false
}

// For resolves a recorded reason to its rule. Drain appends detail to a few reasons
// ("node-failed: <node>"), so a declared prefix resolves to its base row; any other
// unrecognized reason is Unknown, never guessed.
func For(reason string) Rule {
	key, ok := resolve(reason)
	if !ok {
		return Unknown
	}
	rule := Rules[key]
	if lane, named := strings.CutPrefix(reason, "staging-failed: "); named && key == "staging-failed" && lane != "" {
		rule.Mover = "correct the reported staging cause on " + lane + "; then tillr drain retry or clear the lane condition"
	}
	return rule
}

// BaseReason maps a recorded reason, detail included, to the exact Rules key it resolves
// to through the same lookup as For. An unrecognized non-empty reason is returned trimmed,
// and an empty or blank reason is "".
func BaseReason(reason string) string {
	if key, ok := resolve(reason); ok {
		return key
	}
	return strings.TrimSpace(reason)
}

func baseOf(prefix string) string {
	if i := strings.Index(prefix, ":"); i >= 0 {
		return prefix[:i]
	}
	return prefix
}
