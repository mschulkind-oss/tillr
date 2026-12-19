package main_test

import (
	"os/exec"
	"testing"
)

func TestPiLandingCallAdapterTests(t *testing.T) {
	ensureTillrRunBin(t)
	for _, argv := range [][]string{
		{"node", "--test", "land.test.mjs", "land-extra.test.mjs", "land-extra2.test.mjs", "land-extra3.test.mjs", "working-method-run-id.test.mjs", "keep-going.test.mjs", "obstacle-kinds.test.mjs"},
	} {
		t.Run(argv[len(argv)-1], func(t *testing.T) {
			path, err := exec.LookPath(argv[0])
			if err != nil {
				t.Fatalf("find %s: %v", argv[0], err)
			}
			cmd := exec.Command(path, argv[1:]...)
			cmd.Dir = "backends/pi/testdata"
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %v\n%s", argv, err, output)
			}
		})
	}
}
