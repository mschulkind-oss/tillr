// Package domainpolicy implements the strict-TOML declarative domain policy
// loader, pluggable schema and .sm cross-check validator hooks, immutable
// EffectivePolicy compiler, and embedded default baseline pack.
//
// Core-vs.-domain boundary: this package is domain-agnostic planning machinery.
// It compiles policy before any store transaction or worker state is touched,
// never invokes network git fetch, and never branches on pack name.
package domainpolicy
