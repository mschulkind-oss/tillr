package runhistory

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// An item with no body reference has no definition file to read, so computing its run
// inputs does no I/O and must not be refused inside a store write.
func TestComputeRunInputsWithoutABodyRefRunsInsideAWrite(t *testing.T) {
	t.Parallel()
	s := gatheredStore(t)
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := ComputeRunInputs(context.Background(), "item_1", "", "build", "", nil, StoredBlockFields{}, nil, nil, ".", "hash")
		return err
	})
	if err != nil {
		t.Fatalf("ComputeRunInputs inside a write: %v", err)
	}
}
