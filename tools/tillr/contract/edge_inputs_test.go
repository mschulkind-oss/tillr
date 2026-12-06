package contract_test

import (
	"os"
	"testing"
)

func TestEdgeInputs(t *testing.T) {
	t.Parallel()
	_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
}
