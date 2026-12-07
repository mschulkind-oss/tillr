// tillr-arch: layer=0 imports=
//
// Package domainpolicy compiles and holds the immutable EffectivePolicy snapshot
// for tillr-drain, exposing a read-only *domainpolicy.EffectivePolicy during a
// drain pass and swapping pending updates only at pass boundaries.
package domainpolicy
