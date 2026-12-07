package main

import (
	"testing"
)

func TestGoBuildChangeSkipsRedundantGoListInBuildPackages(t *testing.T) {
	root := goBuildChangeFixture(t)
	writeGoVetFixtureFiles(t, root, map[string]string{
		"tools/tillr-drain/lib/lib.go": "package lib\n\nfunc Value() int { return 2 }\n",
	})
	base, head := commitGoVetFixture(t, root, "change lib")
	rec := &goBuildRecorder{}
	code, out := runGoBuildChangeForTest(t, root, base, head, rec)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, args := range rec.args {
		if len(args) > 1 && args[0] == "go" && args[1] == "list" {
			t.Fatalf("unexpected go list invocation inside buildPackages: %v", args)
		}
	}
}
