---
name: recovery-plan
description: Use when a degraded or stalled system needs several streams of repair, or when resuming, measuring or replanning that recovery across session interruptions.
---

# Recovery Plan

A **Recovery Plan** is a temporary, versioned record of how to restore a measurable outcome. A fresh coordinator must be able to tell what failed, which remedies changed the result and which batch can safely run next, without the previous conversation.

Open one when a system stops delivering reliably and several repairs or investigations must move together. Use one tracked path, normally `docs/tasks/recovery-plan.md`, for the whole recovery. Keep it through failed attempts. A single reproducible bug with a known fix usually needs only a regression test and a task.

| If the question is... | Use |
| --- | --- |
| What behavior should we adopt? | `design-doc` for the decision. Block only the affected repair while it is open. |
| How do we build an accepted design? | `implementation-plan` for the build handoff. A Recovery Plan can invalidate a proposed remedy after measurement. |
| How do we bring a divergent codebase back to a target architecture? | `architecture-realignment` for the target and migration. Keep immediate recovery scoped to the failed outcome. |
| How does the shipped system work? | `system-doc` for the durable reference after verification. |

## Coordinator & Subagent Operating Pattern

1. **Keep the coordinator thin.** It routes work, checks authority, serializes landings and enforces stop rules. After compaction or interruption, never diagnose or plan inline. Read the tracked plan, reconcile running assignments and pause new dispatch until a cold investigator confirms the next step.
2. **Always spawn a cold investigator to author or revise the plan.** Give this fresh session the path, owner constraints and access to primary evidence, not a retelling of the suspected cause. Authorize it to fan out inexpensive read-only scouts. It checks the tree, live state and prior attempts and is the sole plan writer for that revision. If delegation is unavailable, stop and request it.
3. **Give every scout, worker and verifier that same path as the single shared context anchor.** Pass the saved revision, role, task number and permissions. Have each read the plan before acting. Scouts return dated observations. Workers own only their assigned files. Independent verifiers replay the failure and check the user-visible result on the landed version. None maintain side plans.
4. **Gate each batch on evidence.** Save the Before result before workers touch the system. After landing, send verifier results to a cold investigator. Before launching another batch, require a committed update to What We Have Tried and the batch's Before/After boxes with dated command output. Record failures and partial results too. If interrupted mid-batch, verify what actually landed before assigning remaining work.

For tillr, `whale-recovery-mode` delegates the recovery record and evidence cycle to this skill. That mode still requires explicit owner invocation, a named director and owner-declared exit. It governs operational control and reserves irreversible actions for the owner. Opening a plan grants no authority to operate the system. Confirm commands against current local help. Never treat historical command examples as permissions or edit the store to bypass a missing control.

## Document Structure

Lead with the system, date, revision, current batch and next responsible role. Use these six headings in order:

1. **End-State Contract**. Write one pass/fail checkbox per outcome the owner requires. Name the workload, time window, threshold, exclusions and proof. Count delivered work or restored behavior. Commits, busy workers and an empty queue cannot prove recovery.
2. **What Is Not Working & Dated Evidence**. Before intervention, capture the baseline: date and zone, version or snapshot, scoped command, measured result and impact. Keep this window fixed. Separate later observations from it. Label reports and missing measurements honestly.
3. **What We Have Tried**. For each hypothesis, record the test or landed change, date, measured effect and verdict: helped, failed, ruled out or still unmeasured. State what would justify revisiting a dead end. A passing unit test proves only its own path.
4. **Root Causes (Verified vs. Suspected)**. Separate verified mechanisms from hypotheses under distinct subheadings. Tie each verified claim to a query, code anchor or reproduction. For each suspicion, name the test that could disprove it. A correlated failure is not a cause.
5. **Next Batches**. Order batches by dependency. Within each, number parallel tasks with disjoint write sets, exact files and observable finish conditions. Identify existing work to reuse. Give each batch a `- [ ] Before` and `- [ ] After` check against the same case. Check a box only with dated output that satisfies it. Leave failed checks open and record the actual result alongside them.
6. **Evaluation Protocol & Stop Rules**. Specify repeatable probes, comparison windows, who verifies, what stops now and the failure threshold. On a regression, unsafe action, broken assumption or missed threshold, pause dispatch, preserve the evidence and have a new cold investigator re-plan from the failed transition. Never retry unchanged or lower the contract to fit the result.

## Retirement

Keep the plan open until every contract check passes on the intended path for the agreed interval. Record the final proof and obtain any required owner sign-off. Put lasting protections in code and regression tests and graduate operating lessons into reference docs. Remove temporary controls under the applicable authority, then delete the plan and its inbound links. Git retains the recovery history.
