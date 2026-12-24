# tillr-bridge - external ticket bridge contract and supervisor

`tillr-bridge` supervises tracker adapters implementing the `record_version: 1`
`ticket.adapter.*` CLI/JSON contract (`capabilities`, `list`, `watch`, `get`,
`update`, `file`).

The setup guide is [Set up the Flapboard ticket bridge](https://github.com/mschulkind-oss/tillr/blob/main/docs/guide/external-ticket-bridge.md).
The design is [External ticket bridge](https://github.com/mschulkind-oss/tillr/blob/main/docs/design/external-ticket-bridge.md)
(`D-ETB2`, `D-ETB9`).

## Subcommands

`tillr-bridge doctor` validates `[[tickets.bridge]]` entries in `.tillr.toml`,
checks `env_refs` presence, and runs `capabilities` against each configured
adapter.

`tillr-bridge test-adapter` runs the contract conformance suite against an
adapter executable, verifying `capabilities`, `list`, `get`, `file`, `update`,
`watch`, idempotency replay, and `cursor_expired` recovery.

`tillr-bridge sync` runs a one-shot inbound `list` pass for configured
inbound/bidirectional bridges, persisting cursors and atomically filing new
items, links, and `triaged` outbox entries.

`tillr-bridge watch` runs the continuous inbound intake loop, using `watch`
when `capabilities.watch` is true (with `cursor_expired` `list` reconciliation
and exponential backoff) and `list` polling otherwise.
