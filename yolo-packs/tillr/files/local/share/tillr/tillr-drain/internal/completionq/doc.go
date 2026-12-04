// Package completionq holds the drain's unbounded completion queue: a producer
// never blocks, however many workers finish while the consumer is busy.
//
// tillr-arch: layer=0 imports=
package completionq
