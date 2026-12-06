package drain_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The shared binary is built by whichever case asks for it first, using the
// initial processEnvironment so no test's PATH shims take part.
func TestSharedBinaryBuildIgnoresAStubbedGit(t *testing.T) {
	t.Parallel()
	refusing := stub(t, "git", "exit 99")
	stubDir := filepath.Dir(refusing)

	target := filepath.Join(scratch(t, "build"), "tillr-drain")
	cmd := buildSiblingCommand("..", target)
	if len(cmd.Env) == 0 {
		t.Fatal("buildSiblingCommand left cmd.Env empty instead of pinning processEnvironment")
	}
	if !slices.Equal(cmd.Env, processEnvironment) {
		t.Fatal("buildSiblingCommand did not pin processEnvironment")
	}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "PATH=") && strings.Contains(kv, stubDir) {
			t.Fatalf("buildSiblingCommand PATH unexpectedly contains stub dir %q: %s", stubDir, kv)
		}
	}
	if out, err := buildDrainBinary(target); err != nil {
		t.Fatalf("the build ran a stubbed git: %v\n%s", err, out)
	}
}
