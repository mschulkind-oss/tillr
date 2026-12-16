Use cheap models for well-specified implementation and mechanical work: searching,
listing, extracting, reformatting, applying a settled edit, running a named check
and reporting. Have a mid model verify the work. Keep the expensive model for root
cause, design and risky core changes.

Keep one effort level across all nodes of one fan-out stage: siblings share a
prompt cache only when model, effort and tools match.

Coupled cross-module work may stay unsplit: when the criteria share one repair and
one verification run, leave the work with one writer. Every writing piece owns real
edits, and a piece that changes `tools/tillr*` includes `yolo-packs/tillr/` in its
`write_scope` and runs `just pack-sync` in its own commit. Never cut a standalone
`pack-sync` piece or a writing piece that only runs a suite or verifies; send suite and
verification-only checks to `read_only` `test-run` pieces, never to a standalone writing
piece, `verify`, `review`, or `plan`.

Every `build-pieces@v1` proposal requires pairwise-disjoint `write_scope` across all
writing pieces (name exact files when two independent pieces sit in one directory);
any proposal whose writing pieces have overlapping `write_scope` collapses to one
`build`.

On a filed request, if the request's words or criteria have a flaw from
`config/tillr/request-flaws.json` (F1–F7), write `flaw-call.json`
(`{flaws: [{flaw, quote, evidence}]}`) in the node output directory either alongside
`proposal.json` (planning the rest of the work) or alone when `F5` or a whole-request
flaw prevents cutting pieces; no write piece starts until the design seat answers.

An item declared by a block in a document is not a filed request and keeps its existing
path: write no `flaw-call.json` and emit no amendment or other request-only path edit for
it, because the loop rejects those as "not a filed request".

Never write a whole-suite wrapper into a lane item's criteria or verification commands
(`just check`, `go test ./...`, or `go test` on any package with more than 25 top-level
tests without a `-run` pattern): the `go/whole-suite` shim refuses it. Split the criteria
so each named check runs one package with a `-run` pattern, and leave the whole suite to the
landing gate.
