---
title: "Plan seed: Seat skills, judge blinding, and the Git landing flow"
status: draft
stage: DESIGN
depends-on:
  - seat-skills-and-landing-flow.md#OQ-SS1
  - seat-skills-and-landing-flow.md#OQ-SS2
  - seat-skills-and-landing-flow.md#OQ-SS3
tags: [skills, compliance, landing, plan-seed]
---

# Plan seed: Seat skills, judge blinding, and the Git landing flow

**Status:** 2026-12-11. Seeded during design; not a hand-off, and incomplete until [`seat-skills-and-landing-flow.md`](./seat-skills-and-landing-flow.md) is accepted.

**Governing design:** [`seat-skills-and-landing-flow.md`](./seat-skills-and-landing-flow.md) wins on all behavior. This seed only parks implementation pointers surfaced while writing the design; a planner will survey the tree and complete this plan once [OQ-SS1](./seat-skills-and-landing-flow.md#OQ-SS1) through [OQ-SS3](./seat-skills-and-landing-flow.md#OQ-SS3) are ruled.

## Surfaced pointers (unverified for build planning)

- `tools/tillr-run/backends/pi/run-pi`: currently strips `--no-skills` and hardcodes the 3-file `design_run` allowlist (`design-doc`, `vantage-docs`, `tillr-designs`).
- `tools/tillr/reviewrules/rules/design-document-style.toml`: currently paraphrases 6 rules instead of referencing full injected skill rules.
- `tools/tillr-drain/internal/reviewcheck/compliance.go`: `ComplianceBrief` and `ValidateCompliance` construct and validate compliance prompts and rule-quote verdicts.
- `tools/tillr-drain/internal/reviewcheck/combine.go`: `IsProseOnlyCompliance` (and post-gate downgrade logic in `tools/tillr-drain/drain/judge_landing.go`) currently downgrades prose-only compliance findings (blocked on [OQ-SS3](./seat-skills-and-landing-flow.md#OQ-SS3)).
- `tools/tillr-cli/doctor.go`: validates `.tillr.toml`, policies, brief template, and compliance rulebooks; natural home for skill resolution checks (blocked on [OQ-SS1](./seat-skills-and-landing-flow.md#OQ-SS1) and [OQ-SS2](./seat-skills-and-landing-flow.md#OQ-SS2)).
- `config/tillr/loops/bug-class-audit.json`: existing composable meta-loop config format to reuse as the template for `config/tillr/loops/judge-calibration-audit.json`.
