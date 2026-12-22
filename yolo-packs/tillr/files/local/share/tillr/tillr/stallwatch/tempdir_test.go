package stallwatch

import (
	"os"
	"testing"
)

// scratch returns a private temporary directory removed when the test ends.
func scratch(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
