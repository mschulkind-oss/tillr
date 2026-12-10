package goaffected_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func TestZeroCheckGoAffectedSkipsLandlockProbe(t *testing.T) {
	t.Parallel()

	probed := false
	rc, out, _, err := goaffected.RunSelectedTests(t.TempDir(), &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{},
	}, goaffected.RunOptions{
		Landlock: true,
		LandlockAvailable: func() bool {
			probed = true
			return true
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests empty failed: %v", err)
	}
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (out=%q)", rc, out)
	}
	if probed {
		t.Fatalf("LandlockAvailable should not be probed when 0 packages are selected and VerdictsOut is empty")
	}
}
