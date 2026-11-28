// Package pathclaims holds the shared-path serialization claims: which repository
// files an unfinished item already holds (its committed candidate diff and its
// unresolved squash-conflict paths), and which of those a later writing dispatch
// overlaps.
//
// tillr-arch: layer=2 imports=boundary,runhistory
package pathclaims
