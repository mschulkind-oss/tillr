package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// siblingBinary builds a sibling module's main package once per test process, so
// every test that needs it shares one `go build` instead of compiling it again.
type siblingBinary struct {
	once sync.Once
	path string
	err  error
	dir  string
	name string
	env  []string
}

func (b *siblingBinary) build(t *testing.T) string {
	t.Helper()
	b.once.Do(func() {
		out, err := os.MkdirTemp("", b.name+"-bin-")
		if err != nil {
			b.err = err
			return
		}
		bin := filepath.Join(out, b.name)
		cmd := exec.Command("go", "build", "-o", bin, ".")
		cmd.Dir = b.dir
		cmd.Env = append(os.Environ(), b.env...)
		if raw, err := cmd.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("%v\n%s", err, raw)
			return
		}
		b.path = bin
	})
	if b.err != nil {
		t.Fatalf("building %s: %v", b.name, b.err)
	}
	return b.path
}

var (
	traceBinary = &siblingBinary{dir: "../tillr-trace", name: "tillr-trace", env: []string{"CGO_ENABLED=0"}}
	runBinary   = &siblingBinary{dir: "../tillr-run", name: "tillr-run"}
)
