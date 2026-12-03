package drain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/store"
)

// The owner ruled on 2026-11-17 that a worker run's failure is not counted and does not
// park its item for the owner (audit findings F-02, F-03 and F-09). A gate refusal, a run
// that committed nothing, a fence escape and a refused landing go back to the item's
// worker, with the evidence, every time: the next run of the item is dispatched with the
// ending in its brief (ReasonReturned). What stops endless repetition is not a count but
// an identical repeat: an ending whose producer, cause and evidence key equal those of an
// earlier ending of the same item goes to the design seat with both records instead
// (repeatedEnding, readRepeatedEnding).

// ReturnedEnding is one worker run's ending as the item's next run is given it: the run,
// the step that refused it, the refusal's own words, and the gate checks that failed with
// where their output is.
type ReturnedEnding struct {
	WorkerSession *WorkerSession `json:"worker_session,omitempty"`
	RunID         string         `json:"run_id"`
	Cause         string         `json:"cause"`
	Detail        string         `json:"detail,omitempty"`
	// Checks are the gate checks that failed, for a gate refusal.
	Checks []EndingCheck `json:"checks,omitempty"`
	// Restart marks the ending of a candidate the drain discarded after its second
	// identical squash conflict: the next run is a fresh attempt from the current trunk,
	// and its brief says so instead of asking for a reconciliation (D-JL12).
	Restart bool `json:"restart,omitempty"`
	// Replan is a verify-not-done ending whose findings say the plan was wrong; its next
	// run is the plan step, not the build step.
	Replan bool `json:"replan,omitempty"`
	// ScopeEscapes are the paths a piece wrote outside its own write_scope but inside its
	// item's; the ending returns to that piece (pieceScopeReturn).
	ScopeEscapes   []string `json:"scope_escapes,omitempty"`
	ReadOnlyEscape bool     `json:"read_only_escape,omitempty"`
}

