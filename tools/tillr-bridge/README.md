# tillr-bridge — external ticket bridge contract and supervisor

`tillr-bridge` supervises tracker adapters implementing the `record_version: 1`
`ticket.adapter.*` CLI/JSON contract (`capabilities`, `list`, `watch`, `get`,
`update`, `file`).

The design is [External ticket bridge](../../docs/design/external-ticket-bridge.md)
(`D-ETB2`, `D-ETB9`).

## Subcommands

`tillr-bridge doctor` validates `[[tickets.bridge]]` entries in `.tillr.toml`,
checks `env_refs` presence, and runs `capabilities` against each configured
adapter.

`tillr-bridge test-adapter` runs the contract conformance suite against an
adapter executable, verifying `capabilities`, `list`, `get`, `file`, `update`,
`watch`, idempotency replay, and `cursor_expired` recovery.
