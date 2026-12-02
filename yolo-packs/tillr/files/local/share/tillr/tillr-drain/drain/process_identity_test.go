package drain

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// inheritedLoopStore is the TILLR_LOOP_STORE this test process was started under, kept for
// the test below. It is the owner's real board whenever a worker runs the suite.
var inheritedLoopStore = os.Getenv("TILLR_LOOP_STORE")

func TestATestProcessSweepsUnderAStoreNoOtherProcessShares(t *testing.T) {
	t.Parallel()
	got := os.Getenv("TILLR_LOOP_STORE")
	if got == inheritedLoopStore {
		t.Fatalf("the test process kept the inherited TILLR_LOOP_STORE %q", got)
	}
	if !strings.Contains(got, fmt.Sprint(os.Getpid())) {
		t.Fatalf("TILLR_LOOP_STORE %q does not name this process", got)
	}
}