// returnedBrief is the brief's section for a run dispatched with an earlier run's ending:
// what refused it, in the refusal's own words and the failing checks' own logs, and where
// the earlier run's work is kept.
func returnedBrief(e ReturnedEnding) string {
	if e.Restart {
		return restartBrief(e)
	}
	if verifyNoVerdictReturn(&e) {
		return "\n## Previous verify run\n\n" + e.Detail + ". No finding was made against the candidate; verify the retained candidate.\n"
	}
	var b strings.Builder
	// A gate refusal's reply opens the turn, before the restated brief; an answer text that
	// already carries it (Detail, from a parked call's answer) is not repeated.
	if e.Cause == RefusalGate && !strings.Contains(e.Detail, failureHeading) {
		b.WriteString("\n" + failureSummary(e.Checks))
	}
	b.WriteString("\n## Your previous attempt\n\n")
	fmt.Fprintf(&b, "This item's previous run, %s, did not land. ", e.RunID)
	switch e.Cause {
	case RefusalGate:
		if gateBuildReturn(&e) {
			b.WriteString("The gate refused the candidate commit this run starts from. Fix the findings on this candidate commit and keep the commit clean; if they cannot be met within the plan, end with RESULT: blocked, OBSTACLE: definition, CRITERIA: plan, and EVIDENCE: plan-wrong: <reason>.")
		} else {
			b.WriteString("The gate refused its candidate.")
		}
	case RefusalVerifyNotDone:
		switch {
		case verifyBuildReturn(&e):
			b.WriteString("The workflow verifier read the candidate commit this run starts from and found the criteria below not done. Fix the findings on this candidate commit and keep the commit clean; run the command the verifier named, and show the output, before calling land again. If the findings cannot be met within the plan, end with RESULT: blocked, OBSTACLE: definition, CRITERIA: plan, and EVIDENCE: plan-wrong: <reason>.")
		case e.Replan:
			b.WriteString("The workflow verifier found criteria not done and said the plan was wrong; revise the plan to cover them.")
		case e.WorkerSession != nil:
			b.WriteString("The judge refused its candidate.")
		default:
			b.WriteString("The workflow verifier found criteria not done; revise the plan to cover them.")
		}
	case ReasonEvalFailed:
		b.WriteString("The judge refused its candidate.")
	case RefusalPlanWrong:
		b.WriteString("The build step reported that it cannot meet the verifier's findings within the plan; revise the plan so the work can be built.")
	case RefusalPlanOutput:
		if strings.Contains(e.Detail, flawCallFile) {
			b.WriteString("Its `" + flawCallFile + "` output was invalid. Write `" + flawCallFile + "` again as `{flaws: [{flaw, quote, evidence}]}` naming flaws from `config/tillr/request-flaws.json` (or omit it if no flaw applies).")
		} else {
			b.WriteString("Its `delivery` output did not parse. Write the `delivery` output again as a JSON object (not a bare string) matching one of: " + deliveryShape + ` (omit "fork" for "repo").`)
		}
	case RefusalNoOp:
		b.WriteString("It ended without committing anything, so there was no candidate to judge.")
	case RefusalFence:
		if pieceScopeReturn(&e) {
			b.WriteString("Its piece changed paths outside the piece's own write_scope, though inside the item's. This run is that piece again, from the piece's own start: do its work inside its write_scope. If it cannot be finished without the paths named below, end with RESULT: blocked, OBSTACLE: definition, CRITERIA: plan, and EVIDENCE: plan-wrong: <the paths and why the piece needs them>.")
		} else if readOnlyBoundaryReturn(&e) {
			fmt.Fprintf(&b, "Node `%s` violated its `read_only` worktree boundary; `access: read_only` forbids editing or committing in the worktree. Write outputs only under `$TILLR_OUTPUTS_DIR` or `$TILLR_SCRATCH_DIR`.", e.WorkerSession.Workflow.Stages[e.WorkerSession.NodeIndex].ID)
		} else {
			b.WriteString("Its candidate failed a boundary check before the gate. Read the specific refusal below.")
		}
	case RefusalLand:
		b.WriteString("The gate passed its candidate, but the landing was refused.")
	case RefusalDeliveryOrder:
		b.WriteString("It offered the repository candidate before the fork was delivered.")
	case RefusalReverted:
		b.WriteString("It landed, and the full suite then proved that it broke the trunk, so tillr reverted it. Your next gate runs the failing check below, and the item lands again only when it passes.")
	case RefusalLiveRun:
		b.WriteString("It landed, and the live-run check then failed against the live environment. The landing stays on the trunk: land a forward fix on the current trunk tip, and do not start the live environment locally; tillr reruns the live check on your next landing.")
	case RefusalConflict:
		if conflictBuildReturn(&e) {
			b.WriteString("Its candidate no longer applied to the trunk: the squash onto the trunk conflicted in the paths below. Reconcile the pinned candidate with the latest trunk in place on this build stage.")
		} else {
			b.WriteString("Its candidate no longer applied to the trunk: the squash onto the trunk conflicted in the paths below. Reconcile the change with the latest trunk.")
		}
	case RefusalDesignZeroOQStageMismatch:
		b.WriteString("Its candidate changed a design document that has zero unanswered question directives while its frontmatter stage or status remained open/draft/in-review. Either add an unanswered question directive or stamp status: accepted and stage: DECIDED.")
	default:
		fmt.Fprintf(&b, "It was refused at %s.", e.Cause)
	}
	b.WriteString(" This is not a count against the item: fix what is named below and finish the item's work as this brief states it.\n")
	if strings.TrimSpace(e.Detail) != "" {
		// The detail is the refusal's own words, in the order and spelling it was recorded.
		b.WriteString("\nThe refusal said:\n\n```\n" + strings.TrimSpace(e.Detail) + "\n```\n")
	}
	if len(e.Checks) > 0 {
		b.WriteString("\nFailing gate checks, with each one's output:\n\n")
		for _, c := range e.Checks {
			if c.LogRef != "" {
				fmt.Fprintf(&b, "- `%s`: %s\n", c.CheckID, c.LogRef)
			} else {
				fmt.Fprintf(&b, "- `%s`\n", c.CheckID)
			}
		}
	}
	if readOnlyBoundaryReturn(&e) {
		fmt.Fprintf(&b, "\nAny unauthorized commit from %s is pinned at `refs/tillr/runs/%s`, and any uncommitted or untracked work is kept at `%s%s` for inspection only (do not move either ref; do not edit or commit in the worktree).\n", e.RunID, e.RunID, preservedPrefix, e.RunID)
	} else {
		fmt.Fprintf(&b, "\nThe previous run's committed head, when it committed, is pinned at `refs/tillr/runs/%s`, and uncommitted work it left is kept at `%s%s`. Read them with `git show` or `git diff`, and reuse what is sound; do not move either ref. Commit your own work on this lane as usual.\n", e.RunID, preservedPrefix, e.RunID)
	}
	b.WriteString("\n" + ObstacleContract + "\n")
	return b.String()
}

