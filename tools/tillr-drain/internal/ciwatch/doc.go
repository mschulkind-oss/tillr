// tillr-arch: layer=1 imports=drainmodel

// Package ciwatch implements host-neutral hosted CI observation: executing
// [[ci.target]] probe and log commands without a shell, scrubbing secrets and
// bounding retained failure logs under .tillr/loop/ci-logs/, extracting
// deterministic failure signatures, and recording drain.ci-run,
// drain.ci-probe-error, and drain.ci-probe-ok store events.
package ciwatch
