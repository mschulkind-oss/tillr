---
name: recovery-plan
description: Use when a degraded or stalled system needs several streams of repair, or when resuming, measuring or replanning that recovery across session interruptions.
---

# Recovery Plan

A **Recovery Plan** is a temporary, versioned record of how to restore a measurable outcome. A fresh coordinator must be able to tell what failed, which remedies changed the result and which batch can safely run next, without the previous conversation.

Open one when a system stops delivering reliably and several repairs or investigations must move together. Use one tracked path, normally `docs/tasks/recovery-plan.md`, for the live control sheet, and a sibling evidence log (`docs/tasks/recovery-plan-log.md`) for completed-batch forensics. Keep the live plan concise (~100-150 lines) so every agent can read all of it cold without losing sight of the contract or owner intent. A single reproducible bug with a known fix usually needs only a regression test and a task.

| If the question is... | Use |
| --- | --- |
| What behavior should we adopt? | `design-doc` for the decision. Block only the affected repair while it is open. |
| How do we build an accepted design? | `implementation-plan` for the build handoff. A Recovery Plan can invalidate a proposed remedy after measurement. |
| How do we bring a divergent codebase back to a target architecture? | `architecture-realignment` for the target and migration. Keep immediate recovery scoped to the failed outcome. |
| How does the shipped system work? | `system-doc` for the durable reference after verification. |

## Coordinator & Subagent Operating Pattern

1. **Keep the coordinator thin.** It routes work, checks authority, serializes landings and enforces stop rules. After compaction or interruption, never diagnose or plan inline. Read the tracked plan, reconcile running assignments and pause new dispatch until a cold investigator confirms the next step.
2. **Always spawn a cold investigator to author or revise the plan.** Give this fresh session the live plan path, owner constraints and access to primary evidence, not a retelling of the suspected cause. Authorize it to fan out inexpensive read-only scouts. It checks the tree, live state and prior attempts and is the sole plan writer for that revision. If delegation is unavailable, stop and request it.
3. **Give each role its full minimum context bundle.** Never narrow an investigator to only the previous verifier's stderr.
   - **Worker:** live plan, assigned task row and owned files.
   - **Verifier:** live plan, exact checks and current live system pulse (idle duration, running state, open alarms) so it can weigh the cost of holding.
   - **Investigator / Planner:** live plan, live system pulse, open alarms, active external/consumer pressure and owner constraints.
4. **Gate each batch on severity-aware evidence.** Save the Before result before workers touch the system. After landing, an independent verifier replays the target checks on the landed version and returns one of three verdicts:
   - **`CLEARED`:** contract and gate met; roll and advance.
   - **`CLEARED WITH FOLLOW-UPS`:** production and contract behavior is proved; remaining failures are test-fixture, harness or non-blocking hygiene defects. Roll and advance to the next batch immediately, and fix follow-ups in parallel.
   - **`HELD`:** genuine production, safety or contract regression. Name the specific user-visible risk of rolling.
   Record dated Before/After output before launching the next batch, and move older batch forensics into `recovery-plan-log.md` so the live plan stays readable.
5. **Require a wide-angle check before any corrective sub-batch.** Before appending a corrective sub-batch (`5b`, `5c`, `6c`...) that delays a live roll or the next batch, the cold investigator must inspect live system state and explicitly justify why holding beats rolling now and fixing in parallel. If a single batch spawns more than **2 corrective sub-batches** or holds the live roll for **more than 2 hours**, stop narrow failure-chasing and run a wide-angle re-plan from live priorities and owner intent.

Opening a plan grants no authority to operate the system. Confirm commands against current local help. Never treat historical command examples as permissions or edit the store to bypass a missing control.

## Document Structure

Lead with the system, date, revision, current batch, live pulse (including idle/degraded duration) and next responsible role. Use these six headings in order:

1. **Owner Intent & End-State Contract**. Capture verbatim owner priorities and cost-of-delay rules (for example, how long an idle system may wait on test hygiene). Write one pass/fail checkbox per outcome the owner requires, naming workload, window, threshold, exclusions and proof. Count delivered work or restored behavior; do not gate retirement on passive external replies to already-resolved tickets unless a consumer reopens or reports a regression. Commits, busy workers and an empty queue cannot prove recovery.
2. **What Is Not Working & Dated Evidence**. Capture the fixed baseline (date and zone, version, scoped command, measured result and impact) plus current external/consumer pressure. Keep historical replay logs in `docs/tasks/recovery-plan-log.md` and link to them.
3. **What We Have Tried**. Summarize each hypothesis, landed change, measured effect and verdict (`helped`, `failed`, `ruled out`, `unmeasured`) in compact rows. Move detailed per-batch forensics to the log.
4. **Root Causes (Verified vs. Suspected)**. Separate verified mechanisms from hypotheses under distinct subheadings. Tie each verified claim to a query, code anchor or reproduction. For each suspicion, name the test that could disprove it.
5. **Next Batches**. Show only the active and upcoming batches ordered by dependency. Within each, number parallel tasks with disjoint write sets, exact files and observable finish conditions. Give each batch a `- [ ] Before` and `- [ ] After` check against the same case.
6. **Evaluation Protocol & Stop Rules**. Specify repeatable probes, comparison windows, who verifies, the Roll/Hold Severity Policy (`CLEARED` / `CLEARED WITH FOLLOW-UPS` / `HELD`), and the sub-batch timebox (>2 corrective sub-batches triggers a wide-angle re-plan). Never retry unchanged or lower the contract to fit the result.

## Retirement

Keep the plan open until every contract check passes on the intended path for the agreed interval. Record the final proof and obtain any required owner sign-off. Put lasting protections in code and regression tests and graduate operating lessons into reference docs. Remove temporary controls under the applicable authority, then delete the plan, its evidence log and inbound links. Git retains the recovery history.
