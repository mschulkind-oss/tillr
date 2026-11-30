// tillr-arch: layer=2 imports=boundary

// Package earlycut implements the document-only pieces of an early landing:
// choosing which changed paths are documents (SelectPaths), building a cut
// commit atop the trunk tip with Git plumbing and a private index so no item
// checkout is touched (BuildCut, VerifyCutCandidate), merging the trunk into an
// item worktree without rewriting its commits (TakeInMerge), and restoring
// documents a revert pulled off the trunk (RestoreRevertedDocuments).
package earlycut
