// tillr-arch: layer=3 imports=graphpolicy,graphwire

// Package fogdispatch is the fog-node dispatcher core (docs/design/tillr-graph-is-the-path.md,
// Section 13 Step 9). Select picks, from the queue and the graphs, the nodes a dispatcher
// should run now; Run claims one node, runs it through a runner, ends it, and applies the
// policy function with the facts it is given. The package keeps no state between calls.
package fogdispatch
