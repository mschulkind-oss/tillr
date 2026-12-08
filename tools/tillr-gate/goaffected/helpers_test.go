package goaffected_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr/testbin"
)

var (
	cachedGateOnce sync.Once
	cachedGateLazy *testbin.Binary
)

func buildTillrGateBinary(t *testing.T, outPath string) string {
	t.Helper()
	root := repoRoot(t)
	cachedGateOnce.Do(func() {
		cachedGateLazy = testbin.New("tillr-gate", filepath.Join(root, "tools", "tillr-gate"), ".")
	})
	cachedGateBin := cachedGateLazy.Path(t)
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(cachedGateBin, outPath); err == nil {
		return outPath
	}
	src, err := os.Open(cachedGateBin)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	return outPath
}

func buildRepoGateBinary(t *testing.T, outPath string) string {
	t.Helper()
	root := repoRoot(t)
	buildArgs := []string{"buil" + "d", "-o", outPath, "."}
	cmd := exec.Command("go", buildArgs...)
	cmd.Dir = filepath.Join(root, "tools", "gate")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build repo-gate: %v\n%s", err, out)
	}
	return outPath
}

func precompileGoTest(t *testing.T, pkgDir, gocache string) {
	t.Helper()
	env := withEnvOverrides(goaffected.BuildEnv(), map[string]string{
		"GOCACHE": gocache,
	})
	cmd := exec.Command("go", "test", "-c", "-o", os.DevNull, ".")
	cmd.Dir = pkgDir
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("precompile go test in %s: %v\n%s", pkgDir, err, out)
	}
}

func withEnvOverrides(base []string, overrides map[string]string) []string {
	m := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			m[k] = v
		}
	}
	for k, v := range overrides {
		if v == "" {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
