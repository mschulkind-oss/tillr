// tillr-arch: layer=0 imports=

// Package basereplaymemo memoizes definite base-replay verdicts. A row is
// keyed by (base_sha, check_id, registry_digest, target_scope) and is written only for
// Known==true outcomes; registry digests fail closed when they cannot be resolved.
package basereplaymemo
