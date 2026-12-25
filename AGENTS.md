# tillr agent guide

Docs: [charter](docs/charter.md), [operating principles](docs/operating-principles.md), [roadmap](docs/roadmap.md), [glossary](docs/glossary.md).

**The whale** ([defined in the authority reference](./docs/reference/authority-not-approval.md#terms)) is the coordinating AI session that operates tillr on the owner's behalf - steering the drain, filing items, and clearing faults - distinct from a lane worker, which builds one item in one lane.

**Operating the drain? Start with the [whale operating manual](./docs/reference/whale-operating-manual.md).** Run its live inspection before explaining lane counts, item stops, or drain health.

Standing owner rulings and core decision principles live in [`docs/reference/operating-rulings.md`](./docs/reference/operating-rulings.md); read them before changing queue priority, holds, dispatch, or escalation.

## Landing a lane: verified candidates

Before changing landing, the gate, the queue, or repair, read the current rulings in
[`docs/design/landing-principles.md`](./docs/design/landing-principles.md). The automated squash
lander verifies the bound tree and records both gated and landed trees; it does not compare patch
identity. For manual cherry-picks, verify the candidate before landing, compare the landed artifact
with that candidate, then normalize authorship from configured Git identity. Never invent an
identity. The repository's two-identity history policy and allowed pairs are in
[`tools/gate/allowed-commit-identities.json`](./tools/gate/allowed-commit-identities.json); the live
gate and standalone check enforce the same list.


## Documents: state the evidence, never cite scratch

The gate's `scratch`, `citations` and `documents` checks refuse four kinds of evidence in tracked Markdown. The full rules and the exact spellings the checker accepts are in [Document evidence rules](./docs/reference/document-evidence-rules.md).

- Never cite the durable scratch directory as evidence. State the command, the result and the date, or copy the artifact into the repo beside the doc.
- Cite a commit sha only when HEAD contains it; mark an unlanded sha `[unlanded]`.
- Cite a line by heading anchor, function name or quoted line, never a bare line number. A negative claim carries its command and scope.
- Refer to a letter-suffixed section with a labelled link, never a section sign.

## Operating the loop here

- **Standing operating rulings:** [`docs/reference/operating-rulings.md`](./docs/reference/operating-rulings.md) (durable owner policy lives in the tree, not in a session scratchpad).
- **Session directory:** Ephemeral per-session state only (not fixed in this repository).
- **Lanes:** Each item runs in its own item directory (`<lane-root>/<item-id>/worktree`) staged on dispatch; the loop stages no ordinary or express pool worktrees at start. Machine-local ordinary and express limits belong in `.tillr/state.db`, set with `tillr-drain scale`; do not commit them in [`.tillr.toml`](./.tillr.toml) (the retired lane-count keys are refused as unknown keys). Express work takes its own item directory outside the ordinary running-agent limit. A fresh `tillr-drain loop` defaults to `--lanes` / `--max-agents` `2`, with a saved ordinary scale target taking precedence.
- **Backend policy:** The backend policy in force is passed with `--policy` from outside the repository; the tracked [`config/tillr/backend-policy.json`](./config/tillr/backend-policy.json) is only an example with placeholder model names.
- **Watch rules:** [`config/tillr/watch`](./tools/tillr-watch/rules).
- **Self-updating rolled binaries:** Because this repository dogfoods `tillr` on itself, the live drain executes rolled binaries installed by `just tillr-roll` rather than the checkout directly. Whenever `main` advances outside the drain's own post-land roll (such as after a relaunch, `git pull`, or upstream merges) and the running loop's rolled binary lags `HEAD`, roll the live binaries (`just tillr-roll --no-request`) and restart the loop (`just tillr-restart`) automatically - do not keep running a stale rolled binary against a newer tree and do not wait to be asked.
- **Unrelated flakes during rolls or gates:** Under the global rule that a flake is a defect, never erase a red verdict with a silent re-run - instead, file a fix item (and quarantine the test if it keeps blocking under [`docs/reference/operating-rulings.md`](./docs/reference/operating-rulings.md)) so the defect is durably tracked, then re-run immediately to unblock unrelated work or binary rolls.

## Flapboard

- Project: `tillr` - run the `flapboard` skill to check in and absorb accepted tickets into [`docs/roadmap.md`](./docs/roadmap.md).
- **Consumer pickup instructions on resolved tickets:** Whenever you resolve a consumer Flapboard ticket (or comment that a fix landed on `main`), always include the exact pickup command in the comment (`yolo pack upgrade mschulkind-oss/tillr`, plus `tillr-drain restart --root <repo> --wait` if a drain loop is running, or note if a jail relaunch is needed for non-binary pack surfaces).