// readRepeatedLiveEnding answers the design-seat routing a reopened item raises when its
// live-run failure repeats: the same producer, cause and normalized evidence key as an
// earlier ending of the item (repeatedEnding). A live failure is recorded after its run
// landed, so no examination reads it; the dispatch that would send it back to the worker
// reads it instead, and the worker is not sent the same failure twice (Landing Principle
// §6). It only reads.
func (l *Loop) readRepeatedLiveEnding(r *store.Reader, d Decision) (*secondFailure, error) {
	if d.Returned == nil || d.Returned.Cause != RefusalLiveRun {
		return nil, nil
	}
	history, err := readRunHistory(r)
	if err != nil {
		return nil, err
	}
	latest, ok := history.endings[d.Returned.RunID]
	if !ok || latest.Step != RefusalLiveRun || latest.Evidence == "" {
		return nil, nil
	}
	chain, decisions, err := readItemChain(r, history, d.ItemID)
	if err != nil {
		return nil, err
	}
	earlier := make([]chainEnding, 0, len(chain))
	for _, c := range chain {
		if c.RunID != d.Returned.RunID {
			earlier = append(earlier, c)
		}
	}
	current := d.Returned.RunID
	previous, repeated := repeatedEnding(earlier, chainEnding{RunID: current, Producer: producerOf(decisions[current]), Cause: latest.Step, Key: latest.Evidence})
	if !repeated {
		return nil, nil
	}
	text := fmt.Sprintf("%s run %s ended (refused at %s) with the same evidence as run %s, so the worker is not sent it again. Change the instruction the worker builds from — amend the item's block — or object: a design run that commits nothing names its next actor.\n\nThe live failure said:\n%s", IdenticalRepeatPrefix, current, latest.Step, previous, latest.Detail)
	return &secondFailure{itemID: d.ItemID, outcomeRun: current, current: current, text: text}, nil
}

// liveLogsBrief names the scrubbed live failure logs staged for a reopened item's worker.
func liveLogsBrief(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Live failure logs\n\nThe live check's scrubbed failure log is staged in your scratch directory; read it, then land a forward fix on the current trunk tip:\n\n")
	for _, path := range paths {
		b.WriteString("- `" + path + "`\n")
	}
	return b.String()
}

