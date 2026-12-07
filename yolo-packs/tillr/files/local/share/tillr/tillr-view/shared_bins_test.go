package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

var sharedRunBinary = testbin.New("tillr-run", "../tillr-run", ".")

// siblingBinary builds a sibling module's main package once per test process
// (and across shards via testbin's shared cache).
type siblingBinary struct {
	bin *testbin.Binary
}

func (b *siblingBinary) build(t *testing.T) string {
	t.Helper()
	return b.bin.Path(t)
}

var (
	runBinary = &siblingBinary{bin: sharedRunBinary}
)
