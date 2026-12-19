package run_test

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestValidateWorkingMethodEntryRunIDShape(t *testing.T) {
	valid := func(recipe string) run.WorkingMethodEntry {
		return run.WorkingMethodEntry{
			MethodKey:  "pip/offline",
			Summary:    "Use the offline wheelhouse",
			Commands:   []string{"pip install --no-index"},
			Recipe:     recipe,
			RetireWhen: "never",
		}
	}
	for _, recipe := range []string{
		"inspect run-commit and run-ref before landing",
		"run-ref-a is not an attempt",
		"compare run-only against the trunk",
	} {
		if err := run.ValidateWorkingMethodEntry(valid(recipe)); err != nil {
			t.Errorf("prose %q refused: %v", recipe, err)
		}
	}
	for _, recipe := range []string{
		"see run-req-abc-a2 for the flags",
		"see run-req-x-a1-n2 for the flags",
		"see run-req-7d0820bcb294dac2e9313818856b1c19782036b8458e4046bc84325819e17a32-a1-n1-restart",
		"resume run-req-a840c3511e-a4-n2 later",
	} {
		err := run.ValidateWorkingMethodEntry(valid(recipe))
		if err == nil || !strings.Contains(err.Error(), "run id") {
			t.Errorf("real run id in %q accepted: %v", recipe, err)
		}
	}
}
