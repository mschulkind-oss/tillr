package restart

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInvokedExecutableKeepsSymlink(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	real := filepath.Join(dir, "Cellar", "bin", "tool")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "tool")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if got := InvokedExecutable(link, real, nil); got != link {
		t.Fatalf("got %s want %s", got, link)
	}
	look := func(string) (string, error) { return link, nil }
	if got := InvokedExecutable("tool", real, look); got != link {
		t.Fatalf("lookPath: got %s", got)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("y"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := InvokedExecutable(other, real, nil); got != real {
		t.Fatalf("unrelated invoked: got %s want %s", got, real)
	}
}
