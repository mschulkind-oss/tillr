// tillr-arch: layer=0 imports=

// Package endeddispose holds the custody-transfer dispositions of saved ended-item
// work (refs/tillr/ended/<run>): the drain.ended-work-disposed and
// drain.ended-work-pruned records, the dispose-ended command's checks, and the Git
// tests (trunk-contains, hold-ref) that let a sweep delete a save mechanically.
package endeddispose
