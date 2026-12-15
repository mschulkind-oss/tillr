# tillr agent guide

**The whale** ([defined in the authority reference](./docs/reference/authority-not-approval.md#terms)) is the coordinating AI session that operates tillr on the owner's behalf — steering the drain, filing items, and clearing faults — distinct from a lane worker, which builds one item in one lane.

## Landing a lane: verified candidates

Before changing landing, the gate, the queue or the repair path, check the change against
[`docs/design/landing-principles.md`](./docs/design/landing-principles.md) — the library of durable
rulings, each with the measurement that produced it and what enforces it today. Every entry says
what is *not* enforced yet, so a proposal can be tested against what is settled rather than against
what is convenient. The rule the set keeps proving: a mechanism whose cost rises with trunk
activity is pointed the wrong way.

Two landing paths exist, and their verification rules are distinct rather than contradictory:

- **Automated squash lander ([`tools/tillr-land`](./tools/tillr-land/)):** `Land`
  ([`tools/tillr-land/land/landing.go`](./tools/tillr-land/land/landing.go)) checks that the
  `gate.verdict` binds `(base_sha, head_sha^{tree})`, runs `Trunk.Squash`
  ([`tools/tillr-land/land/trunk.go`](./tools/tillr-land/land/trunk.go)) to three-way merge
  `base_sha..head_sha` onto `trunk_before`, and records both `gated_tree` and `landed_tree` on
  `landings`. It **never compares patch identity** (`git patch-id`), because a replayed diff —
  and `gated_tree` differing from `landed_tree` — is the normal outcome of a concurrent landing
  ([`docs/design/landing-principles.md`](./docs/design/landing-principles.md)
  [§2](./docs/design/landing-principles.md#2-re-application-preserves-the-change-not-the-patch)
  and [§3](./docs/design/landing-principles.md#3-gate-what-will-be-the-tip-once)).
- **Manual and agent cherry-pick path:** When a human or a dedicated landing lane cherry-picks a
  lane's commit onto the trunk outside `tools/tillr-land`, the cherry-pick rewrites the sha with
  no `landings` row binding a verdict to the tree. That manual and agent cherry-pick path is what
  the `git patch-id --stable` and byte-identical-blob comparison governs: verify the candidate
  **before** the cherry-pick and then compare the landed artifact to that verified candidate by
  `git patch-id --stable` or byte-identical blobs — never by asserting the two are equal.
- **Authorship follows the landing, not the lane:** a manual or agent cherry-pick (outside
  `tools/tillr-land`) is followed by the same author normalization — re-author the landed commit
  to the identity the repository's git config states, keeping the candidate's author date with
  `GIT_AUTHOR_DATE` — so no lane-branch identity reaches the trunk. READ that identity
  (`git config user.name`, `git config user.email`); never type one, for any reason. An
  environment with no identity configured is a setup fault to fix, not an address to invent.
  The automated squash lander already does this:
  [`tools/tillr-land`](./tools/tillr-land/) (`Trunk.LandingIdentity` and `Trunk.Squash` in
  [`tools/tillr-land/land/trunk.go`](./tools/tillr-land/land/trunk.go)) reads `user.name` and
  `user.email` from non-lane-writable config scopes, refuses to land without them or when a
  repo-local or worktree config overrides them, and stamps the squashed commit with that
  identity.
- **The two-identity history filter is this repository's policy, not part of the tillr programs.** For each commit
  in the checked range, the author and committer must each match either the owner's personal
  or professional name/email pair in the
  [tracked list](./tools/gate/allowed-commit-identities.json). The
  [standalone check](./tools/tillr/cmd/git-identity) and the live gate apply the same list,
  regardless of which identity the machine uses. Local and worktree identity overrides are
  still refused. When creating a commit, read the identity from Git config and never type it.


## Documents: state the evidence, never cite scratch

The gate's `scratch`, `citations` and `documents` checks refuse four kinds of evidence in tracked Markdown. The full rules and the exact spellings the checker accepts are in [Document evidence rules](./docs/reference/document-evidence-rules.md).

- Never cite the durable scratch directory as evidence. State the command, the result and the date, or copy the artifact into the repo beside the doc.
- Cite a commit sha only when HEAD contains it; mark an unlanded sha `[unlanded]`.
- Cite a line by heading anchor, function name or quoted line, never a bare line number. A negative claim carries its command and scope.
- Refer to a letter-suffixed section with a labelled link, never a section sign.

## Operating the loop here

- **Standing operating rulings:** [`docs/reference/operating-rulings.md`](./docs/reference/operating-rulings.md) (durable owner policy lives in the tree, not in a session scratchpad).
- **Session directory:** Ephemeral per-session state only (not fixed in this repository).
- **Lanes:** Each item runs in its own item directory (`<lane-root>/<item-id>/worktree`) staged on dispatch; the loop stages no ordinary or express pool worktrees at start. [`.tillr.toml`](./.tillr.toml) still parses `[lanes] express = 2` without reserving directories (express work takes its own item directory outside the ordinary running-agent limit), and sets no ordinary limit (`tillr-drain loop` defaults `--lanes` / `--max-agents` to `2` on a fresh start, overridden by `--lanes` / `--max-agents` or a saved `ordinary_lanes` scale target).
- **Backend policy:** The backend policy in force is passed with `--policy` from outside the repository; the tracked [`config/tillr/backend-policy.json`](./config/tillr/backend-policy.json) is only an example with placeholder model names.
- **Watch rules:** [`config/tillr/watch`](./tools/tillr-watch/rules).
- **Self-updating rolled binaries:** Because this repository dogfoods `tillr` on itself, the live drain executes rolled binaries installed by `just tillr-roll` rather than the checkout directly. Whenever `main` advances outside the drain's own post-land roll (such as after a relaunch, `git pull`, or upstream merges) and the running loop's rolled binary lags `HEAD`, roll the live binaries (`just tillr-roll --no-request`) and restart the loop (`just tillr-restart`) automatically — do not keep running a stale rolled binary against a newer tree and do not wait to be asked.
- **Unrelated flakes during rolls or gates:** Under the global rule that a flake is a defect, never erase a red verdict with a silent re-run — instead, file a fix item (and quarantine the test if it keeps blocking under [`docs/reference/operating-rulings.md`](./docs/reference/operating-rulings.md)) so the defect is durably tracked, then re-run immediately to unblock unrelated work or binary rolls.

## Flapboard

- Project: `tillr` — run the `flapboard` skill to check in and absorb accepted tickets into [`docs/tillr/roadmap.md`](./docs/tillr/roadmap.md).
