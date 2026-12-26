package main_test

import (
	"os"
	"path/filepath"
	"testing"
)

// The sibling binaries are built from the source directories beside the package directory.
// A case that has changed its working directory must still resolve them: faceSiblingBins
// caches the first build result for the whole package, so one failed build from a temporary
// directory would fail every later case that needs a sibling binary.
func TestFaceSiblingSourcesIgnoreWorkingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"tillr-run", "tillr-item"} {
		src := faceSiblingSource(name)
		if !filepath.IsAbs(src) {
			t.Fatalf("%s source %q is relative; it would follow the working directory", name, src)
		}
		if _, err := os.Stat(filepath.Join(src, "go.mod")); err != nil {
			t.Fatalf("%s source from a changed working directory: %v", name, err)
		}
	}
}