// endingEvidence reads a returned ending's evidence when its refusal is recorded, while the
// run's record directory and its lane still hold it: the failing gate checks with their
// logs' digests, and the ending's key. A gate refusal is keyed by its failing checks; a run
// that committed nothing by the uncommitted paths it left and their content; a fence
// escape and a refused landing by the refusal's own words. Evidence that cannot be read
// leaves the key built from what could be, never a guess.
func (l *Loop) endingEvidence(ctx context.Context, c Candidate, step string) ([]EndingCheck, string) {
	if c.EvidenceKey != "" && step != RefusalGate {
		return nil, c.EvidenceKey
	}
	switch step {
	case RefusalGate:
		checks := c.requiredFailures
		if len(checks) == 0 {
			checks = gateFailingChecks(RunDir(l.cfg.Root, c.RunID), c.RunID)
		}
		if c.EvidenceKey != "" {
			return checks, c.EvidenceKey
		}
		return checks, endingKey(step, checks, c.RefusalDetail, c.RunID)
	case RefusalNoOp:
		return nil, endingKey(step, nil, l.uncommittedEvidence(ctx, c.Worktree), c.RunID)
	}
	return nil, endingKey(step, nil, c.RefusalDetail, c.RunID)
}

// gateFailingChecks answers the failing checks of a run's gate verdicts, each with its log
// and the digest of that log's normalized content, sorted by check id.
func gateFailingChecks(runDir, runID string) []EndingCheck {
	return gateFailingChecksWith(runDir, runID, nil)
}

func gateFailingChecksWith(runDir, runID string, classify func(checkresult.Observation) checkresult.Result) []EndingCheck {
	if classify == nil {
		classify = classifyCheck
	}
	byID := map[string]EndingCheck{}
	for _, name := range []string{GateFastVerdictFile, "gate.verdict.json"} {
		body, err := os.ReadFile(filepath.Join(runDir, name))
		if err != nil {
			continue
		}
		var file struct {
			Payload struct {
				Checks []struct {
					CheckID       string          `json:"check_id"`
					Result        string          `json:"result"`
					LogRef        string          `json:"log_ref"`
					TestReportRef string          `json:"test_report_ref"`
					FailingTests  []AdapterTestID `json:"failing_tests"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if json.Unmarshal(body, &file) != nil {
			continue
		}
		for _, check := range file.Payload.Checks {
			if check.CheckID == "" || classify(checkresult.Observation{
				Check:  check.CheckID,
				Source: checkresult.ResultWord,
				Word:   check.Result,
			}).Outcome != checkresult.Fail {
				continue
			}
			if _, seen := byID[check.CheckID]; seen {
				continue
			}
			c := EndingCheck{CheckID: check.CheckID, LogRef: check.LogRef}
			if output, err := os.ReadFile(check.LogRef); err == nil && check.LogRef != "" {
				c.Digest = evidenceDigest(string(output), runID)
			}
			c.Failing = readTriageBlock(check.LogRef)
			if len(c.Failing) == 0 {
				c.Failing = adapterEndingCases(runDir, check.CheckID, check.TestReportRef, check.FailingTests)
			}
			byID[check.CheckID] = c
		}
	}
	checks := make([]EndingCheck, 0, len(byID))
	for _, c := range byID {
		checks = append(checks, c)
	}
	sort.Slice(checks, func(i, j int) bool { return checks[i].CheckID < checks[j].CheckID })
	return checks
}

// uncommittedEvidence is the evidence of a run that committed nothing: the uncommitted
// paths it left in its checkout and a digest of their content, so two runs that left the
// same work are one ending and a run that changed its work is another.
func (l *Loop) uncommittedEvidence(ctx context.Context, worktree string) string {
	if worktree == "" {
		return "no checkout"
	}
	paths, err := l.uncommittedPaths(ctx, worktree)
	if err != nil {
		return "paths unreadable"
	}
	sum := sha256.New()
	if diff, err := l.git(ctx, worktree, "diff", "HEAD", "--binary"); err == nil {
		sum.Write([]byte(diff))
	}
	for _, path := range paths {
		if body, err := os.ReadFile(filepath.Join(worktree, path)); err == nil {
			sum.Write([]byte(path + "\x00"))
			sum.Write(body)
		}
	}
	return fmt.Sprintf("paths: %s\ncontent: %x", strings.Join(paths, ", "), sum.Sum(nil))
}
