// tillr-arch: layer=0 imports=

// Package rollargs selects, from the arguments a running loop was started with, the ones
// its replacement's pre-install check must also be given: the backend policy, the seat
// profile and the lane arguments. Without them the check resolves a policy for itself and
// can refuse a repository's tracked example policy that the running loop never used.
package rollargs
