// Package pack implements strict-TOML domain pack manifest (pack.toml) and
// lockfile (packs.lock) decoding, reserved top-level directory validation,
// deterministic transitive import resolution, diamond SHA conflict detection,
// content-addressed tree_sha256 verification, and atomic cache materialization.
//
// Core-vs.-domain boundary: Resolve and Check are strictly read-only consumers
// of packs.lock and the local content-addressed cache and never invoke network
// git commands. Only explicit Sync and Lock invoke system git. This package
// never branches on pack name.
package pack
