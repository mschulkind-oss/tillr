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

**Status:** 2026-12-14. The design is accepted. This draft still needs implementation tasks and verification steps before handoff.

**Governing design:** Follow the [decision ledger](./seat-skills-and-landing-flow.md#decision-ledger) when checking these pointers against the current tree.

## Surfaced pointers (unverified for build planning)

- `tools/tillr-run/backends/pi/run-pi`: currently strips `--no-skills` and hardcodes the 3-file `design_run` allowlist (`design-doc`, `vantage-docs`, `tillr-designs`).
- `tools/tillr/reviewrules/rules/design-document-style.toml`: currently paraphrases 6 rules instead of referencing full injected skill rules.
- `tools/tillr-drain/internal/reviewcheck/compliance.go`: `ComplianceBrief` and `ValidateCompliance` construct and validate compliance prompts and rule-quote verdicts.
- `tools/tillr-drain/internal/reviewcheck/combine.go` and `tools/tillr-drain/drain/judge_landing.go`: prevent `IsProseOnlyCompliance` from downgrading findings backed by required skills ([OQ-SS3](./seat-skills-and-landing-flow.md#OQ-SS3)).
- `tools/tillr-cli/doctor.go` and loop startup: validate the merged repository and `~/.config/tillr/skills.toml` requirements and fail on missing skills ([OQ-SS1](./seat-skills-and-landing-flow.md#OQ-SS1), [OQ-SS2](./seat-skills-and-landing-flow.md#OQ-SS2)).
- `config/tillr/loops/bug-class-audit.json`: existing composable meta-loop config format to reuse as the template for `config/tillr/loops/judge-calibration-audit.json`.
